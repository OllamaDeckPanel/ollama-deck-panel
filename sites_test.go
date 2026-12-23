package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// siteClient is a browser on one host name.
type siteClient struct {
	h       http.Handler
	host    string
	cookies map[string]*http.Cookie
}

func (c *siteClient) do(method, path string, body any) (int, map[string]any, *http.Response) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	req.Host = c.host
	req.RemoteAddr = "127.0.0.1:1"
	req.Header.Set("X-OllamaDeck", "1")
	req.Header.Set("X-Forwarded-Proto", "https")
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	for _, ck := range w.Result().Cookies() {
		c.cookies[ck.Name] = ck
	}
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m, w.Result()
}

func sitesApp(t *testing.T) (*App, func(string) *siteClient) {
	app := newTestApp(t)
	h := app.panelHandler()
	now := time.Now().Unix()
	for _, u := range []struct{ name, role string }{{"boss", "admin"}, {"cust", "user"}} {
		if _, err := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified) VALUES(?,?,?,?,?,1)`, u.name, hashPassword("password1"), u.role, now, u.name+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	return app, func(host string) *siteClient {
		return &siteClient{h: h, host: host, cookies: map[string]*http.Cookie{}}
	}
}

func login(c *siteClient, user string) (int, map[string]any) {
	st, m, _ := c.do("POST", "/panel/api/auth/login", map[string]string{"username": user, "password": "password1"})
	return st, m
}

func want(t *testing.T, what string, got, exp int) {
	t.Helper()
	if got != exp {
		t.Fatalf("%s: got %d, want %d", what, got, exp)
	}
}

func TestSitesUnchangedUntilSet(t *testing.T) {
	_, on := sitesApp(t)
	for _, h := range []string{"anything.example.com", "10.0.0.5:9090", "localhost"} {
		for _, u := range []string{"boss", "cust"} {
			c := on(h)
			if st, m := login(c, u); st != 200 {
				t.Fatal(h, u, st, m)
			}
			st, _, _ := c.do("GET", "/panel/api/auth/me", nil)
			want(t, h+" me", st, 200)
		}
	}
	_, m, _ := on("x.example.com").do("GET", "/panel/api/setup/status", nil)
	if m["site"] != "all" {
		t.Fatal(m)
	}
}

func TestSitesSeparation(t *testing.T) {
	app, on := sitesApp(t)
	// signed in everywhere before the change
	boss, cust := on("panel.example.com"), on("panel.example.com")
	login(boss, "boss")
	login(cust, "cust")
	app.setSettingJSON("portal", PortalConfig{SignupEnabled: true, EmailSignup: true, TermsVersion: "1", PublicURL: "https://panel.example.com",
		Google: OAuthProviderConfig{Enabled: true, ClientID: "id", SecretEnc: "x"}})

	// the address in use cannot become the customer domain
	st, m, _ := boss.do("PUT", "/panel/api/admin/sites", map[string]any{"user_hosts": []string{"panel.example.com"}})
	if st != 400 || !strings.Contains(m["error"].(string), "锁在外面") {
		t.Fatal(st, m)
	}
	st, m, _ = boss.do("PUT", "/panel/api/admin/sites", map[string]any{"user_hosts": []string{"https://App.example.com/"}})
	if st != 200 {
		t.Fatal(st, m)
	}
	// and it was registered as admin domain, so the admin stays signed in
	st, m, _ = boss.do("GET", "/panel/api/admin/sites", nil)
	if st != 200 || m["split"] != true || m["admin_hosts"].([]any)[0] != "panel.example.com" || m["public_url"] != "https://app.example.com" {
		t.Fatal(st, m)
	}
	st, _, _ = cust.do("GET", "/panel/api/auth/me", nil)
	want(t, "customer session on the admin domain", st, 401)

	// customer domain
	c := on("app.example.com")
	st, m = login(c, "boss")
	if st != 401 || m["error"] != "用户名或密码错误" {
		t.Fatal("admin must not sign in on the customer domain", st, m)
	}
	var detail string
	app.db.QueryRow(`SELECT detail FROM audit_logs WHERE action='login_failed' ORDER BY id DESC LIMIT 1`).Scan(&detail)
	if !strings.Contains(detail, "用户端域名") {
		t.Fatal("audit log should say why:", detail)
	}
	if st, m = login(c, "cust"); st != 200 {
		t.Fatal(st, m)
	}
	st, _, _ = c.do("GET", "/panel/api/home", nil)
	want(t, "customer home", st, 200)
	// an admin session copied to the customer domain is worth nothing
	stolen := &siteClient{h: c.h, host: "app.example.com:443", cookies: boss.cookies}
	st, _, _ = stolen.do("GET", "/panel/api/auth/me", nil)
	want(t, "admin session on the customer domain", st, 401)
	_, m, _ = c.do("GET", "/panel/api/setup/status", nil)
	if m["site"] != "user" || strings.Contains(mustJSON(m), "panel.example.com") {
		t.Fatal("customer domain must not reveal the admin domain", m)
	}
	st, _, _ = c.do("GET", "/assets/admin/Settings.js", nil)
	want(t, "admin page code", st, 404)

	// admin domain and IP
	for _, h := range []string{"panel.example.com", "203.0.113.9:9090", "[2001:db8::1]:9090", "localhost:9090", "server"} {
		a := on(h)
		if st, m = login(a, "cust"); st != 403 || m["code"] != "use_user_site" || m["user_url"] != "https://app.example.com" {
			t.Fatal(h, st, m)
		}
		if st, m = login(a, "boss"); st != 200 {
			t.Fatal(h, st, m)
		}
		st, _, _ = a.do("GET", "/panel/api/users", nil)
		want(t, h+" users", st, 200)
		st, _, _ = a.do("POST", "/panel/api/auth/signup", map[string]any{})
		want(t, h+" signup", st, 404)
		st, _, _ = a.do("GET", "/panel/api/auth/oauth/google/start", nil)
		want(t, h+" oauth", st, 404)
	}
	_, m, _ = on("panel.example.com").do("GET", "/panel/api/portal", nil)
	if m["signup"] != false || len(m["providers"].([]any)) != 0 {
		t.Fatal(m)
	}

	// links and callbacks move to the customer domain although public_url still names the old one
	_, _, res := on("app.example.com").do("GET", "/panel/api/auth/oauth/google/start", nil)
	if loc := res.Header.Get("Location"); !strings.Contains(loc, "redirect_uri=https%3A%2F%2Fapp.example.com%2Fpanel") {
		t.Fatal(loc)
	}

	// unknown names are refused, except for signed payment callbacks and the way back from them
	u := on("other.example.com")
	st, _, _ = u.do("GET", "/", nil)
	want(t, "unknown host", st, 421)
	st, _, _ = u.do("POST", "/panel/api/auth/login", map[string]string{"username": "boss", "password": "password1"})
	want(t, "unknown host login", st, 421)
	for _, h := range []string{"other.example.com", "panel.example.com", "app.example.com"} {
		st, _, _ = on(h).do("POST", "/panel/api/billing/stripe/webhook", map[string]any{})
		if st == 421 || st == 401 {
			t.Fatal("webhook must reach its handler on", h, st)
		}
		_, _, res = on(h).do("GET", "/panel/api/billing/return/NONE", nil)
		if loc := res.Header.Get("Location"); loc != "https://app.example.com/#/billing" {
			t.Fatal(h, loc)
		}
	}

	// recovery from the command line (another process: only the database changes)
	app.db.Exec(`UPDATE settings SET value='{"off":true,"user_hosts":["app.example.com"]}' WHERE key='sites'`)
	time.Sleep(siteCacheTTL + 50*time.Millisecond)
	st, _ = login(on("app.example.com"), "boss")
	want(t, "after reset-sites", st, 200)
}

// Every route registered for admins must be absent on the customer domain, whoever is signed in.
func TestSitesNoAdminRouteOnUserDomain(t *testing.T) {
	app, on := sitesApp(t)
	app.setSettingJSON("sites", SiteConfig{UserHosts: []string{"app.example.com"}})
	c, anon := on("app.example.com"), on("app.example.com")
	login(c, "cust")
	n := 0
	re := regexp.MustCompile(`api\("([A-Z]+) (/panel/api/[^"]+)", "admin"`)
	for _, src := range adminRouteSources(t) {
		for _, m := range re.FindAllStringSubmatch(src, -1) {
			path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(m[2], "1")
			for _, x := range []*siteClient{c, anon} {
				st, body, _ := x.do(m[1], path, map[string]any{})
				if st != 404 || body["error"] != "接口不存在" {
					t.Errorf("%s %s: %d %v", m[1], path, st, body)
				}
			}
			n++
		}
	}
	if n < 100 {
		t.Fatal("found only", n, "admin routes")
	}
	st, _, _ := anon.do("POST", "/panel/api/setup", map[string]any{})
	want(t, "setup", st, 404)
}

func TestSitesPasswordReset(t *testing.T) {
	app, on := sitesApp(t)
	app.setSettingJSON("sites", SiteConfig{UserHosts: []string{"app.example.com"}, AdminHosts: []string{"panel.example.com"}})
	app.setSettingJSON("portal", PortalConfig{TermsVersion: "1", SMTP: SMTPConfig{Host: "127.0.0.1", Port: 1, From: "a@example.com"}})
	count := func() (n int) {
		app.db.QueryRow(`SELECT COUNT(*) FROM email_tokens`).Scan(&n)
		return
	}
	st, _, _ := on("app.example.com").do("POST", "/panel/api/auth/forgot", map[string]string{"email": "boss@example.com"})
	want(t, "same answer", st, 200)
	if count() != 0 {
		t.Fatal("the customer domain must not start an admin's reset")
	}
	// a forged Host never ends up in an admin's reset link
	for host, want := range map[string]string{"6.6.6.6": "https://panel.example.com", "panel.example.com:8443": "https://panel.example.com"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = host
		if got := app.adminBase(r); got != want {
			t.Fatal(host, got)
		}
	}
	app.setSettingJSON("sites", SiteConfig{UserHosts: []string{"app.example.com"}})
	st, _, _ = on("6.6.6.6").do("POST", "/panel/api/auth/forgot", map[string]string{"email": "boss@example.com"})
	want(t, "no admin domain", st, 200)
	if count() != 0 {
		t.Fatal("no reset link without a registered admin domain")
	}
	app.setSettingJSON("sites", SiteConfig{UserHosts: []string{"app.example.com"}, AdminHosts: []string{"panel.example.com"}})
	var id int64
	app.db.QueryRow(`SELECT id FROM users WHERE username='boss'`).Scan(&id)
	tok := app.newEmailToken(id, "reset", "boss@example.com", time.Hour)
	in := map[string]string{"token": tok, "password": "newpassword"}
	st, _, _ = on("app.example.com").do("POST", "/panel/api/auth/reset", in)
	want(t, "admin reset on the customer domain", st, 400)
	st, _, _ = on("panel.example.com").do("POST", "/panel/api/auth/reset", in)
	want(t, "admin reset on the admin domain", st, 200)
}

func TestSitesDirectDomainsAndTunnel(t *testing.T) {
	app, on := sitesApp(t)
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "manual", Hostname: "ai.example.com", PanelHostname: "panel.example.com", TunnelTokenEnc: "x"})
	boss := on("panel.example.com")
	login(boss, "boss")
	bind := func(site, h string) (int, map[string]any) {
		st, m, _ := boss.do("POST", "/panel/api/tunnel/panel-host", map[string]any{"site": site, "subdomain": h})
		return st, m
	}
	for _, h := range []string{"panel.example.com", "ai.example.com"} {
		if st, m := bind("user", h); st != 400 {
			t.Fatal(h, st, m)
		}
	}
	if st, m := bind("user", "app.example.com"); st != 200 || m["hostname"] != "app.example.com" {
		t.Fatal(st, m)
	}
	if st, m := bind("admin", "app.example.com"); st != 400 {
		t.Fatal("admin must not take the customer domain", st, m)
	}
	st, _ := login(on("app.example.com"), "boss")
	want(t, "admin on tunnel customer domain", st, 401)
	c, _ := app.tunnel.config()
	if ing := mustJSON(app.tunnel.ingressFor(c.Hostname, c.PanelHostname, c.UserHostname)); !strings.Contains(ing, `"hostname":"app.example.com"`) {
		t.Fatal(ing)
	}
	if !strings.HasSuffix(app.tunnel.wantedService(c, "app.example.com"), localPanelAddr(app.cfg.PanelAddr)) {
		t.Fatal("customer host must point at the panel port")
	}
	// 域名直连 entry switched from panel to customers, with its own port in the links
	app.setSetting("direct_https_addr", "127.0.0.1:0")
	app.setSetting("direct_http_addr", "off")
	app.db.Exec(`INSERT INTO domains(host,target,cert_mode,cert_pem,key_enc,expires_at,created_at) VALUES('shop.example.com','panel','acme','','',0,1)`)
	app.invalidateSites()
	t.Cleanup(app.direct.stop)
	st, _ = login(on("shop.example.com"), "boss")
	want(t, "panel target", st, 200)
	st, m, _ := boss.do("PUT", "/panel/api/domains/1", map[string]string{"target": "user"})
	if st != 200 {
		t.Fatal(st, m)
	}
	st, _ = login(on("shop.example.com"), "boss")
	want(t, "customer target", st, 401)
}

func adminRouteSources(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

// A backup brings its own domains with it. Restoring one on another server must not shut the admin
// out, and the admin is told when the separation changed.
func TestSitesAfterRestore(t *testing.T) {
	app, at := sitesApp(t)
	sec, _ := app.encrypt("sk")
	pass, _ := app.encrypt("correct horse battery")
	app.setSettingJSON("backup", BackupSettings{Endpoint: memS3(t), Bucket: "bkt", Region: "auto", AccessKey: "ak", SecretEnc: sec, PassEnc: pass, Prefix: "odk/"})
	split := SiteConfig{AdminHosts: []string{"panel.old.example"}, UserHosts: []string{"app.old.example"}}
	set := func(sc SiteConfig) {
		app.setSettingJSON("sites", sc)
		app.invalidateSites()
	}
	admin := func(host string) *siteClient {
		c := at(host)
		st, _ := login(c, "boss")
		want(t, "login on "+host, st, 200)
		app.db.Exec(`UPDATE sessions SET totp_at=?`, time.Now().Unix())
		return c
	}
	backup := func(c *siteClient) any {
		time.Sleep(1100 * time.Millisecond) // backup names have a resolution of one second
		st, m, _ := c.do("POST", "/panel/api/backup/run", nil)
		want(t, "backup", st, 200)
		time.Sleep(1100 * time.Millisecond)
		return m["key"]
	}
	restore := func(c *siteClient, key any, note string) {
		t.Helper()
		st, m, _ := c.do("POST", "/panel/api/backup/restore", map[string]any{"key": key, "confirm": "RESTORE"})
		want(t, "restore", st, 200)
		if b, _ := json.Marshal(m["notes"]); !strings.Contains(string(b), note) {
			t.Fatalf("notes %s, want %q", b, note)
		}
	}
	plain := backup(admin("panel.new.example"))
	set(split)
	separated := backup(admin("panel.old.example"))

	// new server, reached by a name the backup does not know
	set(SiteConfig{})
	restore(admin("panel.new.example"), separated, "已按备份分离")
	admin("panel.new.example")
	admin("panel.old.example")
	st, _ := login(at("app.old.example"), "boss")
	want(t, "admin on the customer domain", st, 401)

	// the name in use is a customer domain in the backup
	set(SiteConfig{})
	restore(admin("app.old.example"), separated, "是用户端域名")
	admin("192.0.2.1")

	// a backup from before the separation
	restore(admin("panel.old.example"), plain, "所有域名都能打开后台")
}
