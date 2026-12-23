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
	"regexp"
	"strconv"
	"strings"
	"sync"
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
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the request address
		}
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

func (a *App) tgSend(chatID int64, text string) { a.tgSendReply(chatID, 0, text) }

// tgSendReply sends text (split into ≤3900-rune parts), the first part as a reply to replyTo when set.
func (a *App) tgSendReply(chatID, replyTo int64, text string) {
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
		body := map[string]any{"chat_id": chatID, "text": part, "disable_web_page_preview": true}
		if replyTo != 0 {
			body["reply_parameters"] = map[string]any{"message_id": replyTo, "allow_sending_without_reply": true}
			replyTo = 0
		}
		if err := a.tgCall(ctx, token, "sendMessage", body, nil, 30*time.Second); err != nil {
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
	a.tgAdmins("OllamaDeck 预警\n" + text)
}

// tgAdmins sends text to every admin Telegram account with alerts on.
func (a *App) tgAdmins(text string) {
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
		go a.tgSend(id, text)
	}
}

// ---------- bot loop ----------

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		MessageID       int64  `json:"message_id"`
		Text            string `json:"text"`
		MigrateToChatID int64  `json:"migrate_to_chat_id"`
		Chat            struct {
			ID    int64  `json:"id"`
			Type  string `json:"type"` // private | group | supergroup | channel
			Title string `json:"title"`
		} `json:"chat"`
		From           tgUser `json:"from"`
		ReplyToMessage *struct {
			From tgUser `json:"from"`
		} `json:"reply_to_message"`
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
			if u.Message != nil && u.Message.MigrateToChatID != 0 { // group upgraded to supergroup: new chat id
				a.db.Exec(`UPDATE telegram_links SET chat_id=?, chat_type='supergroup' WHERE chat_id=?`, u.Message.MigrateToChatID, u.Message.Chat.ID)
				continue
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
	ChatType string `json:"chat_type"`  // private | group | supergroup
	Reply    string `json:"reply_mode"` // groups: mention (only @bot / replies to the bot) | all
	AllowAll bool   `json:"allow_all"`  // groups: every member may use it (false = only the owner's own Telegram accounts)
}

func (l *tgLink) isGroup() bool { return l.ChatType == "group" || l.ChatType == "supergroup" }

const tgLinkCols = `id,user_id,chat_id,tg_username,tg_name,label,prompt,model,alerts,enabled,created_at,chat_type,reply_mode,allow_all`

func scanTgLink(row interface{ Scan(...any) error }) (*tgLink, error) {
	var l tgLink
	err := row.Scan(&l.ID, &l.UserID, &l.ChatID, &l.Username, &l.Name, &l.Label, &l.Prompt, &l.Model, &l.Alerts, &l.Enabled, &l.Created, &l.ChatType, &l.Reply, &l.AllowAll)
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
直接发文字就是和模型对话。在群里：@机器人 或回复机器人的消息来提问（群设置为“所有消息”时直接发即可）。`

func (a *App) tgHandle(u tgUpdate) {
	m := u.Message
	chat := m.Chat.ID
	isGroup := m.Chat.Type == "group" || m.Chat.Type == "supergroup"
	if m.Chat.Type == "channel" || m.From.IsBot {
		return
	}
	bot := strings.ToLower(a.tgSettings().BotName)
	text := strings.TrimSpace(m.Text)
	cmd, arg, _ := strings.Cut(text, " ")
	cmdTarget := ""
	if strings.HasPrefix(cmd, "/") {
		if i := strings.Index(cmd, "@"); i > 0 {
			cmdTarget = strings.ToLower(cmd[i+1:])
			cmd = cmd[:i]
		}
	} else {
		cmd = ""
	}
	cmd = strings.ToLower(cmd)
	arg = strings.TrimSpace(arg)
	if cmdTarget != "" && bot != "" && cmdTarget != bot {
		return // a command for another bot in the same group
	}
	// in groups: is this message for us?
	mentioned := bot != "" && strings.Contains(strings.ToLower(text), "@"+bot)
	repliedToBot := m.ReplyToMessage != nil && m.ReplyToMessage.From.IsBot && (bot == "" || strings.EqualFold(m.ReplyToMessage.From.Username, bot))
	if mentioned {
		text = strings.TrimSpace(regexp.MustCompile(`(?i)@`+regexp.QuoteMeta(bot)).ReplaceAllString(text, ""))
	}
	reply := func(s string) {
		if isGroup {
			a.tgSendReply(chat, m.MessageID, s)
		} else {
			a.tgSend(chat, s)
		}
	}
	link, err := scanTgLink(a.db.QueryRow(`SELECT `+tgLinkCols+` FROM telegram_links WHERE chat_id=?`, chat))
	if err != nil {
		link = nil
	}
	if cmd == "/start" || cmd == "/bind" {
		if arg == "" {
			if link != nil {
				reply("已绑定。\n" + tgHelp)
			} else if isGroup {
				reply("在 OllamaDeck 面板的「Telegram」页点“绑定”生成绑定码，然后在群里发送 /bind@" + a.tgSettings().BotName + " 绑定码")
			} else {
				reply("请先在 OllamaDeck 面板的「Telegram」页点“绑定新账号”，然后把显示的 /bind 绑定码 发给我。")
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
			reply("绑定码无效或已过期（10 分钟有效），请在面板重新生成。")
			return
		}
		name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
		uname := m.From.Username
		ctype := "private"
		if isGroup {
			name, uname, ctype = m.Chat.Title, "", m.Chat.Type
		}
		if link != nil {
			a.db.Exec(`UPDATE telegram_links SET user_id=?, tg_username=?, tg_name=?, chat_type=? WHERE id=?`, c.user, uname, name, ctype, link.ID)
		} else {
			label := ""
			if isGroup {
				label = m.Chat.Title
			}
			a.db.Insert(`INSERT INTO telegram_links(user_id,chat_id,tg_username,tg_name,label,chat_type,reply_mode,allow_all,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				c.user, chat, uname, name, label, ctype, "mention", 1, time.Now().Unix())
		}
		uu := a.userByID(c.user)
		owner := ""
		if uu != nil {
			owner = uu.Username
		}
		if isGroup {
			reply("✅ 这个群已绑定到 OllamaDeck 用户 " + owner + "，用量计入该用户。群成员 @" + a.tgSettings().BotName + " 或回复我的消息即可提问。\n" + tgHelp)
		} else {
			reply("✅ 已绑定到 OllamaDeck 用户 " + owner + "。\n" + tgHelp)
		}
		return
	}
	if isGroup && cmd == "" && !mentioned && !repliedToBot && (link == nil || link.Reply != "all") {
		return // ordinary group chatter, not for us
	}
	if isGroup && cmd != "" && cmdTarget == "" && link == nil {
		return // bare command in an unbound group: probably for another bot
	}
	if link == nil {
		reply("这个 Telegram 账号还没有绑定。请在 OllamaDeck 面板的「Telegram」页生成绑定码，然后发送 /bind 绑定码。")
		return
	}
	if !link.Enabled {
		if !isGroup || cmd != "" || mentioned {
			reply("这里的对话功能已被停用（可在面板「Telegram」页开启）。")
		}
		return
	}
	user := a.userByID(link.UserID)
	if user == nil || user.Disabled {
		reply("绑定的面板用户不存在或已被禁用。")
		return
	}
	// in groups, settings and admin commands are only for the owner's own Telegram accounts
	isOwner := !isGroup || a.tgIsOwnerAccount(link.UserID, m.From.ID)
	if isGroup && !link.AllowAll && !isOwner {
		reply("这个群只允许绑定者本人使用。")
		return
	}
	if isGroup && !isOwner && (cmd == "/model" || cmd == "/prompt" || cmd == "/status") {
		reply("只有绑定这个群的用户（在面板绑定过的 Telegram 账号）可以修改设置。")
		return
	}
	switch cmd {
	case "/help":
		reply(tgHelp)
		return
	case "/new", "/reset":
		tg.mu.Lock()
		delete(tg.history, chat)
		tg.mu.Unlock()
		reply("🆕 已开始新对话。")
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
		reply(fmt.Sprintf("面板用户：%s\n默认模型：%s\n附加提示词：%s", user.Username, model, p))
		return
	case "/models":
		var b strings.Builder
		for _, e := range a.visibleModels(a.userViewer(user)) {
			if !entryCanChat(e) {
				continue
			}
			fmt.Fprintf(&b, "• %s", e.Name)
			if e.Title != "" {
				b.WriteString("（" + e.Title + "）")
			}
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
		reply(b.String())
		return
	case "/model":
		if arg == "" || strings.EqualFold(arg, "auto") {
			arg = ""
		} else if a.checkModel(a.userViewer(user), arg) != nil {
			reply("你没有使用这个模型的权限。")
			return
		}
		a.db.Exec(`UPDATE telegram_links SET model=? WHERE id=?`, arg, link.ID)
		if arg == "" {
			arg = "auto（自动选择）"
		}
		reply("默认模型已设为 " + arg)
		return
	case "/prompt":
		a.db.Exec(`UPDATE telegram_links SET prompt=? WHERE id=?`, arg, link.ID)
		if arg == "" {
			reply("已清空附加提示词。")
		} else {
			reply("已设置附加提示词。")
		}
		return
	case "/status":
		if user.Role != "admin" {
			reply("只有管理员可以查看。")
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
		reply(b.String())
		return
	}
	if strings.HasPrefix(cmd, "/") {
		reply("未知命令。\n" + tgHelp)
		return
	}
	if text == "" {
		reply("请在 @" + a.tgSettings().BotName + " 后面写上问题。")
		return
	}
	sender := ""
	if isGroup {
		sender = strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
		if sender == "" {
			sender = m.From.Username
		}
	}
	a.tgChat(link, user, text, m.MessageID, sender)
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
func (a *App) tgChat(link *tgLink, user *User, text string, msgID int64, sender string) {
	chat := link.ChatID
	group := link.isGroup()
	send := func(s string) {
		if group {
			a.tgSendReply(chat, msgID, s)
		} else {
			a.tgSend(chat, s)
		}
	}
	if err := a.planAllows(user.ID); err != nil {
		send("⛔ " + err.Error())
		return
	}
	model := link.Model
	key := &APIKey{UserID: user.ID, UserGroupOrder: a.userGroups(user), UserModelOrder: a.userModelOrder(user), UserAllowedModels: user.AllowedModels}
	if model == "" {
		model = a.pickAutoModel(key, true)
	}
	if model == "" {
		send("没有可用的对话模型。")
		return
	}
	tg.mu.Lock()
	hist := append([]map[string]any{}, tg.history[chat]...)
	tg.mu.Unlock()
	if sender != "" {
		text = sender + "：" + text
	}
	hist = append(hist, map[string]any{"role": "user", "content": text})
	msgs := append([]map[string]any{}, hist...)
	if group {
		// never bring the owner's private profile / memories into a group
		msgs = appendSystemPrompt(msgs, "这是一个 Telegram 群聊，每条用户消息前面是发言人的名字。回答要简洁，直接回应提问的人。")
	} else if c := a.userContext(user); c != "" {
		msgs = appendSystemPrompt(msgs, c)
	}
	if strings.TrimSpace(user.SystemPrompt) != "" {
		msgs = appendSystemPrompt(msgs, user.SystemPrompt)
	}
	if strings.TrimSpace(link.Prompt) != "" {
		msgs = appendSystemPrompt(msgs, link.Prompt)
	}
	picks, rt, _ := a.pickModel(a.userViewer(user), model)
	if len(picks) == 0 {
		send("没有在线设备上有模型 " + model)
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
		EvalCount       int64 `json:"eval_count"`
		EvalDuration    int64 `json:"eval_duration"`
		PromptEvalCount int64 `json:"prompt_eval_count"`
	}
	start := time.Now()
	used, lastErr := a.callModel(picks, func(c *OllamaClient, p modelPick) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		return c.doLong(ctx, "POST", "/api/chat", map[string]any{"model": p.model, "messages": msgs, "stream": false, "think": false}, &res)
	})
	upstream := ""
	if rt != nil {
		model = rt.Name
		if used != nil {
			upstream = used.model
		}
	}
	if used == nil {
		if rt != nil && user.Role != "admin" {
			send("❌ 模型 " + model + " 暂时不可用，请稍后重试")
		} else {
			send("❌ 调用失败: " + fmt.Sprint(lastErr))
		}
		a.recordUserUsage(userUsage{user: user, source: "telegram", model: model, route: rt != nil, ip: "telegram", path: "/api/chat", status: 502, start: start, errMsg: fmt.Sprint(lastErr)})
		return
	}
	a.recordUserUsage(userUsage{user: user, source: "telegram", model: model, upstream: upstream, device: used.dev.ID, ip: "telegram", path: "/api/chat", start: start, prompt: res.PromptEvalCount, complete: res.EvalCount})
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
	foot := "\n\n— " + model + " @ " + used.dev.Name
	if res.EvalDuration > 0 {
		foot += fmt.Sprintf(" · %.1f tok/s", float64(res.EvalCount)/(float64(res.EvalDuration)/1e9))
	}
	send(answer + foot)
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
		Label    string `json:"label"`
		Prompt   string `json:"prompt"`
		Model    string `json:"model"`
		Alerts   bool   `json:"alerts"`
		Enabled  bool   `json:"enabled"`
		Reply    string `json:"reply_mode"`
		AllowAll *bool  `json:"allow_all"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	if in.Reply != "all" {
		in.Reply = "mention"
	}
	if in.AllowAll == nil {
		in.AllowAll = &l.AllowAll
	}
	if len(in.Prompt) > 8000 {
		writeErr(w, 400, "提示词太长")
		return
	}
	a.db.Exec(`UPDATE telegram_links SET label=?, prompt=?, model=?, alerts=?, enabled=?, reply_mode=?, allow_all=? WHERE id=?`, strings.TrimSpace(in.Label), in.Prompt, strings.TrimSpace(in.Model), b2i(in.Alerts && currentUser(r).isAdmin()), b2i(in.Enabled), in.Reply, b2i(*in.AllowAll), l.ID)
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

// tgIsOwnerAccount: the Telegram user is one of the panel user's own bound private chats
// (a private chat's id equals the Telegram user id).
func (a *App) tgIsOwnerAccount(userID, tgUserID int64) bool {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM telegram_links WHERE user_id=? AND chat_id=? AND chat_type='private'`, userID, tgUserID).Scan(&n)
	return n > 0
}
