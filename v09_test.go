package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	// package-level caches outlive an App; keep tests independent
	resetCaches := func() {
		commercialCache.reset()
		planCache.Lock()
		planCache.m = map[int64]planVerdict{}
		planCache.Unlock()
		rateHits.Lock()
		rateHits.m = map[string][]time.Time{}
		rateHits.Unlock()
	}
	resetCaches()
	t.Cleanup(resetCaches)
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// client keeps cookies across calls to the panel handler.
type tclient struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]*http.Cookie
	ip      string
	country string
}

func (c *tclient) do(method, path string, body any) (int, map[string]any, *http.Response) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-OllamaDeck", "1")
	if c.country != "" {
		req.Header.Set("CF-IPCountry", c.country)
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	res := w.Result()
	for _, ck := range res.Cookies() {
		if ck.MaxAge < 0 {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck
		}
	}
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	return res.StatusCode, m, res
}

func newClient(t *testing.T, app *App) *tclient {
	return &tclient{t: t, h: app.panelHandler(), cookies: map[string]*http.Cookie{}}
}

func TestSignupVerifyLoginFlow(t *testing.T) {
	app := newTestApp(t)
	c := newClient(t, app)
	signup := map[string]any{"email": "Dev@Example.com", "password": "password1", "country": "JP", "accept": true, "locale": "ja"}
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", signup); st != 403 || m["code"] != "signup_closed" {
		t.Fatal(st, m)
	}
	pid, _ := app.db.Insert(`INSERT INTO products(name,token_quota,monthly_quota,valid_days,price_usd,enabled,sort,created_at) VALUES('trial',1000,0,30,0,1,0,1)`)
	// SMTP on a closed port: the mail fails but sign-up still works
	app.setSettingJSON("portal", PortalConfig{SignupEnabled: true, EmailSignup: true, TermsVersion: "1", BlockedCountries: defaultBlockedCountries,
		TrialProductID: pid, SMTP: SMTPConfig{Host: "127.0.0.1", Port: 1, From: "noreply@example.com"}})
	bad := map[string]any{"email": "x@example.com", "password": "password1", "country": "CN", "accept": true}
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", bad); st != 403 || m["code"] != "region_blocked" {
		t.Fatal("mainland China must be refused", st, m)
	}
	c.country = "CN" // declared JP but connecting from CN through Cloudflare
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", signup); st != 403 || m["code"] != "region_blocked" {
		t.Fatal(st, m)
	}
	c.country = "JP"
	noTerms := map[string]any{"email": "y@example.com", "password": "password1", "country": "JP"}
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", noTerms); st != 400 || m["code"] != "need_terms" {
		t.Fatal(st, m)
	}
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", signup); st != 200 {
		t.Fatal(st, m)
	}
	if st, m, _ := c.do("POST", "/panel/api/auth/signup", signup); st != 409 {
		t.Fatal("duplicate", st, m)
	}
	var uid int64
	app.db.QueryRow(`SELECT id FROM users WHERE email='dev@example.com'`).Scan(&uid)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errEmailUnverified {
		t.Fatal("unverified customers must not call models:", err)
	}
	_, acct, _ := c.do("GET", "/panel/api/account", nil)
	if acct["email_verified"] != false || acct["needs_onboarding"] != false || acct["gate"] == "" {
		t.Fatal(acct)
	}
	tok := app.newEmailToken(uid, "verify", "dev@example.com", time.Hour)
	if st, m, _ := c.do("POST", "/panel/api/auth/verify", map[string]string{"token": tok}); st != 200 {
		t.Fatal(st, m)
	}
	if st, _, _ := c.do("POST", "/panel/api/auth/verify", map[string]string{"token": tok}); st != 400 {
		t.Fatal("token must be single use")
	}
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != nil {
		t.Fatal("verified with trial plan should be allowed:", err)
	}
	if p := app.currentPlan(uid); p == nil || p.ProductName != "trial" {
		t.Fatal("trial not granted", p)
	}
	// login by email, case-insensitive
	c2 := newClient(t, app)
	if st, m, _ := c2.do("POST", "/panel/api/auth/login", map[string]string{"username": "DEV@example.com", "password": "password1"}); st != 200 {
		t.Fatal(st, m)
	}
	// reset password through a token; old sessions are dropped
	rt := app.newEmailToken(uid, "reset", "dev@example.com", time.Hour)
	if st, m, _ := c2.do("POST", "/panel/api/auth/reset", map[string]string{"token": rt, "password": "newpassword"}); st != 200 {
		t.Fatal(st, m)
	}
	if st, _, _ := c2.do("GET", "/panel/api/account", nil); st != 401 {
		t.Fatal("sessions should be revoked after reset", st)
	}
	// data export and deletion
	if st, m, _ := c2.do("POST", "/panel/api/auth/login", map[string]string{"username": "dev@example.com", "password": "newpassword"}); st != 200 {
		t.Fatal(st, m)
	}
	if st, m, _ := c2.do("GET", "/panel/api/account/export", nil); st != 200 || m["account"] == nil {
		t.Fatal(st, m)
	}
	if st, _, _ := c2.do("POST", "/panel/api/account/delete", map[string]string{"confirm": "nope"}); st != 400 {
		t.Fatal(st)
	}
	if st, m, _ := c2.do("POST", "/panel/api/account/delete", map[string]string{"confirm": "dev@example.com"}); st != 200 {
		t.Fatal(st, m)
	}
	var n int
	app.db.QueryRow(`SELECT COUNT(*) FROM users WHERE id=?`, uid).Scan(&n)
	if n != 0 {
		t.Fatal("user not deleted")
	}
}

func TestOAuthFlow(t *testing.T) {
	sub := "g-123"
	email := "alice@example.com"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/token":
			if r.Form.Get("code") != "good" || r.Form.Get("code_verifier") == "" {
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"access_token": "at"})
		case "/info":
			json.NewEncoder(w).Encode(map[string]any{"sub": sub, "email": email, "email_verified": true, "name": "Alice"})
		}
	}))
	defer srv.Close()
	old := oauthEndpoints["google"]
	oauthEndpoints["google"] = struct{ Auth, Token, Info, Emails, Verify, Scope string }{Auth: srv.URL + "/auth", Token: srv.URL + "/token", Info: srv.URL + "/info", Scope: "openid"}
	defer func() { oauthEndpoints["google"] = old }()

	app := newTestApp(t)
	sec, _ := app.encrypt("secret")
	app.setSettingJSON("portal", PortalConfig{SignupEnabled: true, TermsVersion: "1", BlockedCountries: defaultBlockedCountries,
		Google: OAuthProviderConfig{Enabled: true, ClientID: "cid", SecretEnc: sec}})
	c := newClient(t, app)
	login := func(code string) (int, string) {
		st, _, res := c.do("GET", "/panel/api/auth/oauth/google/start", nil)
		if st != 302 {
			t.Fatal("start", st)
		}
		u, _ := url.Parse(res.Header.Get("Location"))
		if u.Query().Get("code_challenge") == "" || u.Query().Get("client_id") != "cid" {
			t.Fatal(u)
		}
		st, _, res = c.do("GET", "/panel/api/auth/oauth/google/callback?code="+code+"&state="+url.QueryEscape(u.Query().Get("state")), nil)
		return st, res.Header.Get("Location")
	}
	// forged state is refused
	if st, _, res := c.do("GET", "/panel/api/auth/oauth/google/callback?code=good&state=x", nil); st != 302 || !strings.Contains(res.Header.Get("Location"), "oauth_error=state") {
		t.Fatal(st)
	}
	if st, loc := login("good"); st != 200 || loc != "" {
		t.Fatal("expected the HTML hop page", st, loc)
	}
	_, acct, _ := c.do("GET", "/panel/api/account", nil)
	if acct["email"] != email || acct["email_verified"] != true || acct["needs_onboarding"] != true {
		t.Fatal(acct)
	}
	if st, m, _ := c.do("POST", "/panel/api/account/onboard", map[string]any{"country": "CN", "accept": true}); st != 403 || m["code"] != "region_blocked" {
		t.Fatal(st, m)
	}
	if st, m, _ := c.do("POST", "/panel/api/account/onboard", map[string]any{"country": "JP", "accept": true}); st != 200 {
		t.Fatal(st, m)
	}
	// a second login finds the same user
	var n int
	login("good")
	app.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	if n != 1 {
		t.Fatal("duplicate user", n)
	}
	// an unverified local account with the same email is not taken over
	sub, email = "g-456", "bob@example.com"
	app.db.Exec(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,signup_source) VALUES('bob@example.com','x','user',1,'bob@example.com',0,'email')`)
	c.cookies = map[string]*http.Cookie{}
	if st, loc := login("good"); st != 302 || !strings.Contains(loc, "email_exists") {
		t.Fatal(st, loc)
	}
	// once verified, the identity is linked to it
	app.db.Exec(`UPDATE users SET email_verified=1 WHERE email='bob@example.com'`)
	login("good")
	app.db.QueryRow(`SELECT COUNT(*) FROM user_identities i JOIN users u ON u.id=i.user_id WHERE u.email='bob@example.com'`).Scan(&n)
	if n != 1 {
		t.Fatal("not linked")
	}
	// the only login method can't be removed
	sub, email = "g-789", "carol@example.com"
	c.cookies = map[string]*http.Cookie{}
	login("good")
	if st, m, _ := c.do("DELETE", "/panel/api/account/identities/google", nil); st != 400 || m["code"] != "last_login" {
		t.Fatal(st, m)
	}
}

func TestStripeWebhook(t *testing.T) {
	app := newTestApp(t)
	whsec := "whsec_test"
	enc, _ := app.encrypt(whsec)
	app.setSettingJSON("portal", PortalConfig{TermsVersion: "1", Stripe: StripeConfig{Enabled: true, WebhookSecretEnc: enc}})
	uid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('d','x','user',1)`)
	pid, _ := app.db.Insert(`INSERT INTO products(name,token_quota,monthly_quota,valid_days,price_usd,enabled,sort,created_at) VALUES('100M',100000000,0,90,49.5,1,0,1)`)
	oid, _ := app.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,provider_ref,created_at) VALUES(?,?,?,?,?,'pending','cs_1',1)`, uid, "d", pid, "100M", 49.5)
	body := fmt.Sprintf(`{"id":"evt_1","type":"checkout.session.completed","data":{"object":{"id":"cs_1","payment_status":"paid","client_reference_id":"%d","amount_total":4950,"currency":"usd"}}}`, oid)
	send := func(sig string) int {
		req := httptest.NewRequest("POST", "/panel/api/billing/stripe/webhook", strings.NewReader(body))
		req.Header.Set("Stripe-Signature", sig)
		w := httptest.NewRecorder()
		app.panelHandler().ServeHTTP(w, req)
		return w.Code
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(whsec))
	m.Write([]byte(ts + "." + body))
	good := "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
	if send("t="+ts+",v1=00") != 400 {
		t.Fatal("bad signature accepted")
	}
	if send(good) != 200 || send(good) != 200 {
		t.Fatal("webhook failed")
	}
	var n int
	app.db.QueryRow(`SELECT COUNT(*) FROM user_plans WHERE user_id=?`, uid).Scan(&n)
	p := app.currentPlan(uid)
	if n != 1 || p == nil || p.TokenQuota != 100000000 || p.ExpiresAt-time.Now().Unix() > 90*86400+5 {
		t.Fatal("plan", n, p)
	}
	// a second purchase tops up without stretching validity beyond the product's days
	oid2, _ := app.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,provider_ref,created_at) VALUES(?,?,?,?,?,'pending','cs_2',1)`, uid, "d", pid, "100M", 49.5)
	if err := app.fulfilOrder(oid2, "cs_2", 4950, "usd"); err != nil {
		t.Fatal(err)
	}
	p = app.currentPlan(uid)
	if p.TokenQuota != 200000000 || p.ExpiresAt-time.Now().Unix() > 90*86400+5 {
		t.Fatal("top-up", p)
	}
	if err := app.fulfilOrder(oid2, "cs_2", 1, "usd"); err != nil {
		t.Fatal("already-paid orders are a no-op", err)
	}
	oid3, _ := app.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,provider_ref,created_at) VALUES(?,?,?,?,?,'pending','cs_3',1)`, uid, "d", pid, "100M", 49.5)
	if app.fulfilOrder(oid3, "cs_3", 100, "usd") == nil {
		t.Fatal("amount mismatch must fail")
	}
	if purchasable(Product{Enabled: true, Price: 1, ValidDays: 181}) || purchasable(Product{Enabled: true, Price: 1, ValidDays: 0}) {
		t.Fatal("products over 180 days or without expiry must not be sold online")
	}
}

func TestPostpaidAndCommercialModels(t *testing.T) {
	app := newTestApp(t)
	app.setSettingJSON("portal", PortalConfig{TermsVersion: "1", PostpaidPrice: 2, CommercialOnly: true})
	uid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,signup_source,terms_at,country) VALUES('e','x','user',1,'e@x.io',1,'email',1,'JP')`)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPlanNone {
		t.Fatal("customers without plan must be refused even when not enforced:", err)
	}
	now := time.Now().Unix()
	app.db.Exec(`INSERT INTO billing_accounts(user_id,company,country,status,credit_limit_usd,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, uid, "ACME", "JP", "approved", 1.0, now, now)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != nil {
		t.Fatal("approved postpaid should be allowed:", err)
	}
	app.db.Exec(`INSERT INTO usage_user_daily(date,user_id,source,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,?,?,?,?)`, time.Now().Format("2006-01-02"), uid, "web", "m", 1, 400000, 100000)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPostpaidLimit {
		t.Fatal("$1 used of $1 limit:", err)
	}
	app.db.Exec(`UPDATE billing_accounts SET status='suspended'`)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPostpaidSuspended {
		t.Fatal(err)
	}

	for _, c := range []struct {
		p, m string
		ok   bool
	}{{"qwen3", "qwen3:8b", true}, {"qwen3", "qwen3", true}, {"qwen3", "qwen3-coder:30b", false}, {"qwen2.5:7b", "qwen2.5:7b", true},
		{"qwen2.5:7b", "qwen2.5:72b", false}, {"hf.co/org/*", "hf.co/org/model:q4", true}, {"llama3", "llama3.1", false}} {
		if licenseMatch(c.p, c.m) != c.ok {
			t.Fatal(c)
		}
	}
	app.db.Exec(`INSERT INTO model_licenses(pattern,license,commercial_ok,created_at) VALUES('qwen3','Apache-2.0',1,1),('llama3.1','Llama',0,1)`)
	commercialCache.reset()
	admin, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('root','x','admin',1)`)
	if !app.commercialAllowed(uid, "qwen3:8b") || app.commercialAllowed(uid, "llama3.1:8b") || app.commercialAllowed(uid, "mystery") {
		t.Fatal("whitelist")
	}
	if !app.commercialAllowed(admin, "mystery") {
		t.Fatal("admins are not limited")
	}
}

// Each outside service turns on by itself, only once it is enabled and complete; a half-configured one stays hidden.
func TestIntegrationsOnDemand(t *testing.T) {
	app := newTestApp(t)
	c := newClient(t, app)
	sec, _ := app.encrypt("s")
	pub := func() map[string]any { _, m, _ := c.do("GET", "/panel/api/portal", nil); return m }
	app.setSettingJSON("portal", PortalConfig{SignupEnabled: true, EmailSignup: true, TermsVersion: "1",
		Google: OAuthProviderConfig{Enabled: true, ClientID: "g", SecretEnc: sec},
		LINE:   OAuthProviderConfig{Enabled: true, ClientID: "l"},                  // no secret yet
		GitHub: OAuthProviderConfig{Enabled: false, ClientID: "h", SecretEnc: sec}, // complete but off
		Stripe: StripeConfig{Enabled: true, SecretEnc: sec}})                       // no webhook secret
	m := pub()
	if ps := fmt.Sprint(m["providers"]); ps != "[google]" {
		t.Fatal("only the complete, enabled provider should show:", ps)
	}
	if m["mail"] != false || m["email_signup"] != false {
		t.Fatal("no SMTP: forgot-password and email sign-up must be off", m)
	}
	if app.portal().stripeReady() {
		t.Fatal("Stripe without a webhook secret must stay off")
	}
	if st, m, _ := c.do("POST", "/panel/api/auth/forgot", map[string]any{"email": "a@example.com"}); st == 200 {
		t.Fatal("forgot must refuse without SMTP", m)
	}
	cfg := app.portal()
	cfg.SMTP = SMTPConfig{Host: "127.0.0.1", Port: 1, From: "noreply@example.com"}
	cfg.Stripe.WebhookSecretEnc = sec
	app.setSettingJSON("portal", cfg)
	m = pub()
	if m["mail"] != true || m["email_signup"] != true || !app.portal().stripeReady() {
		t.Fatal("complete SMTP / Stripe should switch on", m)
	}
	if ps := fmt.Sprint(m["providers"]); ps != "[google]" {
		t.Fatal(ps)
	}
}
