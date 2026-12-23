// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// signIn creates a user and returns a client that is signed in as them.
func signIn(t *testing.T, app *App, name, role string) (*tclient, int64) {
	t.Helper()
	id, err := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES(?,?,?,1)`, name, hashPassword("password1"), role)
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, app)
	if st, m, _ := c.do("POST", "/panel/api/auth/login", map[string]any{"username": name, "password": "password1"}); st != 200 {
		t.Fatal(st, m)
	}
	return c, id
}

// raw is tclient.do for answers that are not JSON objects.
func raw(c *tclient, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-OllamaDeck", "1")
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	return w
}

func TestGatewayRequestChecks(t *testing.T) {
	e := newRouteEnv(t)
	f := addFakeDevice(t, e.app, "a", "small:1b", "large:70b", "bge-m3")
	e.app.db.Exec(`UPDATE users SET allowed_models='["small:1b"]' WHERE id=?`, e.uid)

	if st, b := e.call(t, e.user, "POST", "/api/chat", `{"model":"small:1b","messages":[]}`); st != 200 {
		t.Fatal(st, b)
	}
	before := f.hits.Load()
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/chat", `{"model":"large:70b","messages":[]}`, 403},
		{"POST", "/api/chat", `{"Model":"large:70b","messages":[]}`, 400},
		{"POST", "/api/chat", `{"model":"small:1b","MODEL":"large:70b"}`, 400},
		{"POST", "/api/show", `{"model":"small:1b","moDel":"large:70b"}`, 400},
		{"POST", "/api/chat", `{"model":"large:70b"} x`, 400},
		{"POST", "/api/chat", `[]`, 400},
		{"POST", "/api/chat", `null`, 400},
		{"POST", "/api/chat", ``, 400},
		{"POST", "/api/chat", `{"messages":[]}`, 400},
		{"PUT", "/api/chat", `{"model":"large:70b"}`, 405},
		{"GET", "/api/show", `{"model":"large:70b"}`, 405},
		{"DELETE", "/api/tags", ``, 405},
		{"POST", "/api/blobs/sha256:abc", `x`, 404},
		{"POST", "/api/pull", `{"model":"small:1b"}`, 403},
	} {
		if st, b := e.call(t, e.user, c.method, c.path, c.body); st != c.want {
			t.Errorf("%s %s %s: %d %s, want %d", c.method, c.path, c.body, st, b, c.want)
		}
	}
	if n := f.hits.Load(); n != before {
		t.Errorf("%d refused requests reached the device", n-before)
	}
	for _, p := range []string{"/v1/models", "/api/tags"} {
		if st, b := e.call(t, e.user, "GET", p, ""); st != 200 || strings.Contains(b, "large") {
			t.Error(p, st, b)
		}
	}
}

func TestGatewayPlanCoversEmbeddings(t *testing.T) {
	e := newRouteEnv(t)
	addFakeDevice(t, e.app, "a", "bge-m3")
	e.app.setSetting("plans_enforce", "1")
	for _, p := range []string{"/api/embed", "/api/embeddings", "/v1/embeddings"} {
		if st, b := e.call(t, e.user, "POST", p, `{"model":"bge-m3","input":"x"}`); st != 402 {
			t.Error(p, st, b)
		}
		if st, b := e.call(t, e.adm, "POST", p, `{"model":"bge-m3","input":"x"}`); st != 200 {
			t.Error("admin", p, st, b)
		}
	}
	if st, _ := e.call(t, e.user, "GET", "/v1/models", ""); st != 200 {
		t.Error("model list must stay readable", st)
	}
}

func TestModelManagementNeedsAdminOwner(t *testing.T) {
	e := newRouteEnv(t)
	addFakeDevice(t, e.app, "a", "small:1b", "large:70b") // a fake server: nothing is really deleted
	var aid int64
	e.app.db.QueryRow(`SELECT id FROM users WHERE username='root'`).Scan(&aid)
	_, key, err := e.app.createKey(aid, KeyInput{Name: "m", Scopes: []string{"models:write"}, AllowedModels: []string{"small:1b"}})
	if err != nil {
		t.Fatal(err)
	}
	if st, b := e.call(t, key, "DELETE", "/api/delete", `{"model":"small:1b"}`); st != 200 {
		t.Fatal(st, b)
	}
	if st, b := e.call(t, key, "DELETE", "/api/delete", `{"model":"large:70b"}`); st != 403 {
		t.Error(st, b)
	}
	if st, b := e.call(t, key, "POST", "/api/copy", `{"source":"large:70b","destination":"small:1b"}`); st != 403 {
		t.Error(st, b)
	}
	e.app.db.Exec(`UPDATE users SET role='user' WHERE id=?`, aid)
	if st, b := e.call(t, key, "DELETE", "/api/delete", `{"model":"small:1b"}`); st != 403 {
		t.Error("owner is no longer an admin", st, b)
	}
}

// Every per-user object must be out of reach for other users.
func TestOtherUsersData(t *testing.T) {
	app := newTestApp(t)
	app.setSetting("allow_key_without_ip", "1")
	alice, aid := signIn(t, app, "alice", "user")
	bob, _ := signIn(t, app, "bob", "user")
	now := time.Now().Unix()
	ins := func(q string, args ...any) string {
		id, err := app.db.Insert(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	conv := "/panel/api/chat/conversations/" + ins(`INSERT INTO conversations(user_id,title,model,messages,created_at,updated_at) VALUES(?,'secret-title','m','[]',?,?)`, aid, now, now)
	mem := "/panel/api/chat/memories/" + ins(`INSERT INTO memories(user_id,content,created_at) VALUES(?,'secret-memory',?)`, aid, now)
	link := "/panel/api/telegram/links/" + ins(`INSERT INTO telegram_links(user_id,chat_id,label,created_at) VALUES(?,42,'secret-label',?)`, aid, now)
	k, _, err := app.createKey(aid, KeyInput{Name: "secret-key", Scopes: []string{"inference"}})
	if err != nil {
		t.Fatal(err)
	}
	key := "/panel/api/keys/" + strconv.FormatInt(k.ID, 10)
	// both sessions passed the second factor, so only ownership decides
	app.db.Exec(`UPDATE sessions SET totp_at=?`, now)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", conv, nil},
		{"PUT", conv, map[string]any{"title": "changed", "model": "m", "messages": []any{map[string]any{"role": "user", "content": "x"}}}},
		{"DELETE", conv, nil},
		{"DELETE", mem, nil},
		{"PUT", link, map[string]any{"label": "changed", "enabled": true}},
		{"DELETE", link, nil},
		{"POST", link + "/test", nil},
		{"PUT", key, map[string]any{"name": "changed", "scopes": []string{"inference"}}},
		{"POST", key + "/reveal", nil},
		{"POST", key + "/revoke", nil},
		{"DELETE", key, nil},
	} {
		st, m, _ := bob.do(c.method, c.path, c.body)
		if st < 400 && c.method != "DELETE" { // deleting nothing may answer ok; the rows are checked below
			t.Errorf("%s %s: %d %v", c.method, c.path, st, m)
		}
		if strings.Contains(mustJSON(m), "secret") {
			t.Errorf("%s %s shows another user's data: %v", c.method, c.path, m)
		}
	}
	for q, want := range map[string]string{
		`SELECT title FROM conversations WHERE user_id=?`:                  "secret-title",
		`SELECT content FROM memories WHERE user_id=?`:                     "secret-memory",
		`SELECT label FROM telegram_links WHERE user_id=?`:                 "secret-label",
		`SELECT name FROM api_keys WHERE user_id=? AND revoked_at IS NULL`: "secret-key",
	} {
		var got string
		app.db.QueryRow(q, aid).Scan(&got)
		if got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	for _, p := range []string{"/chat/conversations", "/chat/profile", "/keys", "/telegram/links?all=1", "/logs/requests", "/usage"} {
		if w := raw(bob, "GET", "/panel/api"+p); w.Code != 200 || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body.String())
		}
		if w := raw(alice, "GET", "/panel/api"+p); w.Code != 200 {
			t.Errorf("owner %s: %d", p, w.Code)
		}
	}
}

// Admin pages refuse ordinary users and visitors.
func TestAdminRoutesRefuseUsers(t *testing.T) {
	app := newTestApp(t)
	user, _ := signIn(t, app, "alice", "user")
	visitor := newClient(t, app)
	for _, r := range []string{"GET /users", "PUT /users/1", "GET /settings", "GET /devices", "GET /logs/audit", "GET /ip-rules", "GET /backup", "GET /backup/download?key=x",
		"POST /backup/restore", "GET /sys/fs?path=/", "GET /sys/fs/download?path=/x", "POST /sys/fs/upload", "POST /sys/fs/delete", "GET /sys/ps",
		"GET /terminal/logs", "GET /terminal/logs/x.log", "POST /devices/1/terminal", "GET /terminal/ws", "GET /plans", "POST /plans", "GET /tasks", "GET /domains",
		"GET /telegram/settings", "GET /library", "GET /admin/model-routes", "POST /models/pull-url", "GET /vast"} {
		m, p, _ := strings.Cut(r, " ")
		if w := raw(user, m, "/panel/api"+p); w.Code != 403 {
			t.Errorf("user %s: %d", r, w.Code)
		}
		if w := raw(visitor, m, "/panel/api"+p); w.Code != 401 {
			t.Errorf("visitor %s: %d", r, w.Code)
		}
	}
}

// Text from the caller is always a value, never part of a statement.
func TestQuotesInParameters(t *testing.T) {
	app := newTestApp(t)
	admin, _ := signIn(t, app, "root", "admin")
	q := `%27%20OR%201%3D1%20--%20`
	for _, p := range []string{"/usage?days=" + q + "&group=" + q, "/usage?by=" + q, "/logs/requests?model=" + q + "&key=" + q + "&status=" + q,
		"/logs/audit?q=" + q + "&action=" + q, "/bench/results?model=" + q, "/models/marks?device=" + q} {
		if w := raw(admin, "GET", "/panel/api"+p); w.Code >= 500 || strings.Contains(strings.ToLower(w.Body.String()), "syntax") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body.String())
		}
	}
	c := newClient(t, app)
	for _, name := range []string{`' OR 1=1 --`, `root' --`, `root" OR "1"="1`} {
		if st, _, _ := c.do("POST", "/panel/api/auth/login", map[string]any{"username": name, "password": "x"}); st != 401 {
			t.Error(name, st)
		}
	}
}

func TestStaticFilesStayInside(t *testing.T) {
	app := newTestApp(t)
	c := newClient(t, app)
	for _, p := range []string{"/../go.mod", "/assets/../../go.mod", "/../../etc/passwd", `/assets/..\..\go.mod`} {
		req := httptest.NewRequest("GET", "/", nil)
		req.URL.Path = p
		w := httptest.NewRecorder()
		c.h.ServeHTTP(w, req)
		if b := w.Body.String(); strings.Contains(b, "module ") || strings.Contains(b, "root:") {
			t.Errorf("%s left the web root", p)
		}
	}
}

func TestPanelHeaders(t *testing.T) {
	app := newTestApp(t)
	h := raw(newClient(t, app), "GET", "/").Header()
	csp := h.Get("Content-Security-Policy")
	for _, s := range []string{"script-src 'self';", "object-src 'none'", "frame-ancestors 'none'", "base-uri 'self'"} {
		if !strings.Contains(csp, s) {
			t.Errorf("CSP has no %q: %s", s, csp)
		}
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff missing")
	}
}

func TestTOTPAttemptLimit(t *testing.T) {
	app := newTestApp(t)
	c, uid := signIn(t, app, "alice", "user")
	secret := newTOTPSecret()
	enc, _ := app.encrypt(secret)
	app.db.Exec(`UPDATE users SET totp_enabled=1, totp_secret_enc=? WHERE id=?`, enc, uid)
	newKey := map[string]any{"name": "k", "scopes": []string{"inference"}, "ip_whitelist": []string{"203.0.113.1"}, "totp_code": "12345"}
	for i := 0; i < maxFailsTOTP; i++ {
		if st, m, _ := c.do("POST", "/panel/api/keys", newKey); st != 400 {
			t.Fatal(i, st, m)
		}
	}
	newKey["totp_code"], _ = totpCode(secret, time.Now().Unix()/30)
	if st, m, _ := c.do("POST", "/panel/api/keys", newKey); st != 429 || m["code"] != "rate_limited" {
		t.Error("the limit must hold for the right code too", st, m)
	}
	app.clearFails(totpFailKey(uid))
	if st, m, _ := c.do("POST", "/panel/api/keys", newKey); st != 200 {
		t.Error(st, m)
	}
}

func TestLoginLimits(t *testing.T) {
	app := newTestApp(t)
	owner, _ := signIn(t, app, "alice", "user") // from 127.0.0.1
	login := func(remote, pw string) int {
		req := httptest.NewRequest("POST", "/panel/api/auth/login", strings.NewReader(`{"username":"alice","password":"`+pw+`"}`))
		req.RemoteAddr = remote
		req.Header.Set("X-OllamaDeck", "1")
		w := httptest.NewRecorder()
		owner.h.ServeHTTP(w, req)
		return w.Code
	}
	for i := 0; i < maxFailsIP; i++ { // one IPv6 line changing its address each time
		if st := login("[2001:db8:1:1::"+strconv.Itoa(i+1)+"]:5", "nope"); st != 401 {
			t.Fatal(i, st)
		}
	}
	if st := login("[2001:db8:1:1::ffff]:5", "nope"); st != 429 {
		t.Error("same /64 must share the limit", st)
	}
	for i := maxFailsIP; i < maxFailsAccount; i++ { // many addresses, one account
		if st := login("203.0.113."+strconv.Itoa(i+1)+":5", "nope"); st != 401 {
			t.Fatal(i, st)
		}
	}
	if st := login("198.51.100.1:5", "password1"); st != 429 {
		t.Error("account limit", st)
	}
	if st := login("127.0.0.1:5", "password1"); st != 200 {
		t.Error("an address the owner uses must keep working", st)
	}
}

func TestFailMemory(t *testing.T) {
	app := newTestApp(t)
	for i := 0; i < maxFailsIP; i++ {
		app.recordLoginFail("203.0.113.9")
	}
	if !app.loginBlocked("203.0.113.9") || app.loginBlocked("203.0.113.8") {
		t.Fatal("wrong address blocked")
	}
	v, _ := app.loginFail.Load("203.0.113.9")
	f := v.(*failInfo)
	f.last, f.until = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	app.recordLoginFail("203.0.113.9")
	if app.loginBlocked("203.0.113.9") {
		t.Error("old failures must be forgotten")
	}
}

func TestMailLinkAddress(t *testing.T) {
	app := newTestApp(t)
	base := func(host string) (string, bool) {
		r := httptest.NewRequest("POST", "/panel/api/auth/forgot", nil)
		r.Host = host
		return app.linkBase(r)
	}
	for _, h := range []string{"other.example", "other.example:9090", "localhost:80@other.example", "203.0.113.7:9090", ""} {
		if u, ok := base(h); ok {
			t.Errorf("%q gave %s", h, u)
		}
	}
	for h, want := range map[string]string{"localhost:9090": "http://localhost:9090", "127.0.0.1:9090": "http://127.0.0.1:9090", "[::1]:9090": "http://[::1]:9090"} {
		if u, ok := base(h); !ok || u != want {
			t.Errorf("%q gave %s, want %s", h, u, want)
		}
	}
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "manual", TunnelTokenEnc: "x", Hostname: "api.example.com", PanelHostname: "panel.example.com"})
	for _, h := range []string{"other.example", "panel.example.com", "api.example.com"} {
		if u, ok := base(h); !ok || u != "https://panel.example.com" {
			t.Errorf("%q gave %s", h, u)
		}
	}
	app.setSettingJSON("portal", PortalConfig{PublicURL: "https://shop.example.com/"})
	if u, _ := base("other.example"); u != "https://shop.example.com" {
		t.Error(u)
	}
}

func TestResetOfUnconfirmedAccount(t *testing.T) {
	app := newTestApp(t)
	c := newClient(t, app)
	add := func(name string, verified int) (int64, string) {
		id, err := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,signup_source) VALUES(?,?,'user',1,?,?,'email')`, name, hashPassword("password1"), name, verified)
		if err != nil {
			t.Fatal(err)
		}
		app.db.Insert(`INSERT INTO user_identities(user_id,provider,subject,email,created_at) VALUES(?,'google',?,'someone@else.example',1)`, id, name)
		_, key, _ := app.createKey(id, KeyInput{Name: "k", Scopes: []string{"inference"}})
		if st, m, _ := c.do("POST", "/panel/api/auth/reset", map[string]any{"token": app.newEmailToken(id, "reset", name, time.Hour), "password": "password2"}); st != 200 {
			t.Fatal(st, m)
		}
		return id, key
	}
	count := func(id int64) (n int) {
		app.db.QueryRow(`SELECT COUNT(*) FROM user_identities WHERE user_id=?`, id).Scan(&n)
		return
	}
	id, key := add("new@example.com", 0)
	if k, err := app.lookupKey(key); err != nil || k.RevokedAt == nil || count(id) != 0 {
		t.Error("nothing from before the confirmation may stay", err, count(id))
	}
	id, key = add("old@example.com", 1)
	if k, err := app.lookupKey(key); err != nil || k.RevokedAt != nil || count(id) != 1 {
		t.Error("a confirmed account keeps its keys and sign-in methods", err, count(id))
	}
	// a link sent to an address the account no longer uses
	tok := app.newEmailToken(id, "reset", "old@example.com", time.Hour)
	app.db.Exec(`UPDATE users SET email='newer@example.com' WHERE id=?`, id)
	if st, _, _ := c.do("POST", "/panel/api/auth/reset", map[string]any{"token": tok, "password": "password3"}); st != 400 {
		t.Error("old link", st)
	}
}

// System paths are only resolved here, never written or deleted.
func TestWritablePathFollowsLinks(t *testing.T) {
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(d, "real"), 0o755)
	os.Symlink("real", filepath.Join(d, "in"))
	os.Symlink("/", filepath.Join(d, "root"))
	os.Symlink("/proc", filepath.Join(d, "proc"))
	os.Symlink("/nowhere/x", filepath.Join(d, "dangling"))
	for p, want := range map[string]string{
		"in/new.txt": "real/new.txt",
		"in/a/b/c":   "real/a/b/c",
		"root":       "root", // the link itself may be removed
	} {
		if got, err := writablePath(d + "/" + p); err != nil || got != filepath.Join(d, want) {
			t.Errorf("%s: %s %v", p, got, err)
		}
	}
	for _, p := range []string{"root/etc", "root/usr", "root/proc/sys/x", "proc/x", "dangling/x", "real/../../../../../../../../etc"} {
		if got, err := writablePath(d + "/" + p); err == nil {
			t.Errorf("%s: allowed as %s", p, got)
		}
	}
	for _, p := range []string{"root", "proc", "dangling"} {
		if got, err := writableTarget(d + "/" + p); err == nil {
			t.Errorf("%s: allowed as %s", p, got)
		}
	}
	if got, err := writableTarget(d + "/in/f.txt"); err != nil || got != d+"/real/f.txt" {
		t.Error(got, err)
	}
}

func TestFileWriteInTempDir(t *testing.T) {
	d := t.TempDir()
	if _, err := sysopFsWrite(fsArgs{Path: d + "/f.txt"}, strings.NewReader("hi")); err != nil {
		t.Fatal(err)
	}
	if _, err := sysopFsWrite(fsArgs{Path: d + "/f.txt", Offset: 2}, strings.NewReader("!")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(d + "/f.txt"); string(b) != "hi!" {
		t.Errorf("%q", b)
	}
}

func TestSafeNames(t *testing.T) {
	for _, s := range []string{"../../x", "a/b", `a\b`, "..", "x\r\ny: z", strings.Repeat("a", 500)} {
		if n := safeName(s); strings.ContainsAny(n, "/\\\r\n ") || strings.HasPrefix(n, ".") || len(n) > 64 {
			t.Errorf("%q gave %q", s, n)
		}
	}
	if n := safeName("me@example.com"); n != "me@example.com" {
		t.Error(n)
	}
	if h := attachment("a\"b\r\n.log"); strings.ContainsAny(h, "\"\r\n") {
		t.Error(h)
	}
	if s := clip("ab\x00c\xff", 10); s != "abc" {
		t.Errorf("%q", s)
	}
	for u, ok := range map[string]bool{"root": true, "ubuntu": true, "a.b-c_1": true, `DOM\user`: true, "$(id)": false, "a b": false, "-o": false, `a"b`: false} {
		in := deviceIn{Host: "192.0.2.1", Username: u}
		if err := in.normalize(true); (err == nil) != ok {
			t.Errorf("%q: %v", u, err)
		}
	}
}

func TestTelegramErrorHidesAddress(t *testing.T) {
	app := newTestApp(t)
	t.Setenv("OLLAMADECK_TELEGRAM_API", "http://127.0.0.1:1")
	err := app.tgCall(t.Context(), "123:SECRET", "getMe", nil, nil, time.Second)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Error(err)
	}
}

func TestEmailFormat(t *testing.T) {
	for s, ok := range map[string]bool{"a@b.co": true, "first.last+tag@mail.example.com": true, "o'neil@example.com": true,
		"a@b": false, "a@b.co\r\nBcc: x@y.zz": false, "a@b.co,c@d.ee": false, "<a@b.co>": false, `"a b"@b.co`: false, "a@b@c.dd": false} {
		if reEmail.MatchString(s) != ok {
			t.Errorf("%q: want %v", s, ok)
		}
	}
}
