// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Model routes (模型调配): the admin gives users one model name ("chat-pro") and decides which
// real models on which devices answer it. Callers use one API address and one name; the gateway
// picks a device by the route's strategy and moves on to the next one when it fails.
// Routes are kept in the setting "model_routes", so backups and the edge sync carry them along.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	realShow  = "show"  // users see the real names too
	realHide  = "hide"  // lists only show the route name; old clients may still call the real name
	realBlock = "block" // the real names are neither listed nor callable, and are not revealed in answers
)

type RouteMember struct {
	DeviceID    int64   `json:"device_id"` // 0 = every device that has the model
	Model       string  `json:"model"`
	Weight      float64 `json:"weight"`
	MaxInflight int     `json:"max_inflight"` // 0 = unlimited; a device at its limit is used last
	Enabled     bool    `json:"enabled"`
}

type ModelRoute struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`        // what callers put in "model"
	Title       string        `json:"title"`       // label shown in the panel, optional
	Description string        `json:"description"` // shown to users, optional
	Kinds       []string      `json:"kinds"`       // what it is for; empty = detected
	Icon        string        `json:"icon"`        // custom symbol; empty = the symbol of the first kind
	Strategy    string        `json:"strategy"`    // fastest | least_busy | weighted | priority
	RealNames   string        `json:"real_names"`  // show | hide | block
	Enabled     bool          `json:"enabled"`
	Members     []RouteMember `json:"members"`
}

type modelRoutes []*ModelRoute

func (a *App) modelRoutes() modelRoutes {
	var out modelRoutes
	a.getSettingJSON("model_routes", &out)
	return out
}

func (rs modelRoutes) find(name string) *ModelRoute {
	n := normModel(name)
	for _, r := range rs {
		if r.Enabled && normModel(r.Name) == n {
			return r
		}
	}
	return nil
}

// covers reports whether an enabled route with one of the given modes contains the real model.
func (rs modelRoutes) covers(model string, modes ...string) bool {
	n := normModel(model)
	for _, r := range rs {
		if !r.Enabled {
			continue
		}
		for _, mode := range modes {
			if r.RealNames != mode {
				continue
			}
			for _, m := range r.Members {
				if normModel(m.Model) == n {
					return true
				}
			}
		}
	}
	return false
}

// modelViewer is who is asking: decides which models are visible and callable.
type modelViewer struct {
	uid    int64
	admin  bool
	anon   bool       // keyless LAN caller
	lists  [][]string // allow-lists that must all permit the model (key, user)
	groups []int64    // device groups in the user's order
}

func (a *App) isAdminID(uid int64) bool {
	if uid == 0 {
		return false
	}
	var role string
	a.db.QueryRow(`SELECT role FROM users WHERE id=?`, uid).Scan(&role)
	return role == "admin"
}

func (a *App) keyViewer(key *APIKey) modelViewer {
	if key == nil {
		return modelViewer{anon: true}
	}
	v := modelViewer{uid: key.UserID, admin: a.isAdminID(key.UserID), lists: [][]string{key.AllowedModels, key.UserAllowedModels}}
	if !a.cfg.Edge { // an edge only has its own device
		v.groups = a.liveGroups(key.UserGroupOrder)
	}
	return v
}

func (a *App) userViewer(u *User) modelViewer {
	if u == nil {
		return modelViewer{anon: true}
	}
	return modelViewer{uid: u.ID, admin: u.isAdmin(), lists: [][]string{u.AllowedModels}, groups: a.userGroups(u)}
}

// mayUse checks the allow-lists (which may name the route or the real model) and the commercial
// whitelist, which always looks at the real model.
func (a *App) mayUse(v modelViewer, model, routeName string) bool {
	return a.listsAllow(v, model, routeName) && (v.anon || a.commercialAllowed(v.uid, model))
}

func (a *App) listsAllow(v modelViewer, model, routeName string) bool {
	for _, l := range v.lists {
		if !modelAllowed(l, model) && (routeName == "" || !modelAllowed(l, routeName)) {
			return false
		}
	}
	return true
}

var (
	errModelForbidden = errors.New("没有使用这个模型的权限")
	errModelNotFound  = errors.New("没有在线设备上有这个模型")
)

// checkModel says early (before rate limits) whether the caller may use the name at all.
func (a *App) checkModel(v modelViewer, name string) error {
	routes := a.modelRoutes()
	if rt := routes.find(name); rt != nil {
		for _, m := range rt.Members {
			if m.Enabled && a.mayUse(v, m.Model, rt.Name) {
				return nil
			}
		}
		return errModelForbidden
	}
	if !v.admin && routes.covers(name, realBlock) {
		return errModelNotFound // do not reveal that the real model exists
	}
	if !a.mayUse(v, name, "") {
		return errModelForbidden
	}
	return nil
}

// modelPick is one place that can answer a request.
type modelPick struct {
	dev   *Device
	model string // the name on that device
}

type pickCand struct {
	modelPick
	Member   int     `json:"member"`
	Inflight int64   `json:"inflight"`
	TPS      float64 `json:"tps"`
	Cooling  bool    `json:"cooling"`
	Full     bool    `json:"full"`
	group    int
	key      float64
}

// pickModel lists the devices to try for a model or route name, best first.
// rt is nil when the name is a real model.
func (a *App) pickModel(v modelViewer, name string) ([]modelPick, *ModelRoute, error) {
	var rt *ModelRoute
	if name != "" { // calls without a model (/api/version …) go to any device
		if err := a.checkModel(v, name); err != nil {
			return nil, nil, err
		}
		rt = a.modelRoutes().find(name)
	}
	if rt == nil {
		devs, err := a.route(name, v.groups)
		if err != nil {
			return nil, nil, err
		}
		var fresh, cooling []modelPick
		for _, d := range devs {
			if a.cool.active(d.ID, name) {
				cooling = append(cooling, modelPick{d, name})
			} else {
				fresh = append(fresh, modelPick{d, name})
			}
		}
		return append(fresh, cooling...), nil, nil
	}
	cands, err := a.routeCands(v, rt)
	if err != nil {
		return nil, rt, err
	}
	out := make([]modelPick, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.modelPick)
	}
	return out, rt, nil
}

func (a *App) routeCands(v modelViewer, rt *ModelRoute) ([]pickCand, error) {
	devs, err := a.devices.list()
	if err != nil {
		return nil, err
	}
	rank := map[int64]int{}
	for i, g := range v.groups {
		rank[g] = i
	}
	stats := a.modelStats()
	seen := map[string]bool{}
	var out []pickCand
	for mi, m := range rt.Members {
		if !m.Enabled || !a.mayUse(v, m.Model, rt.Name) {
			continue
		}
		want := normModel(m.Model)
		for _, d := range devs {
			if !d.Enabled || (m.DeviceID != 0 && m.DeviceID != d.ID) {
				continue
			}
			g := 0
			if len(v.groups) > 0 {
				if d.GroupID == nil {
					continue
				}
				i, ok := rank[*d.GroupID]
				if !ok {
					continue
				}
				g = i
			}
			st := a.devices.getStatus(d.ID)
			if !st.Online {
				continue
			}
			real := ""
			for _, x := range st.Models {
				if normModel(x) == want {
					real = x
					break
				}
			}
			k := statKey(d.ID, want)
			if real == "" || seen[k] {
				continue
			}
			seen[k] = true
			c := pickCand{modelPick: modelPick{d, real}, Member: mi, Inflight: st.Inflight, TPS: stats[k].TPS, group: g,
				Cooling: a.cool.active(d.ID, real), Full: m.MaxInflight > 0 && st.Inflight >= int64(m.MaxInflight)}
			tps := c.TPS
			if tps <= 0 {
				tps = 1 // untested: usable, after measured ones
			}
			w := m.Weight
			speed := tps * w / float64(1+st.Inflight)
			switch rt.Strategy {
			case "priority":
				c.key = float64(mi) - speed/(1+speed) // member order first, then the faster device
			case "least_busy":
				c.key = float64(1+st.Inflight) / w
			case "weighted": // random order in which each place comes first with probability w / sum(w)
				c.key = rand.ExpFloat64() / w
			default:
				c.key = -speed
			}
			if math.IsNaN(c.key) {
				c.key = math.Inf(1)
			}
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.Cooling != y.Cooling {
			return !x.Cooling
		}
		if x.Full != y.Full {
			return !x.Full
		}
		if x.group != y.group {
			return x.group < y.group
		}
		if x.key != y.key {
			return x.key < y.key
		}
		return x.TPS > y.TPS
	})
	return out, nil
}

// ---------- cooling: a place that just failed is tried last for a while ----------

const coolFor = 30 * time.Second

type coolMap struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// fail marks a model on a device, or the whole device when model is "".
func (c *coolMap) fail(dev int64, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]time.Time{}
	}
	now := time.Now()
	for k, t := range c.m {
		if now.After(t) {
			delete(c.m, k)
		}
	}
	c.m[coolKey(dev, model)] = now.Add(coolFor)
}

func (c *coolMap) ok(dev int64, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, coolKey(dev, ""))
	delete(c.m, coolKey(dev, model))
}

func (c *coolMap) active(dev int64, model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	return now.Before(c.m[coolKey(dev, "")]) || now.Before(c.m[coolKey(dev, model)])
}

func coolKey(dev int64, model string) string {
	if model == "" {
		return strconv.FormatInt(dev, 10) + "|"
	}
	return strconv.FormatInt(dev, 10) + "|" + normModel(model)
}

// tryNext: answers that mean "this device cannot serve it", not "the request is wrong".
func tryNext(status int) bool {
	return status == 404 || status == 500 || status == 502 || status == 503
}

var errTryNext = errors.New("try the next device")

// callModel sends a JSON call to the first device that can answer it (web chat, Telegram).
// send must fail when the device cannot serve the request.
func (a *App) callModel(picks []modelPick, send func(c *OllamaClient, p modelPick) error) (*modelPick, error) {
	var last error = errModelNotFound
	for i := range picks {
		p := picks[i]
		c, err := a.devices.client(p.dev.ID)
		if err != nil {
			last = err
			continue
		}
		inf := a.devices.inflightPtr(p.dev.ID)
		atomic.AddInt64(inf, 1)
		err = func() error {
			defer atomic.AddInt64(inf, -1)
			return send(c, p)
		}()
		if err == nil {
			a.cool.ok(p.dev.ID, p.model)
			return &p, nil
		}
		last = err
	}
	return nil, last
}

// ---------- renaming inside bodies ----------

// renamer replaces the real model name in answers with the name the caller used.
type renamer struct {
	from  [][]byte
	to    []byte
	names [][]byte // bare names, replaced in error texts
	disp  []byte
	fail  bool
}

func newRenamer(real, display string) *renamer {
	r := &renamer{disp: []byte(display)}
	field := func(s string) []byte { b, _ := json.Marshal(s); return append([]byte(`"model":`), b...) }
	r.to = field(display)
	names := []string{real}
	if n := strings.TrimSuffix(real, ":latest"); n != real {
		names = append(names, n)
	} else if !strings.Contains(real, ":") {
		names = []string{real + ":latest", real}
	}
	for _, n := range names {
		r.from = append(r.from, field(n))
		r.names = append(r.names, []byte(n))
	}
	return r
}

func (r *renamer) line(b []byte) []byte {
	if r == nil {
		return b
	}
	if r.fail || bytes.HasPrefix(b, []byte(`{"error"`)) { // error text such as: model "qwen3:8b" not found
		for _, n := range r.names {
			if bytes.Contains(b, n) {
				return bytes.ReplaceAll(b, n, r.disp)
			}
		}
		return b
	}
	for _, f := range r.from {
		if bytes.Contains(b, f) {
			return bytes.Replace(b, f, r.to, 1)
		}
	}
	return b
}

// withModel returns the JSON body with its model field set to name.
func withModel(m map[string]any, name string) []byte {
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	if _, has := cp["model"]; has || cp["name"] == nil {
		cp["model"] = name
	} else {
		cp["name"] = name
	}
	b, _ := json.Marshal(cp)
	return b
}

// publicShow keeps what clients need from /api/show (abilities, context length) and drops
// everything that names the real model.
func publicShow(resp *http.Response) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	if err != nil {
		return err
	}
	var m struct {
		Capabilities []string       `json:"capabilities"`
		Info         map[string]any `json:"model_info"`
	}
	json.Unmarshal(raw, &m)
	info := map[string]any{"general.architecture": "model"}
	for k, v := range m.Info {
		for _, s := range []string{"context_length", "embedding_length"} {
			if strings.HasSuffix(k, "."+s) {
				info["model."+s] = v
			}
		}
	}
	if m.Capabilities == nil {
		m.Capabilities = []string{}
	}
	b, _ := json.Marshal(map[string]any{"capabilities": m.Capabilities, "model_info": info, "details": map[string]any{"format": "gguf"}})
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	return nil
}

// ---------- what a user sees ----------

// visibleModels lists the models a caller may use: route names first replace the real names they
// cover, admins keep seeing both.
func (a *App) visibleModels(v modelViewer) []*ModelEntry {
	entries := a.allModels(v.groups)
	routes := a.modelRoutes()
	meta := a.modelMeta()
	var out []*ModelEntry
	for _, rt := range routes {
		if !rt.Enabled {
			continue
		}
		if e := a.routeEntry(v, rt, entries, meta[normModel(rt.Name)]); e != nil {
			out = append(out, e)
		}
	}
	for _, e := range entries {
		if routes.find(e.Name) != nil || (!v.admin && routes.covers(e.Name, realHide, realBlock)) || !a.mayUse(v, e.Name, "") {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (a *App) routeEntry(v modelViewer, rt *ModelRoute, entries []*ModelEntry, meta ModelMeta) *ModelEntry {
	var e *ModelEntry
	var first *ModelEntry
	onDevice := map[int64]int{}
	for _, m := range rt.Members {
		if !m.Enabled || !a.mayUse(v, m.Model, rt.Name) {
			continue
		}
		for _, x := range entries {
			if normModel(x.Name) != normModel(m.Model) {
				continue
			}
			for _, d := range x.Devices {
				if m.DeviceID != 0 && m.DeviceID != d.ID {
					continue
				}
				if e == nil {
					first = x
					e = &ModelEntry{Name: rt.Name, Title: rt.Title, Description: rt.Description, Route: true, Size: x.Size, Family: x.Family,
						Params: x.Params, Quant: x.Quant, Capabilities: append([]string{}, x.Capabilities...), Kinds: append([]string{}, x.Kinds...), Icon: rt.Icon}
				} else { // only promise what every member can do
					e.Capabilities = intersect(e.Capabilities, x.Capabilities)
					e.Kinds = intersect(e.Kinds, x.Kinds)
				}
				if i, ok := onDevice[d.ID]; ok {
					e.Devices[i].TPS = max(e.Devices[i].TPS, d.TPS)
				} else {
					onDevice[d.ID] = len(e.Devices)
					e.Devices = append(e.Devices, d)
				}
				if d.TPS > e.TPS {
					e.TPS, e.TTFT, e.OKRate = d.TPS, x.TTFT, x.OKRate
				}
			}
		}
	}
	if e == nil {
		return nil
	}
	if len(rt.Kinds) > 0 {
		e.Kinds = rt.Kinds
	} else if len(e.Kinds) == 0 {
		e.Kinds = detectKinds("", e.Capabilities)
	}
	e.Weight = 1
	if meta.Weight > 0 {
		e.Weight = meta.Weight
	}
	e.Score = e.TPS * e.Weight
	e.Strengths = meta.Strengths
	if e.Strengths == "" {
		e.Strengths = rt.Description
	}
	if e.Strengths == "" {
		n := first.Name
		if rt.RealNames == realBlock {
			n = ""
		}
		e.Strengths = guessStrengths(n, e.Capabilities)
	}
	raw := map[string]any{}
	if rt.RealNames == realBlock && !v.admin {
		e.Size, e.Family, e.Params, e.Quant = 0, "", "", ""
		raw["size"] = 0
		raw["digest"] = ""
		raw["details"] = map[string]any{"format": "gguf"}
	} else {
		for k, x := range first.Raw {
			raw[k] = x
		}
	}
	if t, ok := first.Raw["modified_at"]; ok {
		raw["modified_at"] = t
	}
	raw["capabilities"] = e.Capabilities
	raw["name"], raw["model"] = rt.Name, rt.Name
	e.Raw = raw
	return e
}

func intersect(a, b []string) []string {
	out := []string{}
	for _, x := range a {
		for _, y := range b {
			if x == y {
				out = append(out, x)
				break
			}
		}
	}
	return out
}

func openAIModel(e *ModelEntry) map[string]any {
	m := map[string]any{"id": e.Name, "object": "model", "created": 0, "owned_by": "ollamadeck"}
	if e.Title != "" {
		m["name"] = e.Title
	}
	if e.Description != "" {
		m["description"] = e.Description
	}
	return m
}

// ---------- edge ----------

// edgeRoutes rewrites the routes for one device: its own members apply to "any device" there,
// members on other devices are switched off (kept so their real names stay hidden).
func (a *App) edgeRoutes(dev int64) string {
	rs := a.modelRoutes()
	for _, r := range rs {
		for i := range r.Members {
			m := &r.Members[i]
			if m.DeviceID != 0 && m.DeviceID != dev {
				m.Enabled = false
			}
			m.DeviceID = 0
		}
	}
	if len(rs) == 0 {
		return ""
	}
	b, _ := json.Marshal(rs)
	return string(b)
}

// ---------- HTTP (admin) ----------

var (
	routeNameRe   = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._:/\-]{0,99}$`)
	modelRoutesMu sync.Mutex
)

func isEmbedEntry(e *ModelEntry) bool { return !entryCanChat(e) }

func modelBase(name string) string {
	b, _, _ := strings.Cut(strings.ToLower(name), ":")
	if i := strings.LastIndexByte(b, '/'); i >= 0 {
		b = b[i+1:]
	}
	return b
}

func (a *App) validRoute(r *ModelRoute, all modelRoutes) error {
	r.Name, r.Title, r.Description = strings.TrimSpace(r.Name), strings.TrimSpace(r.Title), strings.TrimSpace(r.Description)
	if !routeNameRe.MatchString(r.Name) {
		return errors.New("调用名只能用文字、数字和 . _ - : /，以文字或数字开头，最多 100 个字")
	}
	if strings.EqualFold(r.Name, "auto") || normModel(r.Name) == "auto:latest" {
		return errors.New("auto 是保留名称，请换一个")
	}
	if len([]rune(r.Title)) > 60 || len([]rune(r.Description)) > 300 {
		return errors.New("显示名最多 60 字，说明最多 300 字")
	}
	kinds, ok := validKinds(r.Kinds)
	if !ok {
		return errors.New("未知的用途")
	}
	r.Kinds = kinds
	r.Icon = strings.TrimSpace(r.Icon)
	if len([]rune(r.Icon)) > 10 || strings.ContainsFunc(r.Icon, unicode.IsControl) {
		return errors.New("符号太长，请用一个表情或一两个字")
	}
	for _, x := range all {
		if x.ID != r.ID && normModel(x.Name) == normModel(r.Name) {
			return errors.New("已经有同名的调配：" + x.Name)
		}
	}
	switch r.Strategy {
	case "fastest", "least_busy", "weighted", "priority":
	case "":
		r.Strategy = "fastest"
	default:
		return errors.New("未知的调配方式")
	}
	switch r.RealNames {
	case realShow, realHide, realBlock:
	case "":
		r.RealNames = realHide
	default:
		return errors.New("未知的真实名称设置")
	}
	if len(r.Members) == 0 || len(r.Members) > 100 {
		return errors.New("至少选择一个模型，最多 100 个")
	}
	known := map[string]*ModelEntry{}
	for _, e := range a.allModels(nil) {
		known[normModel(e.Name)] = e
	}
	seen := map[string]bool{}
	embed, chat, base := false, false, ""
	for i := range r.Members {
		m := &r.Members[i]
		m.Model = strings.TrimSpace(m.Model)
		if !validModelName(m.Model) {
			return errors.New("模型名不正确：" + m.Model)
		}
		if m.Weight == 0 {
			m.Weight = 1
		}
		if m.Weight < 0.01 || m.Weight > 1000 || math.IsNaN(m.Weight) || m.MaxInflight < 0 {
			return errors.New("权重需要在 0.01 到 1000 之间，并发上限不能为负")
		}
		k := statKey(m.DeviceID, normModel(m.Model))
		if seen[k] {
			return errors.New("重复的成员：" + m.Model)
		}
		seen[k] = true
		if e := known[normModel(m.Model)]; e != nil {
			if isEmbedEntry(e) {
				if embed && base != modelBase(m.Model) {
					return errors.New("不同的向量模型算出的向量互不兼容，不能放在同一组：" + base + "、" + modelBase(m.Model))
				}
				embed, base = true, modelBase(m.Model)
			} else {
				chat = true
			}
		}
	}
	if embed && chat {
		return errors.New("向量模型和对话模型不能放在同一组")
	}
	return nil
}

type routeTarget struct {
	pickCand
	DeviceID int64  `json:"device_id"`
	Device   string `json:"device"`
	Model    string `json:"model"`
}

func (a *App) hModelRoutes(w http.ResponseWriter, r *http.Request) {
	routes := a.modelRoutes()
	entries := a.allModels(nil)
	detected := map[string][]string{}
	for _, e := range entries {
		detected[e.Name] = e.Kinds
	}
	out := []map[string]any{}
	admin := modelViewer{uid: currentUser(r).ID, admin: true}
	for _, rt := range routes {
		targets := []routeTarget{}
		cs, _ := a.routeCands(admin, rt)
		for _, c := range cs {
			targets = append(targets, routeTarget{c, c.dev.ID, c.dev.Name, c.model})
		}
		kinds := rt.Kinds
		if e := a.routeEntry(admin, rt, entries, ModelMeta{}); e != nil {
			kinds = e.Kinds
		}
		out = append(out, map[string]any{"route": rt, "targets": targets, "kinds": orEmpty(kinds)})
	}
	devs, _ := a.devices.list()
	dl := []map[string]any{}
	for _, d := range devs {
		st := a.devices.getStatus(d.ID)
		dl = append(dl, map[string]any{"id": d.ID, "name": d.Name, "group": d.GroupName, "enabled": d.Enabled, "online": st.Online, "models": st.Models, "inflight": st.Inflight})
	}
	writeJSON(w, 200, map[string]any{"routes": out, "devices": dl, "detected": detected, "suggestions": a.suggestRoutes(routes)})
}

func (a *App) hModelRouteSave(w http.ResponseWriter, r *http.Request) {
	var in ModelRoute
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	in.ID = r.PathValue("id")
	modelRoutesMu.Lock()
	defer modelRoutesMu.Unlock()
	all := a.modelRoutes()
	if err := a.validRoute(&in, all); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.ID == "" {
		in.ID = randString(10)
		all = append(all, &in)
	} else {
		found := false
		for i := range all {
			if all[i].ID == in.ID {
				all[i], found = &in, true
			}
		}
		if !found {
			writeErr(w, 404, "这条调配已不存在")
			return
		}
	}
	if err := a.setSettingJSON("model_routes", all); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "model_route_save", in.Name, in)
	writeJSON(w, 200, in)
}

func (a *App) hModelRouteDelete(w http.ResponseWriter, r *http.Request) {
	modelRoutesMu.Lock()
	defer modelRoutesMu.Unlock()
	keep, name := modelRoutes{}, ""
	for _, x := range a.modelRoutes() {
		if x.ID == r.PathValue("id") {
			name = x.Name
			continue
		}
		keep = append(keep, x)
	}
	if name == "" {
		writeErr(w, 404, "这条调配已不存在")
		return
	}
	if err := a.setSettingJSON("model_routes", keep); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "model_route_delete", name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

type routeSuggestion struct {
	Name    string        `json:"name"`
	Members []RouteMember `json:"members"`
	Devices int           `json:"devices"`
	Same    bool          `json:"same"` // identical model files (same digest)
}

var (
	reSizeTok  = regexp.MustCompile(`-?\d+(\.\d+)?[bm]\b`)
	reQuantTok = regexp.MustCompile(`-?(i?q\d(_[a-z0-9]+)*|fp?16|bf16)$`)
)

// sameKind groups equivalent models: same family name and size, any quantisation or source.
func sameKind(e *ModelEntry) string {
	base := strings.TrimSuffix(modelBase(e.Name), "-gguf")
	base = reQuantTok.ReplaceAllString(base, "")
	base = strings.TrimSuffix(reSizeTok.ReplaceAllString(base, ""), "-instruct")
	_, tag, _ := strings.Cut(strings.ToLower(e.Name), ":")
	for _, s := range []string{"base", "text", "thinking", "cloud"} { // different behaviour, not just another copy
		if strings.Contains(tag, s) {
			base += "+" + s
		}
	}
	return base + "|" + strings.ToLower(e.Params)
}

func (a *App) suggestRoutes(routes modelRoutes) []routeSuggestion {
	type grp struct {
		names   []*ModelEntry
		devs    map[int64]bool
		digests map[string]bool
	}
	by := map[string]*grp{}
	for _, e := range a.allModels(nil) {
		if e.Params == "" || routes.covers(e.Name, realShow, realHide, realBlock) {
			continue
		}
		k := sameKind(e)
		g := by[k]
		if g == nil {
			g = &grp{devs: map[int64]bool{}, digests: map[string]bool{}}
			by[k] = g
		}
		g.names = append(g.names, e)
		dg, _ := e.Raw["digest"].(string)
		g.digests[dg] = true
		for _, d := range e.Devices {
			g.devs[d.ID] = true
		}
	}
	out := []routeSuggestion{}
	for _, g := range by {
		if len(g.devs) < 2 {
			continue
		}
		sort.Slice(g.names, func(i, j int) bool {
			if len(g.names[i].Devices) != len(g.names[j].Devices) {
				return len(g.names[i].Devices) > len(g.names[j].Devices)
			}
			return len(g.names[i].Name) < len(g.names[j].Name)
		})
		s := routeSuggestion{Devices: len(g.devs), Same: len(g.digests) == 1 && !g.digests[""]}
		_, tag, _ := strings.Cut(g.names[0].Name, ":")
		s.Name = modelBase(g.names[0].Name)
		if tag != "" && tag != "latest" {
			s.Name += "-" + strings.ToLower(tag)
		}
		for _, e := range g.names {
			s.Members = append(s.Members, RouteMember{Model: e.Name, Weight: 1, Enabled: true})
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (a *App) modelRouteRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/admin/model-routes", "admin", a.hModelRoutes)
	api("GET /panel/api/admin/model-access", "admin", a.hModelAccess)
	api("POST /panel/api/admin/model-routes", "admin", a.hModelRouteSave)
	api("PUT /panel/api/admin/model-routes/{id}", "admin", a.hModelRouteSave)
	api("DELETE /panel/api/admin/model-routes/{id}", "admin", a.hModelRouteDelete)
}

func logPickFailure(p modelPick, why any) {
	log.Printf("model route: %s on %s failed (%s), trying the next device", p.model, p.dev.Name, fmt.Sprint(why))
}
