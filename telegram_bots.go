// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Users' own Telegram bots. Each runs its own polling loop with the permissions and quota of the
// user who added it; it only binds chats of that user.

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const tgMaxOwnBots = 5

// tgConn is a bot to talk through: the shared one (id 0) or a user's own.
type tgConn struct {
	id    int64
	token string
	name  string // username, without @
}

type tgBot struct {
	ID       int64  `json:"id"`
	UserID   int64  `json:"-"`
	TgID     int64  `json:"tg_id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	TokenEnc string `json:"-"`
	Enabled  bool   `json:"enabled"`
	ReadAll  bool   `json:"read_all"` // privacy mode is off: the bot sees every group message
	Created  int64  `json:"created_at"`
	Running  bool   `json:"running"`
	Error    string `json:"error,omitempty"` // tgErrKind
}

const tgBotCols = `id,user_id,tg_id,username,name,token_enc,enabled,read_all,created_at`

func scanTgBot(row interface{ Scan(...any) error }) (*tgBot, error) {
	var b tgBot
	err := row.Scan(&b.ID, &b.UserID, &b.TgID, &b.Username, &b.Name, &b.TokenEnc, &b.Enabled, &b.ReadAll, &b.Created)
	return &b, err
}

// tgBotCond narrows a link table to one bot; the shared table has no bot column.
func tgBotCond(own bool) string {
	if own {
		return "bot_id=?"
	}
	return "0=?"
}

func (a *App) tgConnOf(id int64) tgConn {
	if id == 0 {
		return tgConn{token: a.tgToken(), name: a.tgSettings().BotName}
	}
	b, err := scanTgBot(a.db.QueryRow(`SELECT `+tgBotCols+` FROM telegram_bots WHERE id=?`, id))
	if err != nil {
		return tgConn{id: id}
	}
	t, _ := a.decrypt(b.TokenEnc)
	return tgConn{id: id, token: t, name: b.Username}
}

func (a *App) tgOwnBot(uid int64, id string) *tgBot {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil
	}
	b, err := scanTgBot(a.db.QueryRow(`SELECT `+tgBotCols+` FROM telegram_bots WHERE id=? AND user_id=?`, n, uid))
	if err != nil {
		return nil
	}
	return b
}

type tgMe struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	ReadAll   bool   `json:"can_read_all_group_messages"`
}

func (a *App) tgGetMe(ctx context.Context, token string) (tgMe, error) {
	var me tgMe
	err := a.tgCall(ctx, token, "getMe", map[string]any{}, &me, 20*time.Second)
	return me, err
}

// tgRefreshBot picks up a new name or privacy setting from BotFather.
func (a *App) tgRefreshBot(ctx context.Context, bot *tgConn) {
	me, err := a.tgGetMe(ctx, bot.token)
	if err != nil || me.Username == "" {
		return
	}
	bot.name = me.Username
	a.db.Exec(`UPDATE telegram_bots SET username=?, name=?, read_all=? WHERE id=?`, me.Username, me.FirstName, b2i(me.ReadAll), bot.id)
}

// tgErrKind sorts Telegram errors into the kinds the page can explain.
func tgErrKind(err error) string {
	s := err.Error()
	switch {
	case !strings.HasPrefix(s, "Telegram: "):
		return "network"
	case strings.Contains(s, "Unauthorized") || s == "Telegram: Not Found":
		return "token"
	case strings.Contains(s, "Conflict"):
		return "conflict"
	case strings.Contains(s, "kicked") || strings.Contains(s, "not a member") || strings.Contains(s, "chat not found") || strings.Contains(s, "blocked by the user"):
		return "not_in_chat"
	}
	return "other"
}

// ---------- polling loops ----------

type tgRun struct {
	cancel context.CancelFunc
	sig    string
}

// tgWatch starts the bots and keeps the loops in step with the database, e.g. when a user is disabled or deleted.
func (a *App) tgWatch(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		a.tgSync()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tgSync starts and stops polling loops so that exactly the enabled bots of active users run.
func (a *App) tgSync() {
	if a.cfg.Edge {
		return
	}
	tg.syncMu.Lock()
	defer tg.syncMu.Unlock()
	type want struct {
		conn tgConn
		sig  string
	}
	wants := map[int64]want{}
	s := a.tgSettings()
	if s.Enabled && s.TokenEnc != "" {
		wants[0] = want{tgConn{token: a.tgToken(), name: s.BotName}, s.TokenEnc}
	}
	if !s.NoOwn {
		rows, err := a.db.Query(`SELECT b.id,b.token_enc,b.username FROM telegram_bots b JOIN users u ON u.id=b.user_id WHERE b.enabled=1 AND u.disabled=0`)
		if err != nil {
			return // keep what runs
		}
		for rows.Next() {
			var c tgConn
			var enc string
			rows.Scan(&c.id, &enc, &c.name)
			if c.token, _ = a.decrypt(enc); c.token != "" {
				wants[c.id] = want{c, enc}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return
		}
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for id, run := range tg.runs {
		if w, ok := wants[id]; !ok || w.sig != run.sig {
			run.cancel()
			delete(tg.runs, id)
			delete(tg.errs, id)
		}
	}
	for id, w := range wants {
		if tg.runs[id] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		tg.runs[id] = &tgRun{cancel, w.sig}
		go a.tgLoop(ctx, w.conn)
	}
}

// ---------- HTTP ----------

func (a *App) hTgBots(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT `+tgBotCols+` FROM telegram_bots WHERE user_id=? ORDER BY id`, currentUser(r).ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []*tgBot{}
	for rows.Next() {
		if b, err := scanTgBot(rows); err == nil {
			out = append(out, b)
		}
	}
	tg.mu.Lock()
	for _, b := range out {
		b.Running = tg.runs[b.ID] != nil
		if err := tg.errs[b.ID]; err != nil {
			b.Error = tgErrKind(err)
		}
	}
	tg.mu.Unlock()
	writeJSON(w, 200, map[string]any{"bots": out, "allowed": !a.tgSettings().NoOwn, "max": tgMaxOwnBots})
}

// the token becomes part of an address, so nothing else may pass
var reTgToken = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,100}$`)

// hTgBotAdd adds a bot, or replaces the token of one the user already has.
func (a *App) hTgBotAdd(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Token    string `json:"token"`
		TakeOver bool   `json:"take_over"` // disconnect the service that receives the bot's messages now
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	if a.tgSettings().NoOwn {
		writeCode(w, 403, "tg_own_off", "管理员没有开放绑定自己的机器人")
		return
	}
	token := strings.TrimSpace(in.Token)
	if !reTgToken.MatchString(token) {
		writeCode(w, 400, "tg_format", "Token 格式不对，应该像 123456789:AA…")
		return
	}
	if !rateOK("tgbot:"+strconv.FormatInt(u.ID, 10), 20, time.Hour) {
		writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	fail := func(err error) { writeCode(w, 400, "tg_"+tgErrKind(err), err.Error()) }
	me, err := a.tgGetMe(ctx, token)
	if err != nil {
		fail(err)
		return
	}
	if !me.IsBot || me.Username == "" {
		writeCode(w, 400, "tg_token", "这不是机器人的 Token")
		return
	}
	if shared := a.tgToken(); strings.HasPrefix(shared, strconv.FormatInt(me.ID, 10)+":") {
		writeCode(w, 409, "tg_shared", "这是本站的公用机器人，请用自己创建的机器人")
		return
	}
	old, err := scanTgBot(a.db.QueryRow(`SELECT `+tgBotCols+` FROM telegram_bots WHERE tg_id=?`, me.ID))
	if err != nil {
		old = nil
	}
	if old != nil && old.UserID != u.ID {
		// whoever holds the current token owns the bot; an entry with a revoked token must not lock them out
		t, _ := a.decrypt(old.TokenEnc)
		if _, err := a.tgGetMe(ctx, t); t == token || err == nil || tgErrKind(err) != "token" {
			writeCode(w, 409, "tg_taken", "这个机器人已经被其他账号绑定")
			return
		}
	}
	if old == nil {
		var n int
		a.db.QueryRow(`SELECT COUNT(*) FROM telegram_bots WHERE user_id=?`, u.ID).Scan(&n)
		if n >= tgMaxOwnBots {
			writeCode(w, 400, "tg_max", "每个用户最多 "+strconv.Itoa(tgMaxOwnBots)+" 个机器人")
			return
		}
	}
	var hook struct {
		URL string `json:"url"`
	}
	if err := a.tgCall(ctx, token, "getWebhookInfo", map[string]any{}, &hook, 20*time.Second); err != nil {
		fail(err)
		return
	}
	if hook.URL != "" && !in.TakeOver {
		writeCode(w, 409, "tg_webhook", "这个机器人正在被其他服务使用")
		return
	}
	// a new bot must not answer what was written before it was added here
	if err := a.tgCall(ctx, token, "deleteWebhook", map[string]any{"drop_pending_updates": old == nil || old.UserID != u.ID}, nil, 20*time.Second); err != nil {
		fail(err)
		return
	}
	enc, err := a.encrypt(token)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if old != nil && old.UserID == u.ID {
		_, err = a.db.Exec(`UPDATE telegram_bots SET token_enc=?, username=?, name=?, read_all=?, enabled=1 WHERE id=?`, enc, me.Username, me.FirstName, b2i(me.ReadAll), old.ID)
	} else {
		if old != nil {
			a.db.Exec(`DELETE FROM telegram_bots WHERE id=?`, old.ID)
		}
		_, err = a.db.Insert(`INSERT INTO telegram_bots(user_id,tg_id,username,name,token_enc,read_all,created_at) VALUES(?,?,?,?,?,?,?)`,
			u.ID, me.ID, me.Username, me.FirstName, enc, b2i(me.ReadAll), time.Now().Unix())
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "telegram_bot_add", "@"+me.Username, nil)
	a.tgSync()
	writeJSON(w, 200, map[string]any{"ok": true, "username": me.Username})
}

func (a *App) hTgBotUpdate(w http.ResponseWriter, r *http.Request) {
	b := a.tgOwnBot(currentUser(r).ID, r.PathValue("id"))
	if b == nil {
		writeErr(w, 404, "不存在")
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	a.db.Exec(`UPDATE telegram_bots SET enabled=? WHERE id=?`, b2i(in.Enabled), b.ID)
	a.tgSync()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTgBotDelete(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	b := a.tgOwnBot(u.ID, r.PathValue("id"))
	if b == nil {
		writeErr(w, 404, "不存在")
		return
	}
	if _, err := a.db.Exec(`DELETE FROM telegram_bots WHERE id=?`, b.ID); err != nil { // with its chats
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "telegram_bot_delete", "@"+b.Username, nil)
	a.tgSync()
	writeJSON(w, 200, map[string]any{"ok": true})
}
