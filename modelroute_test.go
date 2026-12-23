// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeOllama is one device; it answers only for its own models, like the real thing.
type fakeOllama struct {
	*httptest.Server
	id    int64
	hits  atomic.Int64
	fail  atomic.Int64 // status to answer with, 0 = work
	delay time.Duration
}

func addFakeDevice(t *testing.T, app *App, name string, models ...string) *fakeOllama {
	t.Helper()
	f := &fakeOllama{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		m, _ := in["model"].(string)
		f.hits.Add(1)
		if s := f.fail.Load(); s != 0 {
			w.WriteHeader(int(s))
			fmt.Fprintf(w, `{"error":"model %q failed"}`, m)
			return
		}
		known := false
		for _, x := range models {
			known = known || x == m
		}
		if !known {
			w.WriteHeader(404)
			fmt.Fprintf(w, `{"error":"model %q not found"}`, m)
			return
		}
		switch r.URL.Path {
		case "/api/show":
			fmt.Fprintf(w, `{"modelfile":"FROM %s","template":"x","details":{"family":"qwen3"},"model_info":{"general.architecture":"qwen3","general.basename":"Qwen3","qwen3.context_length":40960},"capabilities":["completion"]}`, m)
		case "/v1/chat/completions":
			if in["stream"] == true {
				for i := 0; i < 3; i++ {
					fmt.Fprintf(w, "data: {\"id\":\"1\",\"model\":%q,\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", m)
					w.(http.Flusher).Flush()
					time.Sleep(f.delay)
				}
				fmt.Fprintf(w, "data: {\"id\":\"1\",\"model\":%q,\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n", m)
				return
			}
			b := fmt.Sprintf(`{"id":"1","model":%q,"choices":[{"message":{"content":"I said \"model\":\"%s\""}}],"usage":{"prompt_tokens":5,"completion_tokens":7}}`, m, m)
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			io.WriteString(w, b)
		default:
			fmt.Fprintf(w, `{"model":%q,"message":{"content":"hi"},"done":true,"prompt_eval_count":5,"eval_count":7}`+"\n", m)
		}
	}))
	t.Cleanup(f.Close)
	id, err := app.db.Insert(`INSERT INTO devices(name,kind,created_at) VALUES(?,'ssh',1)`, name)
	if err != nil {
		t.Fatal(err)
	}
	f.id = id
	st := &DeviceStatus{Online: true, Models: models}
	for _, m := range models {
		caps := []any{"completion"}
		if strings.Contains(m, "embed") || strings.Contains(m, "bge") {
			caps = []any{"embedding"}
		}
		st.Tags = append(st.Tags, map[string]any{"name": m, "model": m, "digest": "d-" + m, "size": 1e9, "capabilities": caps,
			"details": map[string]any{"family": strings.Split(m, ":")[0], "parameter_size": "8.2B", "quantization_level": "Q4_K_M"}})
	}
	app.devices.mu.Lock()
	app.devices.status[id] = st
	app.devices.clients[id] = &OllamaClient{base: f.URL}
	app.devices.mu.Unlock()
	return f
}

type routeEnv struct {
	app       *App
	gw        *httptest.Server
	user, adm string // API keys
	uid       int64
}

func newRouteEnv(t *testing.T) *routeEnv {
	app := newTestApp(t)
	app.db.Exec(`DELETE FROM devices`)
	app.setSetting("allow_key_without_ip", "1")
	e := &routeEnv{app: app}
	aid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('root','x','admin',1)`)
	e.uid, _ = app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('bob','x','user',1)`)
	var err error
	if _, e.user, err = app.createKey(e.uid, KeyInput{Name: "u", Scopes: []string{"inference", "embed"}}); err != nil {
		t.Fatal(err)
	}
	if _, e.adm, err = app.createKey(aid, KeyInput{Name: "a", Scopes: []string{"inference", "embed"}}); err != nil {
		t.Fatal(err)
	}
	e.gw = httptest.NewServer(app.gatewayHandler(EntryLAN))
	t.Cleanup(func() { e.gw.Close(); time.Sleep(50 * time.Millisecond) }) // let the log goroutines finish
	return e
}

func (e *routeEnv) call(t *testing.T, key, method, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, e.gw.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(path, err)
	}
	return resp.StatusCode, string(b)
}

func (e *routeEnv) set(t *testing.T, rs ...*ModelRoute) {
	t.Helper()
	for i, r := range rs {
		r.ID, r.Enabled = fmt.Sprint(i), true
		for j := range r.Members {
			r.Members[j].Enabled = true
		}
		if err := e.app.validRoute(r, rs); err != nil {
			t.Fatal(err)
		}
	}
	e.app.setSettingJSON("model_routes", rs)
	e.app.cool = coolMap{}
}

const chatBody = `{"model":"chat-pro","messages":[{"role":"user","content":"hi"}]}`

func TestRouteRenameAndFailover(t *testing.T) {
	e := newRouteEnv(t)
	a := addFakeDevice(t, e.app, "a", "qwen3:8b")
	b := addFakeDevice(t, e.app, "b", "hf.co/x/Qwen3-8B-GGUF:Q4_K_M")
	e.set(t, &ModelRoute{Name: "chat-pro", Title: "专业", Strategy: "priority", RealNames: realBlock, Members: []RouteMember{
		{DeviceID: a.id, Model: "qwen3:8b"}, {Model: "hf.co/x/Qwen3-8B-GGUF:Q4_K_M"}}})

	st, body := e.call(t, e.user, "POST", "/v1/chat/completions", chatBody)
	if st != 200 || !strings.Contains(body, `"model":"chat-pro"`) || a.hits.Load() != 1 || b.hits.Load() != 0 {
		t.Fatal(st, body, a.hits.Load(), b.hits.Load())
	}
	if !strings.Contains(body, `I said \"model\":\"qwen3:8b\"`) {
		t.Fatal("answer text must not be rewritten", body)
	}
	st, body = e.call(t, e.user, "POST", "/v1/chat/completions", `{"model":"chat-pro","stream":true,"messages":[]}`)
	if st != 200 || strings.Count(body, `"model":"chat-pro"`) != 3 || strings.Contains(body, "qwen3") || strings.Contains(body, "usage") {
		t.Fatal(st, body)
	}
	// the first device breaks: the next one answers, and the first is left alone for a while
	a.fail.Store(500)
	n := a.hits.Load()
	for i := 0; i < 3; i++ {
		if st, body = e.call(t, e.user, "POST", "/api/chat", chatBody); st != 200 || !strings.Contains(body, `"model":"chat-pro"`) {
			t.Fatal(st, body)
		}
	}
	if a.hits.Load() != n+1 || b.hits.Load() != 3 {
		t.Fatal("cooling", a.hits.Load()-n, b.hits.Load())
	}
	// both broken: the error must not name the real model
	b.fail.Store(500)
	if st, body = e.call(t, e.user, "POST", "/api/chat", chatBody); st != 500 || strings.Contains(strings.ToLower(body), "qwen3") {
		t.Fatal(st, body)
	}
	// unreachable device
	a.fail.Store(0)
	b.fail.Store(0)
	e.app.cool = coolMap{}
	a.Close()
	if st, body = e.call(t, e.user, "POST", "/api/chat", chatBody); st != 200 {
		t.Fatal(st, body)
	}
	// logs are written in the background, in any order: 2 answers from a, 4 from b
	var onA, onB, tok int64
	for i := 0; i < 60 && (onA != 2 || onB != 4 || tok != 6*7); i++ {
		time.Sleep(50 * time.Millisecond)
		q := `SELECT COUNT(*) FROM request_logs WHERE status=200 AND model='chat-pro' AND upstream_model=?`
		e.app.db.QueryRow(q, "qwen3:8b").Scan(&onA)
		e.app.db.QueryRow(q, "hf.co/x/Qwen3-8B-GGUF:Q4_K_M").Scan(&onB)
		e.app.db.QueryRow(`SELECT COALESCE(SUM(completion_tokens),0) FROM usage_daily WHERE model='chat-pro'`).Scan(&tok)
	}
	if onA != 2 || onB != 4 || tok != 6*7 {
		t.Fatal(onA, onB, tok)
	}
	for _, d := range []*fakeOllama{a, b} {
		if n := atomic.LoadInt64(e.app.devices.inflightPtr(d.id)); n != 0 {
			t.Fatal("inflight leaked", n)
		}
	}
}

func TestRouteVisibility(t *testing.T) {
	e := newRouteEnv(t)
	addFakeDevice(t, e.app, "a", "qwen3:8b", "gemma3:4b")
	rt := &ModelRoute{Name: "chat-pro", RealNames: realBlock, Members: []RouteMember{{Model: "qwen3:8b"}}}
	e.set(t, rt)
	for _, p := range []string{"/v1/models", "/api/tags", "/api/ps", "/v1/models/chat-pro"} {
		if st, b := e.call(t, e.user, "GET", p, ""); st != 200 || strings.Contains(b, "qwen3") || (p != "/api/ps" && !strings.Contains(b, "chat-pro")) {
			t.Fatal(p, st, b)
		}
	}
	if st, b := e.call(t, e.user, "POST", "/api/show", `{"model":"chat-pro"}`); st != 200 || strings.Contains(strings.ToLower(b), "qwen3") || !strings.Contains(b, "40960") {
		t.Fatal(st, b)
	}
	if st, b := e.call(t, e.user, "GET", "/v1/models/qwen3:8b", ""); st != 404 {
		t.Fatal(st, b)
	}
	real := `{"model":"qwen3:8b","messages":[]}`
	if st, _ := e.call(t, e.user, "POST", "/api/chat", real); st != 404 {
		t.Fatal("blocked real name", st)
	}
	if st, _ := e.call(t, e.adm, "POST", "/api/chat", real); st != 200 {
		t.Fatal("admin real name", st)
	}
	if _, b := e.call(t, e.adm, "GET", "/v1/models", ""); !strings.Contains(b, "qwen3:8b") || !strings.Contains(b, "chat-pro") {
		t.Fatal(b)
	}
	rt.RealNames = realHide
	e.set(t, rt)
	if _, b := e.call(t, e.user, "GET", "/v1/models", ""); strings.Contains(b, "qwen3") {
		t.Fatal(b)
	}
	if st, _ := e.call(t, e.user, "POST", "/api/chat", real); st != 200 {
		t.Fatal("hidden real names stay callable", st)
	}
	// auto and allow-lists
	if st, b := e.call(t, e.user, "POST", "/api/chat", `{"model":"auto","messages":[]}`); st != 200 {
		t.Fatal(st, b)
	}
	allow := func(m string) {
		e.app.db.Exec(`UPDATE users SET allowed_models=? WHERE id=?`, jsonStr([]string{m}), e.uid)
	}
	for m, want := range map[string]int{"chat-pro": 200, "qwen3:8b": 200, "gemma3:4b": 403} {
		allow(m)
		if st, b := e.call(t, e.user, "POST", "/api/chat", chatBody); st != want {
			t.Fatal(m, st, b)
		}
	}
	// the commercial whitelist looks at the real model, whatever the route is called
	allow("chat-pro")
	e.app.setSettingJSON("portal", PortalConfig{CommercialOnly: true})
	commercialCache.reset()
	if st, _ := e.call(t, e.user, "POST", "/api/chat", chatBody); st != 403 {
		t.Fatal("unlicensed model through a route", st)
	}
	e.app.db.Exec(`INSERT INTO model_licenses(pattern,license,commercial_ok,created_at) VALUES('qwen3','Apache-2.0',1,1)`)
	commercialCache.reset()
	if st, _ := e.call(t, e.user, "POST", "/api/chat", chatBody); st != 200 {
		t.Fatal(st)
	}
	// calls without a model still work
	if st, b := e.call(t, e.user, "GET", "/api/version", ""); st == 403 {
		t.Fatal(st, b)
	}
}

func TestRouteStrategies(t *testing.T) {
	e := newRouteEnv(t)
	a := addFakeDevice(t, e.app, "a", "qwen3:8b")
	b := addFakeDevice(t, e.app, "b", "qwen3:8b")
	v := modelViewer{admin: true, uid: 1}
	first := func() int64 {
		p, _, err := e.app.pickModel(v, "r")
		if err != nil || len(p) != 2 {
			t.Fatal(err, len(p))
		}
		return p[0].dev.ID
	}
	set := func(s string, wa, wb float64, limitA int) {
		e.set(t, &ModelRoute{Name: "r", Strategy: s, Members: []RouteMember{
			{DeviceID: a.id, Model: "qwen3:8b", Weight: wa, MaxInflight: limitA}, {DeviceID: b.id, Model: "qwen3:8b", Weight: wb}}})
	}
	set("weighted", 3, 1, 0)
	n := 0
	for i := 0; i < 2000; i++ {
		if first() == a.id {
			n++
		}
	}
	if n < 1400 || n > 1600 {
		t.Fatal("3:1 split", n)
	}
	e.app.db.Exec(`INSERT INTO model_stats(device_id,model,tps) VALUES(?,?,50)`, b.id, "qwen3:8b")
	set("fastest", 1, 1, 0)
	if first() != b.id {
		t.Fatal("fastest")
	}
	set("priority", 1, 1, 1)
	if first() != a.id {
		t.Fatal("priority")
	}
	atomic.AddInt64(e.app.devices.inflightPtr(a.id), 1)
	if first() != b.id {
		t.Fatal("full device goes last")
	}
	set("least_busy", 1, 1, 0)
	if first() != b.id {
		t.Fatal("least busy")
	}
}

// a caller that hangs up mid-answer must not leave the device marked busy
func TestRouteInflightOnHangup(t *testing.T) {
	e := newRouteEnv(t)
	a := addFakeDevice(t, e.app, "a", "qwen3:8b")
	a.delay = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", e.gw.URL+"/v1/chat/completions", strings.NewReader(`{"model":"qwen3:8b","stream":true,"messages":[]}`))
	req.Header.Set("Authorization", "Bearer "+e.user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Read(make([]byte, 10))
	cancel()
	resp.Body.Close()
	for i := 0; i < 40; i++ {
		if atomic.LoadInt64(e.app.devices.inflightPtr(a.id)) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("inflight leaked")
}

func TestRouteValidationSuggestEdge(t *testing.T) {
	e := newRouteEnv(t)
	a := addFakeDevice(t, e.app, "a", "qwen3:8b", "bge-m3", "nomic-embed-text")
	b := addFakeDevice(t, e.app, "b", "qwen3:8b-q8_0", "gemma3:4b")
	bad := []*ModelRoute{
		{Name: "auto", Members: []RouteMember{{Model: "qwen3:8b"}}},
		{Name: "a b", Members: []RouteMember{{Model: "qwen3:8b"}}},
		{Name: "x"},
		{Name: "x", Members: []RouteMember{{Model: "bge-m3"}, {Model: "nomic-embed-text"}}},
		{Name: "x", Members: []RouteMember{{Model: "bge-m3"}, {Model: "qwen3:8b"}}},
	}
	for i, r := range bad {
		if e.app.validRoute(r, nil) == nil {
			t.Fatal("accepted", i)
		}
	}
	s := e.app.suggestRoutes(nil)
	if len(s) != 1 || len(s[0].Members) != 2 || s[0].Name != "qwen3-8b" {
		t.Fatalf("%+v", s)
	}
	e.set(t, &ModelRoute{Name: "r", Members: []RouteMember{{DeviceID: a.id, Model: "qwen3:8b"}, {DeviceID: b.id, Model: "qwen3:8b-q8_0"}}})
	var rs modelRoutes
	json.Unmarshal([]byte(e.app.edgeRoutes(b.id)), &rs)
	if rs[0].Members[0].Enabled || !rs[0].Members[1].Enabled || rs[0].Members[1].DeviceID != 0 {
		t.Fatalf("%+v", rs[0].Members)
	}
}

func TestKindsAndAutoChat(t *testing.T) {
	for _, c := range []struct {
		name, caps, want string
	}{
		{"qwen3:8b", "completion,tools,thinking", "chat,reasoning"},
		{"qwen2.5vl:7b", "completion,vision", "vision,video,chat"},
		{"gemma3:4b", "completion,vision", "vision,chat"},
		{"qwen3-coder:30b", "completion,tools", "code,chat"},
		{"bge-m3", "embedding", "embed"},
		{"x/flux2-klein", "image", "image"},
		{"bge-m3", "", "embed"},
		{"deepseek-r1:7b", "", "chat,reasoning"},
	} {
		var caps []string
		if c.caps != "" {
			caps = strings.Split(c.caps, ",")
		}
		if got := strings.Join(detectKinds(c.name, caps), ","); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	e := newRouteEnv(t)
	addFakeDevice(t, e.app, "a", "qwen3:8b", "qwen3-coder:30b", "gemma3:4b")
	e.app.devices.mu.Lock()
	for _, st := range e.app.devices.status {
		for _, tag := range st.Tags {
			if tag["name"] == "gemma3:4b" {
				tag["capabilities"] = []any{"completion", "vision"}
			}
		}
	}
	e.app.devices.mu.Unlock()
	rt := &ModelRoute{Name: "eyes", Icon: "🚀", RealNames: realBlock, Members: []RouteMember{{Model: "gemma3:4b"}}}
	e.set(t, rt)
	v := e.app.userViewer(&User{ID: e.uid, Role: "user"})
	order := []string{"qwen3:8b"}
	for need, want := range map[string]string{"": "qwen3:8b", "code": "qwen3-coder:30b", "vision": "eyes"} {
		if got := e.app.autoChatModel(v, order, need); got != want {
			t.Errorf("%q: %s, want %s", need, got, want)
		}
	}
	for _, m := range e.app.visibleModels(v) {
		if m.Name == "eyes" && (m.Icon != "🚀" || strings.Join(m.Kinds, ",") != "vision,chat") {
			t.Errorf("%+v", m)
		}
	}
	rt.Kinds = []string{"video", "chat"}
	e.set(t, rt)
	if got := e.app.routeEntry(v, rt, e.app.allModels(nil), ModelMeta{}).Kinds; strings.Join(got, ",") != "video,chat" {
		t.Error(got)
	}
	if e.app.validRoute(&ModelRoute{Name: "z", Kinds: []string{"nope"}, Members: rt.Members}, nil) == nil {
		t.Error("unknown kind accepted")
	}
	if n := chatNeeds([]map[string]any{{"role": "user", "content": "see ```x```"}}); n != "code" {
		t.Error(n)
	}
}
