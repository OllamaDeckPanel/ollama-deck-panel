// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Telegram bot: users bind one or more Telegram accounts (each with its own extra prompt
// and default model) and chat with the models from Telegram; admins' accounts can also
// receive guard alerts. The bot uses long polling, so the server needs no public URL.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type TelegramSettings struct {
	TokenEnc string `json:"token_enc,omitempty"`
	HasToken bool   `json:"has_token"`
	Enabled  bool   `json:"enabled"`
	BotName  string `json:"bot_name"`
}

type tgState struct {
	mu      sync.Mutex
	codes   map[string]tgCode          // bind code -> user
	history map[int64][]map[string]any // chat -> messages
	running context.CancelFunc
	lastErr string
	alertAt map[string]time.Time
}

type tgCode struct {
	user int64
	exp  time.Time
}

var tg = &tgState{codes: map[string]tgCode{}, history: map[int64][]map[string]any{}, alertAt: map[string]time.Time{}}

func tgBase() string {
	return strings.TrimRight(env("OLLAMADECK_TELEGRAM_API", "https://api.telegram.org"), "/")
}

func (a *App) tgSettings() TelegramSettings {
	var s TelegramSettings
	a.getSettingJSON("telegram", &s)
	s.HasToken = s.TokenEnc != ""
	return s
}

func (a *App) tgToken() string {
	s := a.tgSettings()
	if s.TokenEnc == "" {
		return ""
	}
	t, _ := a.decrypt(s.TokenEnc)
	return t
}

func (a *App) tgClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if p := a.getSetting("http_proxy"); p != "" {
		if u, err := url.Parse(p); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}

func (a *App) tgCall(ctx context.Context, token, method string, body any, out any, timeout time.Duration) error {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", tgBase()+"/bot"+token+"/"+method, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.tgClient(timeout).Do(req)
	if err != nil {
		return fmt.Errorf("连接 Telegram 失败（服务器能访问 api.telegram.org 吗？可在「设置」里配置代理）: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var r struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	json.Unmarshal(data, &r)
	if !r.OK {
		if r.Description == "" {
			r.Description = resp.Status
		}
		return errors.New("Telegram: " + r.Description)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (a *App) tgSend(chatID int64, text string) {
	token := a.tgToken()
	if token == "" {
		return
	}
	text = strings.ToValidUTF8(text, "�") // Telegram rejects invalid UTF-8
	if strings.TrimSpace(text) == "" {
		text = "（空回复）"
	}
	for len(text) > 0 {
		part := text
		if len([]rune(part)) > 3900 {
			part = string([]rune(part)[:3900])
		}
		text = text[len(part):]
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := a.tgCall(ctx, token, "sendMessage", map[string]any{"chat_id": chatID, "text": part, "disable_web_page_preview": true}, nil, 30*time.Second); err != nil {
			log.Printf("telegram send: %v", err)
		}
		cancel()
	}
}

// alert pushes a message to every admin Telegram account with alerts on (same text at most every 10 min).
func (a *App) alert(text string) {
	tg.mu.Lock()
	if t, ok := tg.alertAt[text]; ok && time.Since(t) < 10*time.Minute {
		tg.mu.Unlock()
		return
	}
	tg.alertAt[text] = time.Now()
	tg.mu.Unlock()
	rows, err := a.db.Query(`SELECT l.chat_id FROM telegram_links l JOIN users u ON u.id=l.user_id WHERE l.alerts=1 AND l.enabled=1 AND u.role='admin' AND u.disabled=0`)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		go a.tgSend(id, "OllamaDeck 预警\n"+text)
	}
}

// ---------- bot loop ----------

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Text string `json:"text"`
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		From struct {
			Username  string `json:"username"`
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
		} `json:"from"`
	} `json:"message"`
}

func (a *App) tgRestart() {
	tg.mu.Lock()
	if tg.running != nil {
		tg.running()
		tg.running = nil
	}
	s := a.tgSettings()
	if !s.Enabled || s.TokenEnc == "" || a.cfg.Edge {
		tg.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	tg.running = cancel
	tg.mu.Unlock()
	go a.tgLoop(ctx)
}

func (a *App) tgLoop(ctx context.Context) {
	token := a.tgToken()
	var offset int64
	backoff := 3 * time.Second
	for ctx.Err() == nil {
		var ups []tgUpdate
		err := a.tgCall(ctx, token, "getUpdates", map[string]any{"offset": offset, "timeout": 50, "allowed_updates": []string{"message"}}, &ups, 70*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			tg.mu.Lock()
			tg.lastErr = err.Error()
			tg.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
			continue
		}
		backoff = 3 * time.Second
		tg.mu.Lock()
		tg.lastErr = ""
		tg.mu.Unlock()
		for _, u := range ups {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if u.Message != nil && u.Message.Text != "" {
				go a.tgHandle(u)
			}
		}
	}
}

type tgLink struct {
	ID       int64  `json:"id"`
	UserID   int64  `json:"user_id"`
	ChatID   int64  `json:"chat_id"`
	Username string `json:"tg_username"`
	Name     string `json:"tg_name"`
	Label    string `json:"label"`
	Prompt   string `json:"prompt"`
	Model    string `json:"model"`
	Alerts   bool   `json:"alerts"`
	Enabled  bool   `json:"enabled"`
	Created  int64  `json:"created_at"`
}

const tgLinkCols = `id,user_id,chat_id,tg_username,tg_name,label,prompt,model,alerts,enabled,created_at`

func scanTgLink(row interface{ Scan(...any) error }) (*tgLink, error) {
	var l tgLink
	err := row.Scan(&l.ID, &l.UserID, &l.ChatID, &l.Username, &l.Name, &l.Label, &l.Prompt, &l.Model, &l.Alerts, &l.Enabled, &l.Created)
	return &l, err
}

func (a *App) userByID(id int64) *User {
	var u User
	var models string
	if err := a.db.QueryRow(`SELECT id,username,role,disabled,created_at,system_prompt,allowed_models FROM users WHERE id=?`, id).Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.Created, &u.SystemPrompt, &models); err != nil {
		return nil
	}
	u.AllowedModels = parseModelList(models)
	return &u
}

const tgHelp = `可用命令：
/new 开始新对话（清空上下文）
/models 查看可用模型和速度
/model 模型名 设置这个账号的默认模型（/model auto 自动选择）
/prompt 文字 设置这个账号的附加提示词（/prompt 清空）
/whoami 查看绑定信息
/status 设备状态（管理员）
直接发文字就是和模型对话。`

func (a *App) tgHandle(u tgUpdate) {
	m := u.Message
	chat := m.Chat.ID
	text := strings.TrimSpace(m.Text)
	cmd, arg, _ := strings.Cut(text, " ")
	cmd = strings.ToLower(strings.Split(cmd, "@")[0])
	arg = strings.TrimSpace(arg)
	link, err := scanTgLink(a.db.QueryRow(`SELECT `+tgLinkCols+` FROM telegram_links WHERE chat_id=?`, chat))
	if err != nil {
		link = nil
	}
	if cmd == "/start" || cmd == "/bind" {
		if arg == "" {
			if link != nil {
				a.tgSend(chat, "已绑定。\n"+tgHelp)
			} else {
				a.tgSend(chat, "请先在 OllamaDeck 面板的「Telegram」页点“绑定新账号”，然后把显示的 /bind 绑定码 发给我。")
			}
			return
		}
		tg.mu.Lock()
		c, ok := tg.codes[strings.ToUpper(arg)]
		if ok {
			delete(tg.codes, strings.ToUpper(arg))
		}
		tg.mu.Unlock()
		if !ok || time.Now().After(c.exp) {
			a.tgSend(chat, "绑定码无效或已过期（10 分钟有效），请在面板重新生成。")
			return
		}
		name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
		if link != nil {
			a.db.Exec(`UPDATE telegram_links SET user_id=?, tg_username=?, tg_name=? WHERE id=?`, c.user, m.From.Username, name, link.ID)
		} else {
			a.db.Insert(`INSERT INTO telegram_links(user_id,chat_id,tg_username,tg_name,created_at) VALUES(?,?,?,?,?)`, c.user, chat, m.From.Username, name, time.Now().Unix())
		}
		uu := a.userByID(c.user)
		uname := ""
		if uu != nil {
			uname = uu.Username
		}
		a.tgSend(chat, "✅ 已绑定到 OllamaDeck 用户 "+uname+"。\n"+tgHelp)
		return
	}
	if link == nil {
		a.tgSend(chat, "这个 Telegram 账号还没有绑定。请在 OllamaDeck 面板的「Telegram」页生成绑定码，然后发送 /bind 绑定码。")
		return
	}
	if !link.Enabled {
		a.tgSend(chat, "这个账号的对话功能已被停用（可在面板「Telegram」页开启）。")
		return
	}
	user := a.userByID(link.UserID)
	if user == nil || user.Disabled {
		a.tgSend(chat, "绑定的面板用户不存在或已被禁用。")
		return
	}
	switch cmd {
	case "/help":
		a.tgSend(chat, tgHelp)
		return
	case "/new", "/reset":
		tg.mu.Lock()
		delete(tg.history, chat)
		tg.mu.Unlock()
		a.tgSend(chat, "🆕 已开始新对话。")
		return
	case "/whoami":
		model := link.Model
		if model == "" {
			model = "auto（自动）"
		}
		p := link.Prompt
		if p == "" {
			p = "（无）"
		}
		a.tgSend(chat, fmt.Sprintf("面板用户：%s\n默认模型：%s\n附加提示词：%s", user.Username, model, p))
		return
	case "/models":
		var b strings.Builder
		for _, e := range a.allModels(a.userGroups(user)) {
			if !modelAllowed(user.AllowedModels, e.Name) || !entryCanChat(e) {
				continue
			}
			fmt.Fprintf(&b, "• %s", e.Name)
			if e.TPS > 0 {
				fmt.Fprintf(&b, " · %.1f tok/s", e.TPS)
			}
			if e.Strengths != "" {
				b.WriteString(" · " + e.Strengths)
			}
			b.WriteString("\n")
		}
		if b.Len() == 0 {
			b.WriteString("没有可用的对话模型")
		}
		a.tgSend(chat, b.String())
		return
	case "/model":
		if arg == "" || strings.EqualFold(arg, "auto") {
			arg = ""
		} else if !modelAllowed(user.AllowedModels, arg) {
			a.tgSend(chat, "你没有使用这个模型的权限。")
			return
		}
		a.db.Exec(`UPDATE telegram_links SET model=? WHERE id=?`, arg, link.ID)
		if arg == "" {
			arg = "auto（自动选择）"
		}
		a.tgSend(chat, "默认模型已设为 "+arg)
		return
	case "/prompt":
		a.db.Exec(`UPDATE telegram_links SET prompt=? WHERE id=?`, arg, link.ID)
		if arg == "" {
			a.tgSend(chat, "已清空附加提示词。")
		} else {
			a.tgSend(chat, "已设置附加提示词。")
		}
		return
	case "/status":
		if user.Role != "admin" {
			a.tgSend(chat, "只有管理员可以查看。")
			return
		}
		devs, _ := a.devices.list()
		var b strings.Builder
		for _, d := range devs {
			st := a.devices.getStatus(d.ID)
			state := "离线"
			if !d.Enabled {
				state = "停用"
			} else if st != nil && st.Online {
				state = fmt.Sprintf("在线 · %d 个模型 · 处理中 %d", len(st.Models), st.Inflight)
				if i := st.Info; i != nil && i.MemTotal > 0 {
					state += fmt.Sprintf(" · CPU %.0f%% · 内存 %.0f%%", i.CPU, i.MemUsed/i.MemTotal*100)
				}
			}
			fmt.Fprintf(&b, "• %s：%s\n", d.Name, state)
		}
		var open int
		a.db.QueryRow(`SELECT COUNT(*) FROM security_events WHERE acked=0`).Scan(&open)
		fmt.Fprintf(&b, "未处理的安全事件：%d", open)
		a.tgSend(chat, b.String())
		return
	}
	if strings.HasPrefix(cmd, "/") {
		a.tgSend(chat, "未知命令。\n"+tgHelp)
		return
	}
	a.tgChat(link, user, text)
}

func entryCanChat(e *ModelEntry) bool {
	if len(e.Capabilities) == 0 {
		return !strings.Contains(strings.ToLower(e.Name), "embed")
	}
	for _, c := range e.Capabilities {
		if c == "completion" {
			return true
		}
	}
	return false
}

// tgChat answers one message with the user's chosen model, keeping a short per-chat history.
func (a *App) tgChat(link *tgLink, user *User, text string) {
	chat := link.ChatID
	model := link.Model
	key := &APIKey{UserGroupOrder: a.userGroups(user), UserModelOrder: a.userModelOrder(user), UserAllowedModels: user.AllowedModels}
	if model == "" {
		model = a.pickAutoModel(key, true)
	}
	if model == "" {
		a.tgSend(chat, "没有可用的对话模型。")
		return
	}
	tg.mu.Lock()
	hist := append([]map[string]any{}, tg.history[chat]...)
	tg.mu.Unlock()
	hist = append(hist, map[string]any{"role": "user", "content": text})
	msgs := append([]map[string]any{}, hist...)
	if c := a.userContext(user); c != "" {
		msgs = appendSystemPrompt(msgs, c)
	}
	if strings.TrimSpace(user.SystemPrompt) != "" {
		msgs = appendSystemPrompt(msgs, user.SystemPrompt)
	}
	if strings.TrimSpace(link.Prompt) != "" {
		msgs = appendSystemPrompt(msgs, link.Prompt)
	}
	devs, _ := a.route(model, key.UserGroupOrder)
	if len(devs) == 0 {
		a.tgSend(chat, "没有在线设备上有模型 "+model)
		return
	}
	// "typing…" until the answer arrives
	stop := make(chan struct{})
	go func() {
		token := a.tgToken()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			a.tgCall(ctx, token, "sendChatAction", map[string]any{"chat_id": chat, "action": "typing"}, nil, 10*time.Second)
			cancel()
			select {
			case <-stop:
				return
			case <-time.After(4500 * time.Millisecond):
			}
		}
	}()
	defer close(stop)
	var res struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		EvalCount    int64 `json:"eval_count"`
		EvalDuration int64 `json:"eval_duration"`
	}
	var lastErr error
	var used *Device
	for _, d := range devs {
		c, err := a.devices.client(d.ID)
		if err != nil {
			lastErr = err
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		inf := a.devices.inflightPtr(d.ID)
		atomic.AddInt64(inf, 1)
		lastErr = c.doLong(ctx, "POST", "/api/chat", map[string]any{"model": model, "messages": msgs, "stream": false, "think": false}, &res)
		atomic.AddInt64(inf, -1)
		cancel()
		if lastErr == nil {
			used = d
			break
		}
	}
	if used == nil {
		a.tgSend(chat, "❌ 调用失败: "+fmt.Sprint(lastErr))
		return
	}
	answer := strings.TrimSpace(res.Message.Content)
	if answer == "" {
		answer = "（模型没有返回内容）"
	}
	hist = append(hist, map[string]any{"role": "assistant", "content": answer})
	if len(hist) > 30 {
		hist = hist[len(hist)-30:]
	}
	tg.mu.Lock()
	tg.history[chat] = hist
	tg.mu.Unlock()
	foot := "\n\n— " + model + " @ " + used.Name
	if res.EvalDuration > 0 {
		foot += fmt.Sprintf(" · %.1f tok/s", float64(res.EvalCount)/(float64(res.EvalDuration)/1e9))
	}
	a.tgSend(chat, answer+foot)
	a.db.Exec(`INSERT INTO request_logs(ts,key_name,client_ip,entry,method,path,model,status,latency_ms,prompt_tokens,completion_tokens,error,device_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		time.Now().Unix(), "telegram:"+user.Username, "telegram", "telegram", "POST", "/api/chat", model, 200, 0, 0, res.EvalCount, "", used.ID)
}

// ---------- HTTP ----------

func (a *App) hTgSettings(w http.ResponseWriter, r *http.Request) {
	s := a.tgSettings()
	s.TokenEnc = ""
	tg.mu.Lock()
	running, lastErr := tg.running != nil, tg.lastErr
	tg.mu.Unlock()
	writeJSON(w, 200, map[string]any{"settings": s, "running": running, "error": lastErr})
}

func (a *App) hTgSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token   *string `json:"token"`
		Enabled bool    `json:"enabled"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	s := a.tgSettings()
	s.Enabled = in.Enabled
	if in.Token != nil {
		t := strings.TrimSpace(*in.Token)
		if t == "" {
			s.TokenEnc, s.BotName = "", ""
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			var me struct {
				Username string `json:"username"`
			}
			err := a.tgCall(ctx, t, "getMe", map[string]any{}, &me, 20*time.Second)
			cancel()
			if err != nil {
				writeErr(w, 400, "Bot Token 验证失败: "+err.Error())
				return
			}
			s.TokenEnc, _ = a.encrypt(t)
			s.BotName = me.Username
		}
	}
	s.HasToken = false
	a.setSettingJSON("telegram", s)
	a.audit(currentUser(r), panelIP(r), "telegram_settings", "", map[string]any{"enabled": s.Enabled})
	a.tgRestart()
	writeJSON(w, 200, map[string]any{"ok": true, "bot_name": s.BotName})
}

func (a *App) hTgLinks(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	q := `SELECT ` + tgLinkCols + ` FROM telegram_links WHERE user_id=? ORDER BY id`
	args := []any{u.ID}
	if r.URL.Query().Get("all") == "1" && u.isAdmin() {
		q, args = `SELECT `+tgLinkCols+` FROM telegram_links ORDER BY user_id,id`, nil
	}
	rows, err := a.db.Query(q, args...)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []*tgLink{}
	for rows.Next() {
		if l, err := scanTgLink(rows); err == nil {
			out = append(out, l)
		}
	}
	s := a.tgSettings()
	writeJSON(w, 200, map[string]any{"links": out, "bot_name": s.BotName, "bot_ready": s.Enabled && s.TokenEnc != ""})
}

func (a *App) hTgBindCode(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	n, _ := rand.Int(rand.Reader, big.NewInt(1<<40))
	code := strings.ToUpper(strconv.FormatInt(n.Int64(), 36))
	tg.mu.Lock()
	for k, c := range tg.codes {
		if time.Now().After(c.exp) {
			delete(tg.codes, k)
		}
	}
	tg.codes[code] = tgCode{user: u.ID, exp: time.Now().Add(10 * time.Minute)}
	tg.mu.Unlock()
	s := a.tgSettings()
	link := ""
	if s.BotName != "" {
		link = "https://t.me/" + s.BotName + "?start=" + code
	}
	writeJSON(w, 200, map[string]any{"code": code, "link": link, "bot_name": s.BotName, "expires_in": 600})
}

func (a *App) tgOwnLink(r *http.Request) (*tgLink, bool) {
	u := currentUser(r)
	l, err := scanTgLink(a.db.QueryRow(`SELECT `+tgLinkCols+` FROM telegram_links WHERE id=?`, pathID(r)))
	if err != nil || (l.UserID != u.ID && !u.isAdmin()) {
		return nil, false
	}
	return l, true
}

func (a *App) hTgUpdateLink(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok {
		writeErr(w, 404, "不存在")
		return
	}
	var in struct {
		Label   string `json:"label"`
		Prompt  string `json:"prompt"`
		Model   string `json:"model"`
		Alerts  bool   `json:"alerts"`
		Enabled bool   `json:"enabled"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	if len(in.Prompt) > 8000 {
		writeErr(w, 400, "提示词太长")
		return
	}
	a.db.Exec(`UPDATE telegram_links SET label=?, prompt=?, model=?, alerts=?, enabled=? WHERE id=?`, strings.TrimSpace(in.Label), in.Prompt, strings.TrimSpace(in.Model), b2i(in.Alerts), b2i(in.Enabled), l.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTgDeleteLink(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok {
		writeErr(w, 404, "不存在")
		return
	}
	a.db.Exec(`DELETE FROM telegram_links WHERE id=?`, l.ID)
	tg.mu.Lock()
	delete(tg.history, l.ChatID)
	tg.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTgTest(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok {
		writeErr(w, 404, "不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.tgCall(ctx, a.tgToken(), "sendMessage", map[string]any{"chat_id": l.ChatID, "text": "✅ OllamaDeck 测试消息：这个账号可以正常收到通知。"}, nil, 20*time.Second); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) tgRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/telegram/settings", "admin", a.hTgSettings)
	api("PUT /panel/api/telegram/settings", "admin", a.hTgSave)
	api("GET /panel/api/telegram/links", "user", a.hTgLinks)
	api("POST /panel/api/telegram/bind-code", "user", a.hTgBindCode)
	api("PUT /panel/api/telegram/links/{id}", "user", a.hTgUpdateLink)
	api("DELETE /panel/api/telegram/links/{id}", "user", a.hTgDeleteLink)
	api("POST /panel/api/telegram/links/{id}/test", "user", a.hTgTest)
	api("GET /panel/api/guard", "admin", a.hGuardGet)
	api("PUT /panel/api/guard", "admin", a.hGuardSave)
}
