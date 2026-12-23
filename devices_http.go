// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ollamaFor returns the Ollama client for the device chosen in the request (X-Device header or ?device=),
// defaulting to the local device.
func (a *App) ollamaFor(r *http.Request) (*OllamaClient, *Device, error) {
	idStr := r.Header.Get("X-Device")
	if idStr == "" {
		idStr = r.URL.Query().Get("device")
	}
	id, _ := strconv.ParseInt(idStr, 10, 64)
	if id == 0 {
		id = a.devices.localID()
	}
	d, err := a.devices.get(id)
	if err != nil {
		return nil, nil, errors.New("设备不存在")
	}
	c, err := a.devices.client(id)
	return c, d, err
}

func (a *App) userGroups(u *User) []int64 {
	var g []int64
	if u != nil {
		a.getJSONCol(`SELECT group_order FROM users WHERE id=?`, u.ID, &g)
	}
	return a.liveGroups(g)
}

// liveGroups drops device groups that were deleted after the user picked them. Otherwise someone
// who had only picked deleted groups would match no device and see no models at all.
func (a *App) liveGroups(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	groups, err := a.listGroups()
	if err != nil {
		return ids
	}
	var out []int64
	for _, id := range ids {
		if slices.ContainsFunc(groups, func(g DeviceGroup) bool { return g.ID == id }) {
			out = append(out, id)
		}
	}
	return out
}

func (a *App) userModelOrder(u *User) []string {
	var m []string
	if u != nil {
		a.getJSONCol(`SELECT model_order FROM users WHERE id=?`, u.ID, &m)
	}
	return m
}

func (a *App) getJSONCol(q string, id int64, v any) {
	var s string
	if a.db.QueryRow(q, id).Scan(&s) == nil {
		json.Unmarshal([]byte(s), v)
	}
}

// hModelsAll: models across all devices (filtered by the user's device groups and allowed models),
// with measured speed and strengths. Used by chat, keys, users and the model ranking page.
func (a *App) hModelsAll(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	v := a.userViewer(u)
	entries := a.visibleModels(v)
	order := a.userModelOrder(u)
	pos := map[string]int{}
	for i, m := range order {
		pos[normModel(m)] = i + 1
	}
	models := []map[string]any{}
	for _, e := range entries {
		m := map[string]any{}
		for k, v := range e.Raw {
			m[k] = v
		}
		m["kinds"], m["icon"] = e.Kinds, e.Icon
		if e.Route {
			m["route"], m["title"], m["description"] = true, e.Title, e.Description
		}
		m["capabilities"] = e.Capabilities
		m["devices"] = e.Devices
		m["tps"] = e.TPS
		m["ttft_ms"] = e.TTFT
		m["ok_rate"] = e.OKRate
		m["weight"] = e.Weight
		m["score"] = e.Score
		m["strengths"] = e.Strengths
		m["user_rank"] = pos[normModel(e.Name)]
		models = append(models, m)
	}
	out := map[string]any{"models": models, "running": []any{}}
	if len(models) == 0 && !v.admin {
		out["empty_reason"] = a.emptyReason(v)
	}
	writeJSON(w, 200, out)
}

// ---------- devices ----------

func (a *App) hListDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := a.devices.list()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, d := range devs {
		d.Status = a.devices.getStatus(d.ID)
	}
	groups, _ := a.listGroups()
	writeJSON(w, 200, map[string]any{"devices": devs, "groups": groups, "public_key": a.devices.pubKey, "local_id": a.devices.localID()})
}

type deviceIn struct {
	Name       string `json:"name"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Auth       string `json:"auth"`
	Secret     string `json:"secret"` // password or private key; empty on edit = keep
	GroupID    *int64 `json:"group_id"`
	OllamaPort int    `json:"ollama_port"`
	Enabled    *bool  `json:"enabled"`
	Note       string `json:"note"`
	SSHCommand string `json:"ssh_command"` // optional: paste "ssh -p 12345 root@1.2.3.4 -L 8080:localhost:8080"
}

var reSSHUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@\\-]{0,63}\$?$`)

var reSSHCmd = regexp.MustCompile(`(?:-p\s*(\d+))|([A-Za-z0-9._-]+)@([A-Za-z0-9.:_-]+)`)

// parseSSHCommand understands the connect string Vast.ai and most hosts show.
func parseSSHCommand(cmd string, in *deviceIn) {
	for _, m := range reSSHCmd.FindAllStringSubmatch(cmd, -1) {
		if m[1] != "" {
			in.Port, _ = strconv.Atoi(m[1])
		}
		if m[2] != "" && m[3] != "" {
			in.Username, in.Host = m[2], m[3]
		}
	}
}

func (in *deviceIn) normalize(isNew bool) error {
	if strings.TrimSpace(in.SSHCommand) != "" {
		parseSSHCommand(in.SSHCommand, in)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Host = strings.TrimSpace(in.Host)
	in.Username = strings.TrimSpace(in.Username)
	if in.Host == "" {
		return errors.New("请填写主机地址（IP 或域名），或粘贴 SSH 连接命令")
	}
	if strings.ContainsAny(in.Host, " /\\@") {
		return errors.New("主机地址格式不对")
	}
	if in.Name == "" {
		in.Name = in.Host
	}
	if in.Port <= 0 || in.Port > 65535 {
		in.Port = 22
	}
	if in.Username == "" {
		in.Username = "root"
	}
	if !reSSHUser.MatchString(in.Username) {
		return errors.New("SSH 用户名格式不对")
	}
	if in.OllamaPort <= 0 || in.OllamaPort > 65535 {
		in.OllamaPort = 11434
	}
	switch in.Auth {
	case "password", "private_key", "manager_key":
	default:
		in.Auth = "manager_key"
	}
	if isNew && in.Auth != "manager_key" && in.Secret == "" {
		return errors.New("请填写密码或私钥")
	}
	return nil
}

func (a *App) hCreateDevice(w http.ResponseWriter, r *http.Request) {
	var in deviceIn
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := in.normalize(true); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	enc := ""
	if in.Secret != "" {
		enc, _ = a.encrypt(in.Secret)
	}
	id, err := a.db.Insert(`INSERT INTO devices(name,kind,host,port,username,auth,secret_enc,group_id,ollama_port,enabled,note,created_at) VALUES(?,'ssh',?,?,?,?,?,?,?,1,?,?)`,
		in.Name, in.Host, in.Port, in.Username, in.Auth, enc, in.GroupID, in.OllamaPort, in.Note, time.Now().Unix())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "device_create", in.Name, map[string]any{"host": in.Host, "port": in.Port, "user": in.Username})
	d, _ := a.devices.get(id)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	st := a.devices.refresh(ctx, d, true)
	writeJSON(w, 200, map[string]any{"device": d, "status": st})
}

func (a *App) hUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	var in deviceIn
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if d.Kind == "local" { // only name, group, enabled
		if in.Name == "" {
			in.Name = d.Name
		}
		en := d.Enabled
		if in.Enabled != nil {
			en = *in.Enabled
		}
		a.db.Exec(`UPDATE devices SET name=?,group_id=?,enabled=?,note=? WHERE id=?`, strings.TrimSpace(in.Name), in.GroupID, b2i(en), in.Note, id)
	} else {
		if err := in.normalize(false); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		en := d.Enabled
		if in.Enabled != nil {
			en = *in.Enabled
		}
		hostKey := d.HostKey
		if in.Host != d.Host || in.Port != d.Port {
			hostKey = "" // new machine: learn its key again
		}
		a.db.Exec(`UPDATE devices SET name=?,host=?,port=?,username=?,auth=?,group_id=?,ollama_port=?,enabled=?,note=?,host_key=? WHERE id=?`,
			in.Name, in.Host, in.Port, in.Username, in.Auth, in.GroupID, in.OllamaPort, b2i(en), in.Note, hostKey, id)
		if in.Secret != "" {
			enc, _ := a.encrypt(in.Secret)
			a.db.Exec(`UPDATE devices SET secret_enc=? WHERE id=?`, enc, id)
		}
	}
	a.devices.reset(id)
	a.audit(currentUser(r), panelIP(r), "device_update", d.Name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	if d.Kind == "local" {
		writeErr(w, 400, "本机不能删除，可以停用")
		return
	}
	a.devices.reset(id)
	a.db.Exec(`DELETE FROM devices WHERE id=?`, id)
	a.db.Exec(`DELETE FROM model_stats WHERE device_id=?`, id)
	a.audit(currentUser(r), panelIP(r), "device_delete", d.Name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hDeviceAction: test | resethostkey | install | start | stop | restart | logs
func (a *App) hDeviceAction(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	readJSON(r, &in)
	switch in.Action {
	case "test":
		a.devices.reset(id)
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		st := a.devices.refresh(ctx, d, true)
		writeJSON(w, 200, st)
		return
	case "resethostkey":
		a.db.Exec(`UPDATE devices SET host_key='' WHERE id=?`, id)
		a.devices.reset(id)
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	case "logs":
		if d.Kind == "local" {
			writeErr(w, 400, "本机日志请看「Ollama 服务」页")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var lines []string
		err := a.devices.exec(ctx, id, ollamaSetupScript(d.OllamaPort, "logs"), func(l string) { lines = append(lines, l) })
		if err != nil && len(lines) == 0 {
			writeErr(w, 502, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"logs": lines})
		return
	case "install", "start", "stop", "restart":
	default:
		writeErr(w, 400, "未知操作")
		return
	}
	if d.Kind == "local" {
		writeErr(w, 400, "本机的 Ollama 请在「Ollama 服务」页管理")
		return
	}
	title := map[string]string{"install": "安装 Ollama", "start": "启动 Ollama", "stop": "停止 Ollama", "restart": "重启 Ollama"}[in.Action]
	t := a.tasks.start("device", title+" @ "+d.Name, func(ctx context.Context, t *Task) error {
		err := a.devices.exec(ctx, id, ollamaSetupScript(d.OllamaPort, in.Action), func(l string) {
			a.tasks.update(t, func(t *Task) { t.Message = l; t.Log = append(t.Log, l) })
		})
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		a.devices.refresh(rctx, d, true)
		cancel()
		return err
	})
	a.audit(currentUser(r), panelIP(r), "device_"+in.Action, d.Name, nil)
	writeJSON(w, 202, t)
}

// ---------- device groups ----------

func (a *App) listGroups() ([]DeviceGroup, error) {
	rows, err := a.db.Query(`SELECT g.id,g.name,g.description,g.created_at,(SELECT COUNT(*) FROM devices d WHERE d.group_id=g.id) FROM device_groups g ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceGroup{}
	for rows.Next() {
		var g DeviceGroup
		rows.Scan(&g.ID, &g.Name, &g.Description, &g.CreatedAt, &g.Devices)
		out = append(out, g)
	}
	return out, nil
}

func (a *App) hListGroups(w http.ResponseWriter, r *http.Request) {
	g, err := a.listGroups()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, g)
}

func (a *App) hSaveGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Name) == "" {
		writeErr(w, 400, "请填写组名")
		return
	}
	var err error
	if in.ID > 0 {
		_, err = a.db.Exec(`UPDATE device_groups SET name=?,description=? WHERE id=?`, strings.TrimSpace(in.Name), in.Description, in.ID)
	} else {
		_, err = a.db.Insert(`INSERT INTO device_groups(name,description,created_at) VALUES(?,?,?)`, strings.TrimSpace(in.Name), in.Description, time.Now().Unix())
	}
	if err != nil {
		writeErr(w, 400, "保存失败（组名可能重复）")
		return
	}
	a.audit(currentUser(r), panelIP(r), "group_save", in.Name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDeleteGroup(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	a.db.Exec(`UPDATE devices SET group_id=NULL WHERE group_id=?`, id)
	a.db.Exec(`DELETE FROM device_groups WHERE id=?`, id)
	a.audit(currentUser(r), panelIP(r), "group_delete", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- benchmark & model meta ----------

func (a *App) hBenchSettings(w http.ResponseWriter, r *http.Request) {
	last, _ := strconv.ParseInt(a.getSetting("bench_last_run"), 10, 64)
	writeJSON(w, 200, map[string]any{"settings": a.benchSettings(), "last_run": last})
}

func (a *App) hSaveBenchSettings(w http.ResponseWriter, r *http.Request) {
	var in BenchSettings
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var qs []BenchQuestion
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Question) != "" {
			q.Question = strings.TrimSpace(q.Question)
			q.Category = strings.TrimSpace(q.Category)
			qs = append(qs, q)
		}
	}
	if len(qs) == 0 || len(qs) > 20 {
		writeErr(w, 400, "测试题需要 1–20 道")
		return
	}
	in.Questions = qs
	if in.IntervalHours < 0 {
		in.IntervalHours = 0
	}
	if in.MaxTokens <= 0 || in.MaxTokens > 4096 {
		in.MaxTokens = 256
	}
	if in.TimeoutSec < 30 || in.TimeoutSec > 3600 {
		in.TimeoutSec = 600
	}
	var ms []string
	for _, m := range in.Models {
		if m = strings.TrimSpace(m); m != "" {
			ms = append(ms, m)
		}
	}
	in.Models = ms
	a.setSettingJSON("bench", in)
	a.audit(currentUser(r), panelIP(r), "bench_settings", "", nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hRunBench(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model  string   `json:"model"`
		Models []string `json:"models"`
		Device int64    `json:"device"`
	}
	readJSON(r, &in)
	if in.Model != "" {
		in.Models = append(in.Models, in.Model)
	}
	t, err := a.startBench(in.Models, in.Device)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.setSetting("bench_last_run", strconv.FormatInt(time.Now().Unix(), 10))
	a.audit(currentUser(r), panelIP(r), "bench_run", strings.Join(in.Models, ","), nil)
	writeJSON(w, 202, t)
}

func (a *App) hBenchResults(w http.ResponseWriter, r *http.Request) {
	q := `SELECT b.id,b.ts,b.run_id,b.device_id,COALESCE(d.name,'(已删除)'),b.model,b.question,b.category,b.answer,b.tps,b.ttft_ms,b.total_ms,b.tokens,b.ok,b.error FROM bench_results b LEFT JOIN devices d ON d.id=b.device_id`
	var args []any
	if m := r.URL.Query().Get("model"); m != "" {
		q += ` WHERE b.model=?`
		args = append(args, normModel(m))
	}
	q += ` ORDER BY b.id DESC LIMIT 300`
	rows, err := a.db.Query(q, args...)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, ts, dev, ttft, total, tokens int64
		var run, dname, model, question, cat, answer, errMsg string
		var tps float64
		var ok bool
		rows.Scan(&id, &ts, &run, &dev, &dname, &model, &question, &cat, &answer, &tps, &ttft, &total, &tokens, &ok, &errMsg)
		out = append(out, map[string]any{"id": id, "ts": ts, "run_id": run, "device_id": dev, "device": dname, "model": model, "question": question,
			"category": cat, "answer": answer, "tps": tps, "ttft_ms": ttft, "total_ms": total, "tokens": tokens, "ok": ok, "error": errMsg})
	}
	writeJSON(w, 200, out)
}

func (a *App) hClearBench(w http.ResponseWriter, r *http.Request) {
	a.db.Exec(`DELETE FROM bench_results`)
	a.audit(currentUser(r), panelIP(r), "bench_clear", "", nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hSaveModelMeta(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model     string  `json:"model"`
		Weight    float64 `json:"weight"`
		Strengths string  `json:"strengths"`
	}
	if err := readJSON(r, &in); err != nil || in.Model == "" {
		writeErr(w, 400, "参数错误")
		return
	}
	if in.Weight <= 0 || in.Weight > 100 {
		writeErr(w, 400, "权重需要在 0–100 之间（默认 1）")
		return
	}
	if err := a.setModelMeta(in.Model, in.Weight, in.Strengths); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "model_meta", in.Model, in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- user preferences ----------

func (a *App) hGetPrefs(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	groups, _ := a.listGroups()
	writeJSON(w, 200, map[string]any{"model_order": orEmpty(a.userModelOrder(u)), "group_order": orEmptyI(a.userGroups(u)), "groups": groups})
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
func orEmptyI(s []int64) []int64 {
	if s == nil {
		return []int64{}
	}
	return s
}

func (a *App) hSavePrefs(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		ModelOrder []string `json:"model_order"`
		GroupOrder []int64  `json:"group_order"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(in.ModelOrder) > 200 || len(in.GroupOrder) > 100 {
		writeErr(w, 400, "列表太长")
		return
	}
	a.db.Exec(`UPDATE users SET model_order=?, group_order=? WHERE id=?`, jsonStr(cleanModels(in.ModelOrder)), jsonStr(orEmptyI(in.GroupOrder)), u.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- pull by link (Hugging Face / direct GGUF URL) ----------

var reHFQuant = regexp.MustCompile(`(?i)[._-]((?:IQ|Q)\d[A-Z0-9_]*|BF16|F16|F32)\.gguf$`)

// hfToModel converts Hugging Face links to the hf.co/... names Ollama pulls natively.
// It returns "" when the link should be downloaded directly instead.
func hfToModel(link string) (model string, direct string, err error) {
	link = strings.TrimSpace(link)
	if strings.HasPrefix(link, "hf.co/") || strings.HasPrefix(link, "huggingface.co/") {
		if strings.HasPrefix(link, "huggingface.co/") {
			link = "hf.co/" + strings.TrimPrefix(link, "huggingface.co/")
		}
		return link, "", nil
	}
	u, perr := url.Parse(link)
	if perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", "", errors.New("链接格式不对，应以 https:// 开头，或填写 hf.co/用户/仓库")
	}
	host := strings.ToLower(u.Host)
	if host == "huggingface.co" || host == "hf.co" || host == "www.huggingface.co" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return "", "", errors.New("Hugging Face 链接里没有“用户/仓库”")
		}
		repo := parts[0] + "/" + parts[1]
		if len(parts) >= 5 && (parts[2] == "blob" || parts[2] == "resolve") {
			file := parts[len(parts)-1]
			if !strings.HasSuffix(strings.ToLower(file), ".gguf") {
				return "", "", errors.New("只能拉取 GGUF 文件（Ollama 不能直接运行 safetensors 格式的仓库）")
			}
			if m := reHFQuant.FindStringSubmatch(file); m != nil {
				return "hf.co/" + repo + ":" + strings.ToUpper(m[1]), "", nil
			}
			// unusual file name: download it directly
			return "", "https://huggingface.co/" + repo + "/resolve/main/" + strings.Join(parts[4:], "/"), nil
		}
		if q := u.Query().Get("show_file_info"); q != "" {
			if m := reHFQuant.FindStringSubmatch(q); m != nil {
				return "hf.co/" + repo + ":" + strings.ToUpper(m[1]), "", nil
			}
		}
		return "hf.co/" + repo, "", nil
	}
	if strings.HasSuffix(strings.ToLower(u.Path), ".gguf") {
		return "", link, nil
	}
	return "", "", errors.New("只支持 Hugging Face 链接（仓库或 .gguf 文件）和直链 .gguf 文件")
}

var reSafeURL = regexp.MustCompile(`^https?://[A-Za-z0-9._~:/?#\[\]@!$&()*+,;=%-]+$`)

func (a *App) hPullURL(w http.ResponseWriter, r *http.Request) {
	c, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var in struct {
		URL  string `json:"url"`
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	model, direct, err := hfToModel(in.URL)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if model != "" {
		if a.pullBlocked(w, r, dev, model) {
			return
		}
		t := a.startPull(c, dev, model)
		a.audit(currentUser(r), panelIP(r), "model_pull_url", in.URL, map[string]any{"model": model, "device": dev.Name})
		writeJSON(w, 202, map[string]any{"task": t, "model": model})
		return
	}
	// direct GGUF download: the device downloads the file itself, then "ollama create"
	name := strings.TrimSpace(in.Name)
	if name == "" {
		base := direct[strings.LastIndex(direct, "/")+1:]
		if i := strings.Index(base, "?"); i >= 0 {
			base = base[:i]
		}
		name = strings.ToLower(strings.TrimSuffix(base, ".gguf"))
	}
	if !validModelName(name) || strings.ContainsAny(name, "$`;|&<>") {
		writeErr(w, 400, "模型名不合法")
		return
	}
	if !reSafeURL.MatchString(direct) {
		writeErr(w, 400, "链接里有不支持的字符")
		return
	}
	if hf := strings.TrimRight(a.getSetting("hf_endpoint"), "/"); hf != "" && strings.HasPrefix(direct, "https://huggingface.co/") {
		direct = hf + strings.TrimPrefix(direct, "https://huggingface.co")
	}
	port := 11434
	if dev.Kind != "local" {
		port = dev.OllamaPort
	}
	script := `set -eo pipefail
dir=$(mktemp -d /tmp/odk-gguf.XXXXXX); trap 'rm -rf "$dir"' EXIT
echo ">>> 下载 "` + shellQuote(direct) + `
curl -fL --retry 3 --progress-bar -o "$dir/model.gguf" ` + shellQuote(direct) + ` 2>&1 | tr '\r' '\n' | awk 'NR%20==0'
echo ">>> 下载完成 $(du -h "$dir/model.gguf" | cut -f1)，开始导入 Ollama"
printf 'FROM %s/model.gguf\n' "$dir" > "$dir/Modelfile"
OLLAMA_HOST=127.0.0.1:` + strconv.Itoa(port) + ` ollama create ` + shellQuote(name) + ` -f "$dir/Modelfile"
echo ">>> 完成："` + shellQuote(name) + `
`
	t := a.tasks.start("pull", "链接导入 "+name+" → "+dev.Name, func(ctx context.Context, t *Task) error {
		return a.devices.exec(ctx, dev.ID, script, func(l string) {
			a.tasks.update(t, func(t *Task) { t.Message = l; t.Log = append(t.Log, l) })
		})
	})
	a.audit(currentUser(r), panelIP(r), "model_pull_url", in.URL, map[string]any{"name": name, "device": dev.Name})
	writeJSON(w, 202, map[string]any{"task": t, "model": name})
}
