package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTelegram knows a few bots by token and hands out queued updates.
type fakeTelegram struct {
	mu      sync.Mutex
	bots    map[string]string           // token -> username
	hooks   map[string]string           // token -> webhook address
	queue   map[string][]map[string]any // token -> updates
	next    int64
	sent    []map[string]any
	admins  map[int64]bool
	readAll bool
	log     []string
}

const (
	tokA = "1111111:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	tokB = "2222222:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{bots: map[string]string{tokA: "alpha_bot", tokB: "beta_bot"}, hooks: map[string]string{}, queue: map[string][]map[string]any{}, admins: map[int64]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		p := strings.Split(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
		token, method := p[0], p[len(p)-1]
		f.mu.Lock()
		defer f.mu.Unlock()
		f.log = append(f.log, method)
		name, ok := f.bots[token]
		if !ok {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
			return
		}
		id, _ := strconv.ParseInt(strings.Split(token, ":")[0], 10, 64)
		var res any = true
		switch method {
		case "getMe":
			res = map[string]any{"id": id, "is_bot": true, "username": name, "first_name": name, "can_read_all_group_messages": f.readAll}
		case "getWebhookInfo":
			res = map[string]any{"url": f.hooks[token]}
		case "deleteWebhook":
			delete(f.hooks, token)
		case "getChatMember":
			uid := int64(in["user_id"].(float64))
			st := "member"
			if f.admins[uid] {
				st = "administrator"
			}
			res = map[string]any{"status": st}
		case "getUpdates":
			if f.queue[token] == nil {
				f.mu.Unlock()
				time.Sleep(10 * time.Millisecond)
				f.mu.Lock()
			}
			res = append([]map[string]any{}, f.queue[token]...)
			f.queue[token] = nil
		case "sendMessage":
			in["_bot"] = name
			f.sent = append(f.sent, in)
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": res})
	}))
	t.Setenv("OLLAMADECK_TELEGRAM_API", srv.URL)
	tg = newTgState()
	t.Cleanup(func() {
		tg.mu.Lock()
		for _, r := range tg.runs {
			r.cancel()
		}
		tg.mu.Unlock()
		srv.Close()
	})
	return f
}

func (f *fakeTelegram) say(token string, chat, from int64, text string, more map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	typ := "supergroup"
	if chat > 0 {
		typ = "private"
	}
	m := map[string]any{"message_id": 100 + f.next, "text": text, "chat": map[string]any{"id": chat, "type": typ, "title": "G"}, "from": map[string]any{"id": from, "first_name": fmt.Sprint("u", from)}}
	for k, v := range more {
		m[k] = v
	}
	f.next++
	f.queue[token] = append(f.queue[token], map[string]any{"update_id": f.next, "message": m})
}

// wait returns the text of the next message a bot sends, "" when it stays silent.
func (f *fakeTelegram) wait(silent bool) map[string]any {
	d := 5 * time.Second
	if silent {
		d = 250 * time.Millisecond
	}
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		f.mu.Lock()
		if len(f.sent) > 0 {
			m := f.sent[0]
			f.sent = f.sent[1:]
			f.mu.Unlock()
			return m
		}
		f.mu.Unlock()
	}
	return map[string]any{"text": ""}
}

func TestOwnTelegramBot(t *testing.T) {
	f := newFakeTelegram(t)
	app := newTestApp(t)
	addFakeDevice(t, app, "dev-secret", "qwen3:1b")
	alice, _ := signIn(t, app, "alice", "user")
	bob, bid := signIn(t, app, "bob", "user")
	const base = "/panel/api/telegram"

	// adding a bot
	if st, m, _ := alice.do("POST", base+"/bots", map[string]any{"token": "1:x/../getMe"}); st != 400 || m["code"] != "tg_format" {
		t.Fatal(st, m)
	}
	if st, m, _ := alice.do("POST", base+"/bots", map[string]any{"token": "3333333:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"}); st != 400 || m["code"] != "tg_token" {
		t.Fatal(st, m)
	}
	f.hooks[tokA] = "https://elsewhere.example"
	if st, m, _ := alice.do("POST", base+"/bots", map[string]any{"token": tokA}); st != 409 || m["code"] != "tg_webhook" || f.hooks[tokA] == "" {
		t.Fatal(st, m)
	}
	if st, m, _ := alice.do("POST", base+"/bots", map[string]any{"token": tokA, "take_over": true}); st != 200 {
		t.Fatal(st, m)
	}
	if st, m, _ := bob.do("POST", base+"/bots", map[string]any{"token": tokA}); st != 409 || m["code"] != "tg_taken" {
		t.Fatal(st, m)
	}
	if st, m, _ := bob.do("POST", base+"/bots", map[string]any{"token": tokB}); st != 200 {
		t.Fatal(st, m)
	}
	_, m, _ := alice.do("GET", base+"/bots", nil)
	bots := m["bots"].([]any)
	if len(bots) != 1 || strings.Contains(mustJSON(m), "AAAA") {
		t.Fatal(m)
	}
	botID := fmt.Sprint(bots[0].(map[string]any)["id"])

	// other users cannot use, switch or delete it
	for _, c := range []struct{ method, path string }{{"POST", "/bind-code?bot=" + botID}, {"PUT", "/bots/" + botID}, {"DELETE", "/bots/" + botID}} {
		if st, m, _ := bob.do(c.method, base+c.path, map[string]any{"enabled": false}); st != 404 {
			t.Error(c, st, m)
		}
	}

	// a code only works with the bot it was made for
	_, m, _ = alice.do("POST", base+"/bind-code?bot="+botID, nil)
	code := m["code"].(string)
	if m["group_link"] != "https://t.me/alpha_bot?startgroup="+code {
		t.Fatal(m)
	}
	f.say(tokB, -500, 7, "/start@beta_bot "+code, nil)
	if s := f.wait(false)["text"].(string); !strings.Contains(s, "无效") {
		t.Fatal(s)
	}
	for _, g := range []int64{-500, -600} {
		f.say(tokA, g, 7, "/start@alpha_bot "+code, nil)
		if s := f.wait(false)["text"].(string); !strings.Contains(s, "已绑定") {
			t.Fatal(s)
		}
		_, m, _ = alice.do("POST", base+"/bind-code?bot="+botID, nil)
		code = m["code"].(string)
	}
	_, m, _ = alice.do("GET", base+"/links", nil)
	links := m["links"].([]any)
	if len(links) != 2 {
		t.Fatal(m)
	}
	l := links[0].(map[string]any)
	path := base + "/bot-links/" + fmt.Sprint(l["id"])
	rules := l["rules"].(map[string]any)
	save := func(kv ...any) {
		t.Helper()
		for i := 0; i < len(kv); i += 2 {
			rules[kv[i].(string)] = kv[i+1]
		}
		l["rules"] = rules
		if st, m, _ := alice.do("PUT", path, l); st != 200 {
			t.Fatal(st, m)
		}
	}
	if st, _, _ := bob.do("PUT", path, l); st != 404 {
		t.Error("bob changed alice's rules", st)
	}
	if st, _, _ := bob.do("POST", path+"/check", nil); st != 404 {
		t.Error("bob checked alice's group", st)
	}

	expect := func(what, want string) {
		t.Helper()
		got := f.wait(want == "")
		if got["text"] != want {
			t.Errorf("%s: %q, want %q", what, got["text"], want)
		}
	}
	f.say(tokA, -500, 8, "@alpha_bot hello", nil)
	if got := f.wait(false); got["text"] != "hi" || got["reply_parameters"] == nil || got["_bot"] != "alpha_bot" {
		t.Fatal(got)
	}
	var n int
	app.db.QueryRow(`SELECT COUNT(*) FROM request_logs WHERE entry='telegram'`).Scan(&n)
	if n != 1 {
		t.Error("usage rows", n)
	}
	f.say(tokA, -500, 8, "just talking", nil)
	expect("chatter", "")
	f.say(tokA, -500, 8, "@alpha_bot2 hello", nil)
	expect("another bot's name", "")
	f.say(tokA, -500, 8, "/weather", nil)
	expect("another bot's command", "")

	save("keywords", []string{"Price"}, "block_words", []string{"casino"}, "block_reply", "no", "quote", false)
	f.say(tokA, -500, 8, "what is the price", nil)
	if got := f.wait(false); got["text"] != "hi" || got["reply_parameters"] != nil {
		t.Error(got)
	}
	f.say(tokA, -500, 8, "@alpha_bot casino", nil)
	expect("blocked word", "no")
	f.say(tokA, -600, 8, "what is the price", nil)
	expect("the other group has its own rules", "")

	// background messages reach the next question, once
	save("other", "context")
	f.say(tokA, -500, 8, "the meeting is at 5", nil)
	expect("context", "")
	key := tgKey{true, int64(l["id"].(float64))}
	if len(tg.recent[key]) != 1 {
		t.Fatal(tg.recent)
	}
	f.say(tokA, -500, 9, "@alpha_bot when?", nil)
	expect("question", "hi")
	time.Sleep(20 * time.Millisecond)
	tg.mu.Lock()
	if h := mustJSON(tg.history[key]); !strings.Contains(h, "u8：the meeting is at 5") || len(tg.recent[key]) != 0 {
		t.Error(h, tg.recent)
	}
	tg.mu.Unlock()

	// limits do not count the owner
	save("other", "ignore", "user_hour", 1, "limit_reply", "slow down")
	for i, want := range []string{"hi", "slow down", ""} {
		f.say(tokA, -500, 20, "@alpha_bot q", nil)
		expect(fmt.Sprint("limit ", i), want)
	}
	for range 2 {
		f.say(tokA, -500, 7, "@alpha_bot q", nil)
		expect("owner", "hi")
	}

	save("user_hour", 0, "who", "admins", "commands", "owner")
	f.admins[31] = true
	f.say(tokA, -500, 30, "@alpha_bot q", nil)
	expect("member", "")
	f.say(tokA, -500, 31, "@alpha_bot q", nil)
	expect("admin", "hi")
	f.say(tokA, -500, 31, "/new@alpha_bot", nil)
	expect("command of a member", "")

	// a disabled user's bots stop, and deleting a bot removes its chats
	if tg.runs[int64(bots[0].(map[string]any)["id"].(float64))] == nil {
		t.Fatal("not running")
	}
	app.db.Exec(`UPDATE users SET disabled=1 WHERE id=?`, bid)
	app.tgSync()
	if len(tg.runs) != 1 {
		t.Error("runs", len(tg.runs))
	}
	if st, m, _ := alice.do("DELETE", base+"/bots/"+botID, nil); st != 200 || len(tg.runs) != 0 {
		t.Error(st, m, len(tg.runs))
	}
	if n := count(app, `SELECT COUNT(*) FROM telegram_bot_links`); n != 0 {
		t.Error("links left", n)
	}
}

func TestOwnBotsCanBeSwitchedOff(t *testing.T) {
	newFakeTelegram(t)
	app := newTestApp(t)
	alice, _ := signIn(t, app, "alice", "user")
	admin, _ := signIn(t, app, "root", "admin")
	if st, m, _ := alice.do("POST", "/panel/api/telegram/bots", map[string]any{"token": tokA}); st != 200 {
		t.Fatal(st, m)
	}
	if st, m, _ := admin.do("PUT", "/panel/api/telegram/settings", map[string]any{"enabled": true, "token": tokA}); st != 400 {
		t.Error("a user's bot became the shared one", st, m)
	}
	if st, m, _ := admin.do("PUT", "/panel/api/telegram/settings", map[string]any{"enabled": false, "no_own_bots": true}); st != 200 || len(tg.runs) != 0 {
		t.Error(st, m, len(tg.runs))
	}
	if st, m, _ := alice.do("POST", "/panel/api/telegram/bots", map[string]any{"token": tokB}); st != 403 || m["code"] != "tg_own_off" {
		t.Error(st, m)
	}
}

// Groups bound by an older version behave as before.
func TestOldGroupRules(t *testing.T) {
	msg := tgIncoming{Text: "hello"}
	photo := tgIncoming{Text: "caption", Media: true, Mention: true}
	for _, c := range []struct {
		reply    string
		allowAll bool
		action   string
		who      string
	}{{"mention", true, "ignore", "all"}, {"all", false, "answer", "owner"}} {
		r := (&tgLink{ChatType: "group", Reply: c.reply, AllowAll: c.allowAll}).rules()
		if d := r.decide(msg); d.Action != c.action || r.Who != c.who || !r.Footer || !r.Quote {
			t.Error(c, d, r)
		}
		if d := r.decide(photo); d.Action != "ignore" {
			t.Error(d)
		}
	}
}

func TestGroupRules(t *testing.T) {
	set := func(f func(*tgRules)) *tgRules { r := newTgRules(); f(r); return r }
	all := func(r *tgRules) { r.Other = "all" }
	questions := func(r *tgRules) { r.Other = "questions" }
	for i, c := range []struct {
		r    *tgRules
		in   tgIncoming
		want string
	}{
		{newTgRules(), tgIncoming{Text: "x", Mention: true}, "answer mention"},
		{newTgRules(), tgIncoming{Text: "x", Reply: true}, "answer reply"},
		{newTgRules(), tgIncoming{Text: "x"}, "ignore other"},
		{set(func(r *tgRules) { r.Mention = false }), tgIncoming{Text: "x", Mention: true}, "ignore other"},
		{set(func(r *tgRules) { r.BlockUsers = []string{"@Spam", "77"} }), tgIncoming{Text: "x", Mention: true, From: tgUser{Username: "spam"}}, "ignore block_user"},
		{set(func(r *tgRules) { r.BlockUsers = []string{"@Spam", "77"} }), tgIncoming{Text: "x", Mention: true, From: tgUser{ID: 77}}, "ignore block_user"},
		{set(all), tgIncoming{Text: "x"}, "answer all"},
		{set(all), tgIncoming{Text: "x", Forwarded: true}, "ignore forward"},
		{set(all), tgIncoming{Text: "x", Forwarded: true, Mention: true}, "answer mention"},
		{set(all), tgIncoming{Text: "x", ToSomeone: true}, "ignore others"},
		{set(all), tgIncoming{Text: "看这个 @someone"}, "ignore others"},
		{set(all), tgIncoming{Text: "mail me a@example.com"}, "answer all"},
		{set(all), tgIncoming{Text: "https://a.example/x"}, "ignore links"},
		{set(all), tgIncoming{Text: "https://a.example/x 讲了啥"}, "answer all"},
		{set(func(r *tgRules) { all(r); r.MinLen = 3 }), tgIncoming{Text: "好的"}, "ignore short"},
		{set(all), tgIncoming{Media: true}, "ignore media"},
		{newTgRules(), tgIncoming{Media: true, Text: "x", Mention: true}, "answer mention"},
		{set(func(r *tgRules) { r.MediaReply = "text only" }), tgIncoming{Media: true, Reply: true}, "text media"},
		{set(questions), tgIncoming{Text: "明天怎么去"}, "answer question"},
		{set(questions), tgIncoming{Text: "これはいくらですか"}, "answer question"},
		{set(questions), tgIncoming{Text: "how does it work"}, "answer question"},
		{set(questions), tgIncoming{Text: "이거 되나요"}, "answer question"},
		{set(questions), tgIncoming{Text: "明天见"}, "ignore no_question"},
		{set(questions), tgIncoming{Text: "https://a.example/?q=1"}, "ignore no_question"},
	} {
		if d := c.r.decide(c.in); d.Action+" "+d.Why != c.want {
			t.Errorf("%d: %v, want %s", i, d, c.want)
		}
	}
	bad := &tgRules{Who: "everybody", Other: "?", MinLen: -1}
	if err := bad.normalize(); err != nil || bad.Who != "owner" || bad.Other != "ignore" || bad.MinLen != 0 {
		t.Error(bad, err)
	}
}

func TestSharedBotOnlyForAdmins(t *testing.T) {
	f := newFakeTelegram(t)
	app := newTestApp(t)
	addFakeDevice(t, app, "d", "qwen3:1b")
	alice, _ := signIn(t, app, "alice", "user")
	admin, _ := signIn(t, app, "root", "admin")
	const base = "/panel/api/telegram"
	set := func(off bool) {
		t.Helper()
		if st, m, _ := admin.do("PUT", base+"/settings", map[string]any{"enabled": true, "no_shared_bot": off}); st != 200 {
			t.Fatal(st, m)
		}
	}
	if st, m, _ := admin.do("PUT", base+"/settings", map[string]any{"enabled": true, "token": tokA}); st != 200 {
		t.Fatal(st, m)
	}
	code := func(c *tclient) string {
		t.Helper()
		_, m, _ := c.do("POST", base+"/bind-code", nil)
		s, _ := m["code"].(string)
		return s
	}
	say := func(chat, from int64, text, want string) {
		t.Helper()
		f.say(tokA, chat, from, text, nil)
		if got := f.wait(want == "")["text"].(string); !strings.Contains(got, want) || want == "" && got != "" {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
	say(-500, 7, "/bind@alpha_bot "+code(alice), "已绑定")
	say(-500, 7, "@alpha_bot q", "hi")
	say(8, 8, "/bind "+code(admin), "已绑定")
	late := code(alice)

	set(true)
	say(-500, 7, "@alpha_bot q", "没有开放公用机器人")
	say(-500, 7, "chatter", "")
	say(-501, 7, "/bind@alpha_bot "+late, "没有开放公用机器人")
	say(8, 8, "q", "hi") // admins keep it
	_, m, _ := alice.do("GET", base+"/links", nil)
	l := m["links"].([]any)
	if len(l) != 1 || m["bot_ready"] != false || m["shared_off"] != true {
		t.Error(m)
	}
	id := fmt.Sprint(l[0].(map[string]any)["id"])
	for _, p := range []string{"/bind-code", "/links/" + id + "/test"} {
		if st, m, _ := alice.do("POST", base+p, nil); st != 403 || m["code"] != "tg_shared_off" {
			t.Error(p, st, m)
		}
	}
	if st, m, _ := alice.do("POST", base+"/bots", map[string]any{"token": tokB}); st != 200 {
		t.Error("own bots are a separate switch", st, m)
	}

	set(false)
	say(-500, 7, "@alpha_bot q", "hi")
}
