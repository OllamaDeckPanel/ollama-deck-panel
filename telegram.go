// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Telegram bot: users bind one or more Telegram accounts (each with its own extra prompt
// and default model) and chat with the models from Telegram; admins' accounts can also
// receive guard alerts. The bot uses long polling, so the server needs no public URL.
//
// There is one shared bot, set up by the admin, and users can add bots of their own
// (telegram_bots.go). What a bot answers in a group is decided by the group's rules (telegram_rules.go).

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
	"slices"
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
	NoOwn    bool   `json:"no_own_bots"`   // users may not add bots of their own
	NoShared bool   `json:"no_shared_bot"` // the shared bot is for admins only
}

type tgState struct {
	mu      sync.Mutex
	codes   map[string]tgCode           // bind code -> user
	history map[tgKey][]map[string]any  // questions and answers of a chat
	recent  map[tgKey][]string          // group messages not answered, kept as background for the next question
	busy    map[tgKey]int               // questions being answered
	runs    map[int64]*tgRun            // polling loops by bot (0 = the shared bot)
	errs    map[int64]error             // last polling error by bot
	members map[string]tgMemberCacheEnt // group admins, see tgGroupAdmin
	alertAt map[string]time.Time
	syncMu  sync.Mutex
}

type tgCode struct {
	user int64
	bot  int64 // the code only works with this bot
	exp  time.Time
}

func newTgState() *tgState {
	return &tgState{codes: map[string]tgCode{}, history: map[tgKey][]map[string]any{}, recent: map[tgKey][]string{}, busy: map[tgKey]int{},
		runs: map[int64]*tgRun{}, errs: map[int64]error{}, members: map[string]tgMemberCacheEnt{}, alertAt: map[string]time.Time{}}
}

var tg = newTgState()

func tgBase() string {
	return strings.TrimRight(env("OLLAMADECK_TELEGRAM_API", "https://api.telegram.org"), "/")
}

func (a *App) tgSettings() TelegramSettings {
	var s TelegramSettings
	a.getSettingJSON("telegram", &s)
	s.HasToken = s.TokenEnc != ""
	return s
}

// tgSharedOff: the admin keeps the shared bot from this user. Bound chats stay, but get no answers.
func (a *App) tgSharedOff(u *User) bool { return !u.isAdmin() && a.tgSettings().NoShared }

func (a *App) tgToken() string {
	s := a.tgSettings()
	if s.TokenEnc == "" {
		return ""
	}
	t, _ := a.decrypt(s.TokenEnc)
	return t
}

var tgTransports sync.Map // proxy address -> *http.Transport, so that connections are reused

func (a *App) tgClient(timeout time.Duration) *http.Client {
	p := a.getSetting("http_proxy")
	v, ok := tgTransports.Load(p)
	if !ok {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if p != "" {
			if u, err := url.Parse(p); err == nil {
				tr.Proxy = http.ProxyURL(u)
			}
		}
		v, _ = tgTransports.LoadOrStore(p, tr)
	}
	return &http.Client{Timeout: timeout, Transport: v.(*http.Transport)}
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

func (a *App) tgSend(bot tgConn, chatID int64, text string) { a.tgSendReply(bot, chatID, 0, 0, text) }

// tgSendReply sends text (split into ≤3900-rune parts), the first part as a reply to replyTo when set.
// thread is the topic of a group with topics, 0 = none.
func (a *App) tgSendReply(bot tgConn, chatID, thread, replyTo int64, text string) {
	if bot.token == "" {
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
		if thread != 0 {
			body["message_thread_id"] = thread
		}
		if replyTo != 0 {
			body["reply_parameters"] = map[string]any{"message_id": replyTo, "allow_sending_without_reply": true}
			replyTo = 0
		}
		if err := a.tgCall(ctx, bot.token, "sendMessage", body, nil, 30*time.Second); err != nil {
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
	rows, err := a.db.Query(`SELECT l.bot_id,l.chat_id FROM (SELECT 0 AS bot_id,user_id,chat_id,alerts,enabled FROM telegram_links UNION ALL SELECT bot_id,user_id,chat_id,alerts,enabled FROM telegram_bot_links) l
		JOIN users u ON u.id=l.user_id WHERE l.alerts=1 AND l.enabled=1 AND u.role='admin' AND u.disabled=0`)
	if err != nil {
		return
	}
	type dest struct{ bot, chat int64 }
	var to []dest
	for rows.Next() {
		var d dest
		rows.Scan(&d.bot, &d.chat)
		to = append(to, d)
	}
	rows.Close()
	for _, d := range to {
		go func() { a.tgSend(a.tgConnOf(d.bot), d.chat, text) }()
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
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgMessage struct {
	MessageID       int64  `json:"message_id"`
	ThreadID        int64  `json:"message_thread_id"`
	IsTopic         bool   `json:"is_topic_message"`
	Text            string `json:"text"`
	Caption         string `json:"caption"`
	MigrateToChatID int64  `json:"migrate_to_chat_id"`
	Chat            struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"` // private | group | supergroup | channel
		Title string `json:"title"`
	} `json:"chat"`
	From       tgUser `json:"from"`
	SenderChat *struct {
		ID int64 `json:"id"`
	} `json:"sender_chat"`
	ForwardOrigin  json.RawMessage `json:"forward_origin"`
	AutoForward    bool            `json:"is_automatic_forward"`
	ReplyToMessage *struct {
		MessageID int64  `json:"message_id"`
		From      tgUser `json:"from"`
	} `json:"reply_to_message"`
	Photo     json.RawMessage `json:"photo"`
	Video     json.RawMessage `json:"video"`
	Voice     json.RawMessage `json:"voice"`
	Audio     json.RawMessage `json:"audio"`
	Document  json.RawMessage `json:"document"`
	Sticker   json.RawMessage `json:"sticker"`
	Animation json.RawMessage `json:"animation"`
	VideoNote json.RawMessage `json:"video_note"`
}

func (m *tgMessage) isGroup() bool { return m.Chat.Type == "group" || m.Chat.Type == "supergroup" }

func (m *tgMessage) hasMedia() bool {
	for _, x := range []json.RawMessage{m.Photo, m.Video, m.Voice, m.Audio, m.Document, m.Sticker, m.Animation, m.VideoNote} {
		if len(x) > 0 {
			return true
		}
	}
	return false
}

// topic is the thread to answer in. Ordinary replies also carry a thread id, which is not a topic.
func (m *tgMessage) topic() int64 {
	if m.IsTopic {
		return m.ThreadID
	}
	return 0
}

func (a *App) tgLoop(ctx context.Context, bot tgConn) {
	if bot.id != 0 {
		a.tgRefreshBot(ctx, &bot) // the name decides what counts as a mention
	}
	var offset int64
	backoff := 3 * time.Second
	for ctx.Err() == nil {
		var ups []tgUpdate
		err := a.tgCall(ctx, bot.token, "getUpdates", map[string]any{"offset": offset, "timeout": 50, "allowed_updates": []string{"message"}}, &ups, 70*time.Second)
		if ctx.Err() != nil {
			return
		}
		tg.mu.Lock()
		if err != nil {
			tg.errs[bot.id] = err
		} else {
			delete(tg.errs, bot.id)
		}
		tg.mu.Unlock()
		if err != nil {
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
		for _, u := range ups {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			m := u.Message
			if m == nil {
				continue
			}
			if m.MigrateToChatID != 0 { // group upgraded to supergroup: new chat id
				if bot.id == 0 {
					a.db.Exec(`UPDATE telegram_links SET chat_id=?, chat_type='supergroup' WHERE chat_id=?`, m.MigrateToChatID, m.Chat.ID)
				} else {
					a.db.Exec(`UPDATE telegram_bot_links SET chat_id=?, chat_type='supergroup' WHERE bot_id=? AND chat_id=?`, m.MigrateToChatID, bot.id, m.Chat.ID)
				}
				continue
			}
			if m.Text != "" || m.isGroup() && m.hasMedia() {
				go a.tgHandle(bot, m)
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
	BoundBy  int64  `json:"-"`          // Telegram user who sent the bind code
	RulesRaw string `json:"-"`
	BotID    int64  `json:"bot_id"` // 0 = the shared bot

	Rules *tgRules `json:"rules,omitempty"` // groups: the rules in force; reply_mode and allow_all only matter without saved rules
}

// tgKey names a link in memory: ids of the two link tables overlap.
type tgKey struct {
	own bool
	id  int64
}

func (l *tgLink) key() tgKey { return tgKey{l.BotID != 0, l.ID} }

func (l *tgLink) table() string { return tgTable(l.BotID != 0) }

// tgTable: chats of the shared bot and of users' own bots are kept apart, because the first table
// allows every chat only once and older versions, which the updater may go back to, read it.
func tgTable(own bool) string {
	if own {
		return "telegram_bot_links"
	}
	return "telegram_links"
}

func tgForget(k tgKey) {
	tg.mu.Lock()
	delete(tg.history, k)
	delete(tg.recent, k)
	tg.mu.Unlock()
}

func (l *tgLink) isGroup() bool { return l.ChatType == "group" || l.ChatType == "supergroup" }

const tgLinkCols = `id,user_id,chat_id,tg_username,tg_name,label,prompt,model,alerts,enabled,created_at,chat_type,reply_mode,allow_all,rules,bound_by`

func tgSelect(own bool) string {
	if own {
		return `SELECT ` + tgLinkCols + `,bot_id FROM telegram_bot_links`
	}
	return `SELECT ` + tgLinkCols + `,0 FROM telegram_links`
}

func scanTgLink(row interface{ Scan(...any) error }) (*tgLink, error) {
	var l tgLink
	err := row.Scan(&l.ID, &l.UserID, &l.ChatID, &l.Username, &l.Name, &l.Label, &l.Prompt, &l.Model, &l.Alerts, &l.Enabled, &l.Created, &l.ChatType, &l.Reply, &l.AllowAll, &l.RulesRaw, &l.BoundBy, &l.BotID)
	if err == nil && l.isGroup() {
		l.Rules = l.rules()
	}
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
直接发文字就是和模型对话。在群里：@机器人 或回复机器人的消息来提问，其他消息按面板里这个群的规则处理。`

const tgSharedOffText = "管理员没有开放公用机器人，请在面板的「Telegram」页绑定自己的机器人。"

// tgAnonAdmin is the sender of messages that group admins send anonymously.
const tgAnonAdmin = 1087968824

func (a *App) tgHandle(conn tgConn, m *tgMessage) {
	chat := m.Chat.ID
	isGroup := m.isGroup()
	bot := strings.ToLower(conn.name)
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
	bind := (cmd == "/start" || cmd == "/bind") && arg != ""
	anon := m.From.ID == tgAnonAdmin && isGroup
	if m.Chat.Type == "channel" || m.From.IsBot && !(anon && bind) {
		return
	}
	if cmdTarget != "" && bot != "" && cmdTarget != bot {
		return // a command for another bot in the same group
	}
	// in groups: is this message for us?
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	mentioned, plain := cutMention(text, bot)
	repliedToBot := m.ReplyToMessage != nil && m.ReplyToMessage.From.IsBot && (bot == "" || strings.EqualFold(m.ReplyToMessage.From.Username, bot))
	if mentioned {
		text = plain
	}
	link, err := scanTgLink(a.db.QueryRow(tgSelect(conn.id != 0)+` WHERE chat_id=? AND `+tgBotCond(conn.id != 0), chat, conn.id))
	if err != nil {
		link = nil
	}
	quote := m.MessageID
	if link != nil && link.Rules != nil && !link.Rules.Quote {
		quote = 0
	}
	reply := func(s string) {
		if isGroup {
			a.tgSendReply(conn, chat, m.topic(), quote, s)
		} else {
			a.tgSend(conn, chat, s)
		}
	}
	if isGroup && link != nil && !bind && (cmd == "/start" || cmd == "/bind") {
		cmd = "/help"
	}
	if cmd == "/start" || cmd == "/bind" {
		if arg == "" {
			if link != nil {
				reply("已绑定。\n" + tgHelp)
			} else if isGroup {
				reply("在 OllamaDeck 面板的「Telegram」页点“绑定”生成绑定码，然后在群里发送 /bind@" + conn.name + " 绑定码")
			} else {
				reply("请先在 OllamaDeck 面板的「Telegram」页点“绑定新账号”，然后把显示的 /bind 绑定码 发给我。")
			}
			return
		}
		tg.mu.Lock()
		c, ok := tg.codes[strings.ToUpper(arg)]
		ok = ok && c.bot == conn.id
		if ok {
			delete(tg.codes, strings.ToUpper(arg))
		}
		tg.mu.Unlock()
		if !ok || time.Now().After(c.exp) {
			reply("绑定码无效或已过期（10 分钟有效），请在面板重新生成。")
			return
		}
		if u := a.userByID(c.user); conn.id == 0 && (u == nil || a.tgSharedOff(u)) { // switched off after the code was made
			reply(tgSharedOffText)
			return
		}
		name := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
		uname := m.From.Username
		ctype := "private"
		if isGroup {
			name, uname, ctype = m.Chat.Title, "", m.Chat.Type
		}
		binder := m.From.ID
		if anon {
			binder = 0
		}
		if link != nil && link.UserID != c.user { // another user takes the chat over: nothing of the first one's settings stays
			a.db.Exec(`DELETE FROM `+link.table()+` WHERE id=?`, link.ID)
			tgForget(link.key())
			link = nil
		}
		var err error
		if link != nil {
			_, err = a.db.Exec(`UPDATE `+link.table()+` SET tg_username=?, tg_name=?, chat_type=?, bound_by=? WHERE id=?`, uname, name, ctype, binder, link.ID)
		} else {
			label, rules := "", ""
			if isGroup {
				label = m.Chat.Title
				rules = newTgRules().json()
			}
			cols, ph := `user_id,chat_id,tg_username,tg_name,label,chat_type,reply_mode,allow_all,rules,bound_by,created_at`, `?,?,?,?,?,?,?,?,?,?,?`
			args := []any{c.user, chat, uname, name, label, ctype, "mention", 1, rules, binder, time.Now().Unix()}
			if conn.id != 0 {
				cols, ph, args = cols+`,bot_id`, ph+`,?`, append(args, conn.id)
			}
			_, err = a.db.Insert(`INSERT INTO `+tgTable(conn.id != 0)+`(`+cols+`) VALUES(`+ph+`)`, args...)
		}
		if err != nil {
			log.Printf("telegram bind: %v", err)
			reply("绑定失败，请稍后重试。")
			return
		}
		uu := a.userByID(c.user)
		owner := ""
		if uu != nil {
			owner = uu.Username
		}
		if isGroup {
			reply("✅ 这个群已绑定到 OllamaDeck 用户 " + owner + "，用量计入该用户。群成员 @" + conn.name + " 或回复我的消息即可提问。在面板「Telegram」页可以设置这个群的规则。\n" + tgHelp)
		} else {
			reply("✅ 已绑定到 OllamaDeck 用户 " + owner + "。\n" + tgHelp)
		}
		return
	}
	if link == nil && isGroup && (cmd != "" && cmdTarget == "" || cmd == "" && !mentioned && !repliedToBot) {
		return // ordinary group chatter, or a command that is probably for another bot
	}
	if link == nil {
		reply("这个 Telegram 账号还没有绑定。请在 OllamaDeck 面板的「Telegram」页生成绑定码，然后发送 /bind 绑定码。")
		return
	}
	toUs := !isGroup || mentioned || cmdTarget != "" // the notices below must not follow every message in a group
	if !link.Enabled {
		if toUs {
			reply("这里的对话功能已被停用（可在面板「Telegram」页开启）。")
		}
		return
	}
	user := a.userByID(link.UserID)
	if user == nil || user.Disabled {
		if toUs {
			reply("绑定的面板用户不存在或已被禁用。")
		}
		return
	}
	if conn.id == 0 && a.tgSharedOff(user) {
		if toUs {
			reply(tgSharedOffText)
		}
		return
	}
	// in groups, settings and admin commands are only for the owner's own Telegram accounts
	isOwner := !isGroup || link.BoundBy != 0 && m.From.ID == link.BoundBy || a.tgIsOwnerAccount(link.UserID, m.From.ID)
	if isGroup {
		rules := link.Rules
		mayUse := func() bool {
			return isOwner || rules.Who == "all" || rules.Who == "admins" && a.tgGroupAdmin(conn, chat, m.From.ID)
		}
		if cmd != "" {
			if !tgCommands[cmd] && cmdTarget == "" {
				return // probably for another bot
			}
			if !isOwner && (rules.blocksUser(m.From) || rules.Commands != "all" || !mayUse()) {
				return
			}
		} else {
			in := tgIncoming{Text: text, Mention: mentioned, Reply: repliedToBot, Media: m.hasMedia(), From: m.From,
				Forwarded: len(m.ForwardOrigin) > 0 || m.AutoForward,
				ToSomeone: m.ReplyToMessage != nil && !repliedToBot && !(m.IsTopic && m.ReplyToMessage.MessageID == m.ThreadID)}
			d := rules.decide(in)
			switch d.Action {
			case "ignore":
				return
			case "context":
				tgRemember(link.key(), m.From.name(), text)
				return
			}
			if !mayUse() {
				return
			}
			if d.Action == "text" {
				if rateOK(fmt.Sprintf("tgnotice:%v", link.key()), 10, time.Minute) {
					reply(d.Reply)
				}
				return
			}
			release, ok := a.tgTake(link, m.From.ID, isOwner)
			if !ok {
				if rules.LimitReply != "" && rateOK(fmt.Sprintf("tglimit:%v:%d", link.key(), m.From.ID), 1, 10*time.Minute) {
					reply(rules.LimitReply)
				}
				return
			}
			defer release()
		}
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
		tgForget(link.key())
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
		a.db.Exec(`UPDATE `+link.table()+` SET model=? WHERE id=?`, arg, link.ID)
		if arg == "" {
			arg = "auto（自动选择）"
		}
		reply("默认模型已设为 " + arg)
		return
	case "/prompt":
		a.db.Exec(`UPDATE `+link.table()+` SET prompt=? WHERE id=?`, arg, link.ID)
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
		reply("请在 @" + conn.name + " 后面写上问题。")
		return
	}
	sender := ""
	if isGroup {
		sender = m.From.name()
	}
	a.tgChat(conn, link, user, text, reply, m.topic(), sender)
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
func (a *App) tgChat(conn tgConn, link *tgLink, user *User, text string, send func(string), topic int64, sender string) {
	chat := link.ChatID
	group := link.isGroup()
	key := link.key()
	if err := a.planAllows(user.ID); err != nil {
		if group && !rateOK(fmt.Sprintf("tgplan:%v", key), 1, 10*time.Minute) {
			return
		}
		send("⛔ " + err.Error())
		return
	}
	model := link.Model
	ak := &APIKey{UserID: user.ID, UserGroupOrder: a.userGroups(user), UserModelOrder: a.userModelOrder(user), UserAllowedModels: user.AllowedModels}
	if model == "" {
		model = a.pickAutoModel(ak, true)
	}
	if model == "" {
		send("没有可用的对话模型。")
		return
	}
	tg.mu.Lock()
	msgs := append([]map[string]any{}, tg.history[key]...)
	seen := append([]string{}, tg.recent[key]...)
	tg.mu.Unlock()
	if sender != "" {
		text = sender + "：" + text
	}
	if len(seen) > 0 {
		text = "（这之前群里的聊天，只作背景参考：\n" + strings.Join(seen, "\n") + "\n）\n\n" + text
	}
	question := map[string]any{"role": "user", "content": text}
	msgs = append(msgs, question)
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
		action := map[string]any{"chat_id": chat, "action": "typing"}
		if topic != 0 {
			action["message_thread_id"] = topic
		}
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			a.tgCall(ctx, conn.token, "sendChatAction", action, nil, 10*time.Second)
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
	tg.mu.Lock()
	hist := append(append([]map[string]any{}, tg.history[key]...), question, map[string]any{"role": "assistant", "content": answer})
	if len(hist) > 30 {
		hist = hist[len(hist)-30:]
	}
	tg.history[key] = hist
	if r := tg.recent[key]; len(seen) > 0 && len(r) > 0 { // now part of the history; messages that came in meanwhile stay
		i := slices.Index(r, seen[len(seen)-1])
		tg.recent[key] = slices.Clone(r[i+1:])
	}
	tg.mu.Unlock()
	if group && !link.Rules.Footer {
		send(answer)
		return
	}
	foot := "\n\n— " + model + " @ " + used.dev.Name
	if conn.id != 0 && user.Role != "admin" { // a customer's own group need not see our device names
		foot = "\n\n— " + model
	}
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
	running, lastErr := tg.runs[0] != nil, ""
	if err := tg.errs[0]; err != nil {
		lastErr = err.Error()
	}
	tg.mu.Unlock()
	writeJSON(w, 200, map[string]any{"settings": s, "running": running, "error": lastErr})
}

func (a *App) hTgSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    *string `json:"token"`
		Enabled  bool    `json:"enabled"`
		NoOwn    *bool   `json:"no_own_bots"`
		NoShared *bool   `json:"no_shared_bot"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	s := a.tgSettings()
	if in.NoOwn != nil {
		s.NoOwn = *in.NoOwn
	}
	if in.NoShared != nil {
		s.NoShared = *in.NoShared
	}
	s.Enabled = in.Enabled
	if in.Token != nil {
		t := strings.TrimSpace(*in.Token)
		if t == "" {
			s.TokenEnc, s.BotName = "", ""
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			var me struct {
				ID       int64  `json:"id"`
				Username string `json:"username"`
			}
			err := a.tgCall(ctx, t, "getMe", map[string]any{}, &me, 20*time.Second)
			cancel()
			if err != nil {
				writeErr(w, 400, "Bot Token 验证失败: "+err.Error())
				return
			}
			var n int
			a.db.QueryRow(`SELECT COUNT(*) FROM telegram_bots WHERE tg_id=?`, me.ID).Scan(&n)
			if n > 0 {
				writeErr(w, 400, "这个机器人已经被用户绑定为自己的机器人，请换一个")
				return
			}
			s.TokenEnc, _ = a.encrypt(t)
			s.BotName = me.Username
		}
	}
	s.HasToken = false
	a.setSettingJSON("telegram", s)
	a.audit(currentUser(r), panelIP(r), "telegram_settings", "", map[string]any{"enabled": s.Enabled, "own_bots": !s.NoOwn, "shared_bot": !s.NoShared})
	a.tgSync()
	writeJSON(w, 200, map[string]any{"ok": true, "bot_name": s.BotName})
}

func (a *App) hTgLinks(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	all := r.URL.Query().Get("all") == "1" && u.isAdmin()
	out := []*tgLink{}
	for _, own := range []bool{false, true} {
		q, args := tgSelect(own)+` WHERE user_id=? ORDER BY id`, []any{u.ID}
		if all {
			q, args = tgSelect(own)+` ORDER BY user_id,id`, nil
		}
		rows, err := a.db.Query(q, args...)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		for rows.Next() {
			if l, err := scanTgLink(rows); err == nil {
				out = append(out, l)
			}
		}
		rows.Close()
	}
	s := a.tgSettings()
	off := a.tgSharedOff(u)
	writeJSON(w, 200, map[string]any{"links": out, "bot_name": s.BotName, "bot_ready": s.Enabled && s.TokenEnc != "" && !off, "shared_off": off})
}

func (a *App) hTgBindCode(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	conn := tgConn{name: a.tgSettings().BotName}
	if q := r.URL.Query().Get("bot"); q != "" && q != "0" {
		b := a.tgOwnBot(u.ID, q)
		if b == nil {
			writeErr(w, 404, "不存在")
			return
		}
		conn = tgConn{id: b.ID, name: b.Username}
	} else if a.tgSharedOff(u) {
		writeCode(w, 403, "tg_shared_off", "管理员没有开放公用机器人")
		return
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(1<<40))
	code := strings.ToUpper(strconv.FormatInt(n.Int64(), 36))
	tg.mu.Lock()
	for k, c := range tg.codes {
		if time.Now().After(c.exp) {
			delete(tg.codes, k)
		}
	}
	tg.codes[code] = tgCode{user: u.ID, bot: conn.id, exp: time.Now().Add(10 * time.Minute)}
	tg.mu.Unlock()
	link, group := "", ""
	if conn.name != "" {
		link = "https://t.me/" + conn.name + "?start=" + code
		group = "https://t.me/" + conn.name + "?startgroup=" + code // adds the bot to a group and sends /start@bot code there
	}
	writeJSON(w, 200, map[string]any{"code": code, "link": link, "group_link": group, "bot_name": conn.name, "expires_in": 600})
}

// tgOwnLink loads the link of a request to /telegram/links/{id} or /telegram/bot-links/{id}.
func (a *App) tgOwnLink(r *http.Request) (*tgLink, bool) {
	u := currentUser(r)
	own := strings.HasPrefix(r.URL.Path, "/panel/api/telegram/bot-links/")
	l, err := scanTgLink(a.db.QueryRow(tgSelect(own)+` WHERE id=?`, pathID(r)))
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
		Label    string   `json:"label"`
		Prompt   string   `json:"prompt"`
		Model    string   `json:"model"`
		Alerts   bool     `json:"alerts"`
		Enabled  bool     `json:"enabled"`
		Reply    string   `json:"reply_mode"`
		AllowAll *bool    `json:"allow_all"`
		Rules    *tgRules `json:"rules"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	reply, allowAll, raw := l.Reply, l.AllowAll, l.RulesRaw
	switch {
	case in.Rules != nil && l.isGroup():
		if err := in.Rules.normalize(); err != nil {
			writeCode(w, 400, "tg_rules", err.Error())
			return
		}
		raw = in.Rules.json()
		// the nearest thing an older version understands
		reply, allowAll = "mention", in.Rules.Who == "all"
		if in.Rules.Other == "all" {
			reply = "all"
		}
	case raw == "": // a page opened before the rules existed
		reply = "mention"
		if in.Reply == "all" {
			reply = "all"
		}
		if in.AllowAll != nil {
			allowAll = *in.AllowAll
		}
	}
	if len(in.Prompt) > 8000 {
		writeErr(w, 400, "提示词太长")
		return
	}
	_, err := a.db.Exec(`UPDATE `+l.table()+` SET label=?, prompt=?, model=?, alerts=?, enabled=?, reply_mode=?, allow_all=?, rules=? WHERE id=?`, strings.TrimSpace(in.Label), in.Prompt, strings.TrimSpace(in.Model), b2i(in.Alerts && currentUser(r).isAdmin()), b2i(in.Enabled), reply, b2i(allowAll), raw, l.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTgDeleteLink(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok {
		writeErr(w, 404, "不存在")
		return
	}
	a.db.Exec(`DELETE FROM `+l.table()+` WHERE id=?`, l.ID)
	tgForget(l.key())
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTgTest(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok {
		writeErr(w, 404, "不存在")
		return
	}
	if l.BotID == 0 && a.tgSharedOff(currentUser(r)) {
		writeCode(w, 403, "tg_shared_off", "管理员没有开放公用机器人")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.tgCall(ctx, a.tgConnOf(l.BotID).token, "sendMessage", map[string]any{"chat_id": l.ChatID, "text": "✅ OllamaDeck 测试消息 / test message"}, nil, 20*time.Second); err != nil {
		writeCode(w, 502, "tg_"+tgErrKind(err), err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) tgRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/telegram/settings", "admin", a.hTgSettings)
	api("PUT /panel/api/telegram/settings", "admin", a.hTgSave)
	api("GET /panel/api/telegram/links", "user", a.hTgLinks)
	api("POST /panel/api/telegram/bind-code", "user", a.hTgBindCode)
	for _, p := range []string{"/panel/api/telegram/links/{id}", "/panel/api/telegram/bot-links/{id}"} {
		api("PUT "+p, "user", a.hTgUpdateLink)
		api("DELETE "+p, "user", a.hTgDeleteLink)
		api("POST "+p+"/test", "user", a.hTgTest)
		api("POST "+p+"/check", "user", a.hTgCheck)
	}
	api("POST /panel/api/telegram/rules/try", "user", a.hTgTryRules)
	api("GET /panel/api/telegram/bots", "user", a.hTgBots)
	api("POST /panel/api/telegram/bots", "user", a.hTgBotAdd)
	api("PUT /panel/api/telegram/bots/{id}", "user", a.hTgBotUpdate)
	api("DELETE /panel/api/telegram/bots/{id}", "user", a.hTgBotDelete)
	api("GET /panel/api/guard", "admin", a.hGuardGet)
	api("PUT /panel/api/guard", "admin", a.hGuardSave)
}

// tgIsOwnerAccount: the Telegram user is one of the panel user's own bound private chats
// (a private chat's id equals the Telegram user id).
func (a *App) tgIsOwnerAccount(userID, tgUserID int64) bool {
	var n int
	a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM telegram_links WHERE user_id=? AND chat_id=? AND chat_type='private') + (SELECT COUNT(*) FROM telegram_bot_links WHERE user_id=? AND chat_id=? AND chat_type='private')`,
		userID, tgUserID, userID, tgUserID).Scan(&n)
	return n > 0
}
