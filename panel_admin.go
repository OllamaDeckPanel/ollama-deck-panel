// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------- API keys ----------

func (a *App) canTouchKey(u *User, id int64) (*APIKey, bool) {
	k, err := a.getKey(id)
	if err != nil {
		return nil, false
	}
	return k, u.isAdmin() || k.UserID == u.ID
}

func (a *App) hListKeys(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	u := currentUser(r)
	uid := u.ID
	if u.isAdmin() {
		uid = 0
	}
	keys, err := a.listKeys(uid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if keys == nil {
		keys = []*APIKey{}
	}
	writeJSON(w, 200, keys)
}

func (a *App) hCreateKey(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		KeyInput
		UserID   int64  `json:"user_id"`
		TOTPCode string `json:"totp_code"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := in.KeyInput.normalize(u.isAdmin()); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(in.IPWhitelist) == 0 && a.getSetting("allow_key_without_ip") != "1" {
		writeCode(w, 400, "need_ip", "请至少填写一个允许调用的 IP（可以填多个，每行一个 IP 或网段）。网关只接受白名单内的请求")
		return
	}
	// creating a key always needs a fresh Google Authenticator code
	if err := a.verifyTOTP(r, u, in.TOTPCode); err != nil {
		code := 400
		if err == errTOTPNeedSetup {
			code = 428
		}
		writeJSON(w, code, map[string]any{"error": err.Error(), "code": totpErrCode(err), "need_totp": true, "totp_enabled": err != errTOTPNeedSetup})
		return
	}
	owner := u.ID
	if u.isAdmin() && in.UserID > 0 {
		owner = in.UserID
	}
	k, plain, err := a.createKey(owner, in.KeyInput)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "key_create", k.Name, map[string]any{"id": k.ID, "prefix": k.Prefix})
	writeJSON(w, 200, map[string]any{"key": k, "secret": plain})
}

func (a *App) hUpdateKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	u := currentUser(r)
	id := pathID(r)
	if _, ok := a.canTouchKey(u, id); !ok {
		writeErr(w, 404, "Key 不存在")
		return
	}
	var in KeyInput
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := in.normalize(u.isAdmin()); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(in.IPWhitelist) == 0 && a.getSetting("allow_key_without_ip") != "1" {
		writeErr(w, 400, "请至少保留一个允许调用的 IP")
		return
	}
	if err := a.updateKey(id, in); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "key_update", in.Name, map[string]any{"id": id})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hRevokeKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	u := currentUser(r)
	id := pathID(r)
	k, ok := a.canTouchKey(u, id)
	if !ok {
		writeErr(w, 404, "Key 不存在")
		return
	}
	a.db.Exec(`UPDATE api_keys SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, time.Now().Unix(), id)
	a.audit(u, panelIP(r), "key_revoke", k.Name, map[string]any{"id": id})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDeleteKey(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	u := currentUser(r)
	id := pathID(r)
	k, ok := a.canTouchKey(u, id)
	if !ok {
		writeErr(w, 404, "Key 不存在")
		return
	}
	a.db.Exec(`DELETE FROM api_keys WHERE id=?`, id)
	a.acl.invalidate()
	a.audit(u, panelIP(r), "key_delete", k.Name, map[string]any{"id": id})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hRevealKey shows a key's full secret again after a fresh Google Authenticator code.
func (a *App) hRevealKey(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := pathID(r)
	k, ok := a.canTouchKey(u, id)
	if !ok {
		writeErr(w, 404, "Key 不存在")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	readJSON(r, &in)
	if err := a.verifyTOTP(r, u, in.Code); err != nil {
		writeCode(w, 400, totpErrCode(err), err.Error())
		return
	}
	var enc string
	a.db.QueryRow(`SELECT key_enc FROM api_keys WHERE id=?`, id).Scan(&enc)
	if enc == "" {
		writeErr(w, 400, "这个密钥创建于旧版本，没有保存可查看的副本。需要的话请吊销后重新创建")
		return
	}
	plain, err := a.decrypt(enc)
	if err != nil {
		writeErr(w, 500, "解密失败")
		return
	}
	a.audit(u, panelIP(r), "key_reveal", k.Name, map[string]any{"id": id})
	writeJSON(w, 200, map[string]any{"secret": plain})
}

// ---------- usage & logs ----------

func (a *App) hUsage(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 365 {
		days = 30
	}
	since := time.Now().AddDate(0, 0, -days+1).Format("2006-01-02")
	filter := ""
	args := []any{since}
	if !u.isAdmin() {
		filter = ` AND t.uid=?`
		args = append(args, u.ID)
	}
	type row struct {
		Label      string `json:"label"`
		Requests   int64  `json:"requests"`
		Prompt     int64  `json:"prompt_tokens"`
		Completion int64  `json:"completion_tokens"`
	}
	query := func(group string) []row {
		out := []row{}
		rows, err := a.db.Query(`SELECT `+group+` AS label, SUM(requests), SUM(prompt_tokens), SUM(completion_tokens)
			FROM `+usageUnion+` WHERE t.date>=?`+filter+` GROUP BY `+group+` ORDER BY `+
			map[bool]string{true: "label", false: "SUM(prompt_tokens)+SUM(completion_tokens) DESC"}[group == "t.date"], args...)
		if err != nil {
			log.Printf("usage: %v", err)
			return out
		}
		defer rows.Close()
		for rows.Next() {
			var x row
			var label *string
			rows.Scan(&label, &x.Requests, &x.Prompt, &x.Completion)
			if label != nil {
				x.Label = *label
			}
			out = append(out, x)
		}
		return out
	}
	res := map[string]any{
		"by_day":    query("t.date"),
		"by_key":    query("t.klabel"),
		"by_model":  query("CASE WHEN t.model='' THEN '(未知)' ELSE t.model END"),
		"by_source": query("t.src"),
	}
	if u.isAdmin() {
		res["by_user"] = query("COALESCE((SELECT username FROM users WHERE id=t.uid), '(无用户)')")
	}
	writeJSON(w, 200, res)
}

func (a *App) hRequestLogs(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT id,ts,COALESCE(key_name,''),COALESCE(client_ip,''),COALESCE(entry,''),method,path,COALESCE(model,''),status,latency_ms,prompt_tokens,completion_tokens,COALESCE(error,''),COALESCE(upstream_model,''),COALESCE(device_id,0) FROM request_logs`
	var args []any
	var conds []string
	if !u.isAdmin() {
		conds = append(conds, `(api_key_id IN (SELECT id FROM api_keys WHERE user_id=?) OR user_id=?)`)
		args = append(args, u.ID, u.ID)
	}
	if s := r.URL.Query().Get("status"); s == "error" {
		conds = append(conds, `status>=400`)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := a.db.Query(q, args...)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	devName := map[int64]string{}
	if u.isAdmin() {
		devs, _ := a.devices.list()
		for _, d := range devs {
			devName[d.ID] = d.Name
		}
	}
	out := []map[string]any{}
	for rows.Next() {
		var id, ts, status, lat, p, c, dev int64
		var key, ip, entry, method, path, model, e, upstream string
		rows.Scan(&id, &ts, &key, &ip, &entry, &method, &path, &model, &status, &lat, &p, &c, &e, &upstream, &dev)
		row := map[string]any{"id": id, "ts": ts, "key": key, "ip": ip, "entry": entry, "method": method, "path": path,
			"model": model, "status": status, "latency_ms": lat, "prompt_tokens": p, "completion_tokens": c, "error": e}
		if u.isAdmin() { // where the gateway sent it; users only see the name they called
			row["upstream"], row["device"] = upstream, devName[dev]
		}
		out = append(out, row)
	}
	writeJSON(w, 200, out)
}

func (a *App) hAuditLogs(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT ts,COALESCE(username,''),COALESCE(ip,''),action,COALESCE(target,''),COALESCE(detail,'') FROM audit_logs ORDER BY id DESC LIMIT 300`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var ts int64
		var user, ip, action, target, detail string
		rows.Scan(&ts, &user, &ip, &action, &target, &detail)
		out = append(out, map[string]any{"ts": ts, "user": user, "ip": ip, "action": action, "target": target, "detail": detail})
	}
	writeJSON(w, 200, out)
}

// ---------- users ----------

func (a *App) hListUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT id,username,role,disabled,created_at,last_login_at,system_prompt,allowed_models,totp_enabled FROM users ORDER BY id`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var models string
		rows.Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.Created, &u.LastLogin, &u.SystemPrompt, &models, &u.TOTPEnabled)
		u.AllowedModels = parseModelList(models)
		out = append(out, u)
	}
	writeJSON(w, 200, out)
}

func (a *App) hCreateUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username, Password, Role string
		SystemPrompt             string   `json:"system_prompt"`
		AllowedModels            []string `json:"allowed_models"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(in.SystemPrompt) > maxPresetPrompt {
		writeErr(w, 400, "附加提示词太长")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Role != "admin" {
		in.Role = "user"
	}
	if in.Username == "" || len(in.Password) < 8 {
		writeErr(w, 400, "用户名不能为空，密码至少 8 位")
		return
	}
	id, err := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,system_prompt,allowed_models) VALUES(?,?,?,?,?,?)`, in.Username, hashPassword(in.Password), in.Role, time.Now().Unix(), strings.TrimSpace(in.SystemPrompt), jsonStr(cleanModels(in.AllowedModels)))
	if err != nil {
		writeErr(w, 400, "创建失败（用户名可能已存在）")
		return
	}
	if in.Role == "user" && a.portal().TrialAdminUsers {
		a.grantTrial(id)
	}
	a.audit(currentUser(r), panelIP(r), "user_create", in.Username, map[string]string{"role": in.Role})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) adminCount() int {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0`).Scan(&n)
	return n
}

func (a *App) hUpdateUser(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var in struct {
		Role     string `json:"role"`
		Disabled *bool  `json:"disabled"`
		Password string `json:"password"`
		// nil = unchanged
		ResetTOTP     bool      `json:"reset_totp"`
		SystemPrompt  *string   `json:"system_prompt"`
		AllowedModels *[]string `json:"allowed_models"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var cur User
	if err := a.db.QueryRow(`SELECT id,username,role,disabled FROM users WHERE id=?`, id).Scan(&cur.ID, &cur.Username, &cur.Role, &cur.Disabled); err != nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	demote := cur.Role == "admin" && ((in.Role != "" && in.Role != "admin") || (in.Disabled != nil && *in.Disabled))
	if demote && a.adminCount() <= 1 {
		writeErr(w, 400, "至少要保留一个可用的管理员")
		return
	}
	if in.Role == "admin" || in.Role == "user" {
		a.db.Exec(`UPDATE users SET role=? WHERE id=?`, in.Role, id)
	}
	if in.Disabled != nil {
		a.db.Exec(`UPDATE users SET disabled=? WHERE id=?`, b2i(*in.Disabled), id)
		if *in.Disabled {
			a.db.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
		}
	}
	if in.ResetTOTP {
		a.db.Exec(`UPDATE users SET totp_enabled=0, totp_secret_enc='', totp_last=0 WHERE id=?`, id)
	}
	if in.SystemPrompt != nil {
		if len(*in.SystemPrompt) > maxPresetPrompt {
			writeErr(w, 400, "附加提示词太长")
			return
		}
		a.db.Exec(`UPDATE users SET system_prompt=? WHERE id=?`, strings.TrimSpace(*in.SystemPrompt), id)
	}
	if in.AllowedModels != nil {
		a.db.Exec(`UPDATE users SET allowed_models=? WHERE id=?`, jsonStr(cleanModels(*in.AllowedModels)), id)
	}
	if in.Password != "" {
		if err := a.setPassword(cur.Username, in.Password); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	a.audit(currentUser(r), panelIP(r), "user_update", cur.Username, map[string]any{"role": in.Role, "disabled": in.Disabled, "password_reset": in.Password != ""})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDeleteUser(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	u := currentUser(r)
	if id == u.ID {
		writeErr(w, 400, "不能删除自己")
		return
	}
	var name, role string
	if err := a.db.QueryRow(`SELECT username,role FROM users WHERE id=?`, id).Scan(&name, &role); err != nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	if role == "admin" && a.adminCount() <= 1 {
		writeErr(w, 400, "至少要保留一个管理员")
		return
	}
	a.db.Exec(`DELETE FROM users WHERE id=?`, id)
	a.acl.invalidate()
	a.audit(u, panelIP(r), "user_delete", name, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- IP rules ----------

func (a *App) hListRules(w http.ResponseWriter, r *http.Request) {
	rules, err := a.listRules("global")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if rules == nil {
		rules = []IPRule{}
	}
	var keyless []string
	a.getSettingJSON("lan_keyless_cidrs", &keyless)
	if keyless == nil {
		keyless = []string{}
	}
	writeJSON(w, 200, map[string]any{"rules": rules, "lan_keyless_cidrs": keyless, "lan_presets": LANPresets, "your_ip": panelIP(r)})
}

func (a *App) hCreateRule(w http.ResponseWriter, r *http.Request) {
	var in IPRule
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Scope = "global"
	if err := validateRule(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	_, err := a.db.Exec(`INSERT INTO ip_rules(scope,cidr,action,entry,note,created_at) VALUES('global',?,?,?,?,?)`, in.CIDR, in.Action, in.Entry, in.Note, time.Now().Unix())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.acl.invalidate()
	a.audit(currentUser(r), panelIP(r), "ip_rule_create", in.CIDR, in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDeleteRule(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	a.db.Exec(`DELETE FROM ip_rules WHERE id=? AND scope='global'`, id)
	a.acl.invalidate()
	a.audit(currentUser(r), panelIP(r), "ip_rule_delete", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTestRule(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP    string `json:"ip"`
		Entry string `json:"entry"`
		KeyID int64  `json:"key_id"`
	}
	readJSON(r, &in)
	ip, ok := parseIP(in.IP)
	if !ok {
		writeErr(w, 400, "IP 格式错误")
		return
	}
	if in.Entry != EntryLAN {
		in.Entry = EntryTunnel
	}
	steps := []string{}
	allowed, why := a.acl.checkGlobal(ip, in.Entry)
	if !allowed {
		writeJSON(w, 200, map[string]any{"allowed": false, "reason": "全局规则: " + why})
		return
	}
	steps = append(steps, "全局规则通过")
	if in.KeyID > 0 {
		if ok, why := a.acl.checkKey(in.KeyID, ip, in.Entry); !ok {
			writeJSON(w, 200, map[string]any{"allowed": false, "reason": "Key 规则: " + why})
			return
		}
		steps = append(steps, "Key 级规则通过")
	} else if in.Entry == EntryLAN && a.acl.keylessAllowed(ip) {
		steps = append(steps, "该 IP 在局域网免 Key 列表中")
	} else {
		steps = append(steps, "仍需携带有效 API Key")
	}
	writeJSON(w, 200, map[string]any{"allowed": true, "reason": strings.Join(steps, "；")})
}

// ---------- settings ----------

type PanelSettings struct {
	HTTPProxy        string   `json:"http_proxy"`
	LogRetentionDays int      `json:"log_retention_days"`
	LANKeylessCIDRs  []string `json:"lan_keyless_cidrs"`
	// nil = unchanged (older pages send only the fields above)
	HFEndpoint        *string `json:"hf_endpoint"`
	AllowKeyWithoutIP *bool   `json:"allow_key_without_ip"`
	TunnelMaxInflight *int    `json:"tunnel_max_inflight"` // 0 = auto (180 on quick tunnels)
	CFHeartbeat       *bool   `json:"cf_heartbeat"`        // keep-alive bytes against the 100 s limit
	AsyncTimeoutMin   *int    `json:"async_timeout_min"`   // longest async job
	TerminalEnabled   *bool   `json:"terminal_enabled"`    // web terminal for devices
}

func (a *App) hGetSettings(w http.ResponseWriter, r *http.Request) {
	s := PanelSettings{HTTPProxy: a.getSetting("http_proxy"), LANKeylessCIDRs: []string{}}
	s.LogRetentionDays, _ = strconv.Atoi(a.getSetting("log_retention_days"))
	if s.LogRetentionDays == 0 {
		s.LogRetentionDays = 30
	}
	a.getSettingJSON("lan_keyless_cidrs", &s.LANKeylessCIDRs)
	hf := a.getSetting("hf_endpoint")
	ak := a.getSetting("allow_key_without_ip") == "1"
	s.HFEndpoint, s.AllowKeyWithoutIP = &hf, &ak
	tmi, _ := strconv.Atoi(a.getSetting("tunnel_max_inflight"))
	hb := a.getSetting("cf_heartbeat") != "0"
	s.TunnelMaxInflight, s.CFHeartbeat = &tmi, &hb
	atm := int(asyncTimeout(a) / time.Minute)
	s.AsyncTimeoutMin = &atm
	te := a.terminalEnabled()
	s.TerminalEnabled = &te
	writeJSON(w, 200, map[string]any{"settings": s, "config": map[string]string{
		"panel_addr": a.cfg.PanelAddr, "tunnel_addr": a.cfg.TunnelAddr, "lan_addr": a.cfg.LanAddr, "ollama_url": a.cfg.OllamaURL, "data_dir": a.cfg.DataDir,
		"database": a.db.Kind(), "container_mode": strconv.FormatBool(a.cfg.ManageOllama),
	}})
}

func (a *App) hSaveSettings(w http.ResponseWriter, r *http.Request) {
	var in PanelSettings
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.HTTPProxy = strings.TrimSpace(in.HTTPProxy)
	if in.HTTPProxy != "" && !strings.HasPrefix(in.HTTPProxy, "http://") && !strings.HasPrefix(in.HTTPProxy, "https://") && !strings.HasPrefix(in.HTTPProxy, "socks5://") {
		writeErr(w, 400, "代理地址需以 http:// / https:// / socks5:// 开头")
		return
	}
	cidrs := []string{}
	for _, c := range in.LANKeylessCIDRs {
		if strings.TrimSpace(c) == "" {
			continue
		}
		p, err := parseCIDR(c)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cidrs = append(cidrs, p.String())
	}
	if in.LogRetentionDays <= 0 {
		in.LogRetentionDays = 30
	}
	if in.HFEndpoint != nil {
		v := strings.TrimRight(strings.TrimSpace(*in.HFEndpoint), "/")
		if v != "" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			writeErr(w, 400, "Hugging Face 镜像地址需以 https:// 开头")
			return
		}
		a.setSetting("hf_endpoint", v)
	}
	if in.AllowKeyWithoutIP != nil {
		a.setSetting("allow_key_without_ip", map[bool]string{true: "1", false: "0"}[*in.AllowKeyWithoutIP])
	}
	if in.TunnelMaxInflight != nil && *in.TunnelMaxInflight >= 0 {
		a.setSetting("tunnel_max_inflight", strconv.Itoa(*in.TunnelMaxInflight))
		a.tgate.mu.Lock()
		a.tgate.checked = time.Time{}
		a.tgate.mu.Unlock()
	}
	if in.AsyncTimeoutMin != nil && *in.AsyncTimeoutMin > 0 && *in.AsyncTimeoutMin <= 24*60 {
		a.setSetting("async_timeout_min", strconv.Itoa(*in.AsyncTimeoutMin))
	}
	if in.TerminalEnabled != nil {
		a.setSetting("terminal_disabled", map[bool]string{true: "0", false: "1"}[*in.TerminalEnabled])
	}
	if in.CFHeartbeat != nil {
		a.setSetting("cf_heartbeat", map[bool]string{true: "1", false: "0"}[*in.CFHeartbeat])
	}
	a.setSetting("http_proxy", in.HTTPProxy)
	a.setSetting("log_retention_days", strconv.Itoa(in.LogRetentionDays))
	a.setSettingJSON("lan_keyless_cidrs", cidrs)
	a.acl.invalidate()
	a.audit(currentUser(r), panelIP(r), "settings_update", "", in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- tunnel ----------

func (a *App) hTunnelStatus(w http.ResponseWriter, r *http.Request) {
	st := a.tunnel.status(r.Context())
	writeJSON(w, 200, map[string]any{"named": st, "quick": a.quick.status(), "panel_addr": a.cfg.PanelAddr, "panel_local": localPanelAddr(a.cfg.PanelAddr),
		"configured": st.Configured, "config": st.Config, "running": st.Running, "connected": st.Connected, "cf_status": st.CFStatus,
		"logs": st.Logs, "error": st.Error, "cloudflared_installed": st.Cloudflared, "gateway_addr": st.GatewayPort})
}

func (a *App) hQuickTunnel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind    string `json:"kind"`
		Enabled bool   `json:"enabled"`
	}
	if err := readJSON(r, &in); err != nil || (in.Kind != "panel" && in.Kind != "api") {
		writeErr(w, 400, "参数错误")
		return
	}
	if err := a.quick.setEnabled(in.Kind, in.Enabled); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "quick_tunnel", in.Kind, map[string]bool{"enabled": in.Enabled})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTunnelPanelHost(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Subdomain string `json:"subdomain"` // API mode: sub-domain; manual mode: full hostname
		ZoneID    string `json:"zone_id"`   // API mode: another domain of the same account (optional)
		Site      string `json:"site"`      // "user" = customer domain, else the admin panel
		Force     bool   `json:"force"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	role := "admin"
	if in.Site == "user" {
		role = "user"
	}
	c, err := a.tunnel.setHostname(ctx, role, in.Subdomain, in.ZoneID, in.Force, func(host string) error { return a.checkPanelHost(r, host, role) })
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if role == "user" || c.Mode != "api" { // in API mode a replaced admin name is gone for good and may be given to customers
		a.keepCurrentHost(r)
	}
	a.audit(currentUser(r), panelIP(r), "tunnel_panel_host", *c.slot(role).host, map[string]string{"site": role})
	writeJSON(w, 200, map[string]any{"ok": true, "hostname": *c.slot(role).host, "panel_hostname": c.PanelHostname})
}

func (a *App) hTunnelTestPanel(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.tunnel.testPanel(r.Context()))
}

// hTunnelSavedZones lists the domains visible to the saved API-mode token (for the panel hostname).
func (a *App) hTunnelSavedZones(w http.ResponseWriter, r *http.Request) {
	c, ok := a.tunnel.config()
	if !ok || c.Mode != "api" {
		writeJSON(w, 200, map[string]any{"zones": []any{}})
		return
	}
	tok, err := a.decrypt(c.APITokenEnc)
	if err != nil {
		writeErr(w, 500, "读取 Token 失败")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	_, zones, err := cfListZones(ctx, tok)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"zones": zones, "zone_id": c.ZoneID})
}

func (a *App) hTunnelZones(w http.ResponseWriter, r *http.Request) {
	var in struct {
		APIToken string `json:"api_token"`
	}
	readJSON(r, &in)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	acc, zones, err := cfListZones(ctx, strings.TrimSpace(in.APIToken))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if acc == nil {
		acc = []cfAccount{}
	}
	if zones == nil {
		zones = []cfZone{}
	}
	writeJSON(w, 200, map[string]any{"accounts": acc, "zones": zones})
}

func (a *App) hTunnelSetup(w http.ResponseWriter, r *http.Request) {
	var in TunnelSetupInput
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	var steps []string
	c, err := a.tunnel.setupAPI(ctx, in, func(s string) { steps = append(steps, s) }, func(host, role string) error { return a.checkPanelHost(r, host, role) })
	a.keepCurrentHost(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error(), "steps": steps})
		return
	}
	a.audit(currentUser(r), panelIP(r), "tunnel_setup", c.Hostname, map[string]any{"tunnel_id": c.TunnelID})
	writeJSON(w, 200, map[string]any{"ok": true, "hostname": c.Hostname, "steps": steps})
}

func (a *App) hTunnelManual(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Hostname string `json:"hostname"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	c, err := a.tunnel.setupManual(in.Token, in.Hostname)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "tunnel_manual", c.Hostname, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTunnelRestart(w http.ResponseWriter, r *http.Request) {
	c, ok := a.tunnel.config()
	if !ok {
		writeErr(w, 400, "没有配置隧道")
		return
	}
	if err := a.tunnel.start(c); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTunnelTest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.tunnel.test(r.Context()))
}

func (a *App) hTunnelRemove(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	warns := a.tunnel.remove(ctx)
	a.removeAliases()
	a.audit(currentUser(r), panelIP(r), "tunnel_remove", "", warns)
	if warns == nil {
		warns = []string{}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "warnings": warns})
}

var _ = json.Marshal
