// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Self-service customer portal: sign-up with email (verified by mail), password reset,
// account settings, terms acceptance, country restrictions and the public legal pages.
// Everything here is off until an admin turns sign-up on in 商用设置.

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type OAuthProviderConfig struct {
	Enabled   bool   `json:"enabled"`
	ClientID  string `json:"client_id"`
	SecretEnc string `json:"secret_enc,omitempty"`
}

type SMTPConfig struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	PassEnc string `json:"pass_enc,omitempty"`
	From    string `json:"from"`
}

type StripeConfig struct {
	Enabled          bool   `json:"enabled"`
	SecretEnc        string `json:"secret_enc,omitempty"`
	WebhookSecretEnc string `json:"webhook_secret_enc,omitempty"`
	Currency         string `json:"currency"` // what customers are charged in; "" = the base currency
}

type PortalConfig struct {
	SignupEnabled    bool                `json:"signup_enabled"`
	EmailSignup      bool                `json:"email_signup"`
	PublicURL        string              `json:"public_url"`        // https://example.com, used in mails and OAuth redirects
	BlockedCountries []string            `json:"blocked_countries"` // ISO 3166-1 alpha-2
	TermsVersion     string              `json:"terms_version"`
	TrialProductID   int64               `json:"trial_product_id"`  // granted once the email is verified; 0 = none
	TrialTokens      int64               `json:"trial_tokens"`      // or a plain token amount for new users (wins over the product)
	TrialDays        int                 `json:"trial_days"`        // validity of trial_tokens, 1–180
	TrialAdminUsers  bool                `json:"trial_admin_users"` // also for users an admin creates
	CommercialOnly   bool                `json:"commercial_only"`   // customers only see/call models marked commercial_ok
	PostpaidPrice    float64             `json:"postpaid_price"`    // default price per 1M tokens for approved B2B accounts
	PostpaidCurrency string              `json:"postpaid_currency"`
	Google           OAuthProviderConfig `json:"google"`
	GitHub           OAuthProviderConfig `json:"github"`
	LINE             OAuthProviderConfig `json:"line"`
	SMTP             SMTPConfig          `json:"smtp"`
	Stripe           StripeConfig        `json:"stripe"`
	AutoBuy          bool                `json:"auto_buy"` // customers may turn on automatic purchase
}

// defaults: mainland China is not served for now; the rest are comprehensively sanctioned.
var defaultBlockedCountries = []string{"CN", "CU", "IR", "KP", "SY"}

// maxPrepaidDays keeps prepaid credits outside Japan's Payment Services Act
// (自家型前払式支払手段 rules do not apply to instruments valid for 6 months or less).
const maxPrepaidDays = 180

func (a *App) portal() PortalConfig {
	c := PortalConfig{BlockedCountries: defaultBlockedCountries, TermsVersion: "1", EmailSignup: true}
	a.getSettingJSON("portal", &c)
	if c.BlockedCountries == nil {
		c.BlockedCountries = []string{}
	}
	if c.PostpaidCurrency == "" {
		c.PostpaidCurrency = "USD"
	}
	if m, err := a.sites(); err == nil { // customers' links and callbacks never point at the admin domain
		c.PublicURL = m.customerURL(c.PublicURL)
	}
	return c
}

func (c PortalConfig) countryBlocked(cc string) bool {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	return cc != "" && slices.Contains(c.BlockedCountries, cc)
}

func (c PortalConfig) provider(name string) *OAuthProviderConfig {
	switch name {
	case "google":
		return &c.Google
	case "github":
		return &c.GitHub
	case "line":
		return &c.LINE
	}
	return nil
}

func (c PortalConfig) mailReady() bool { return c.SMTP.Host != "" && c.SMTP.From != "" }

// stripeReady needs the webhook secret too: without it a paid order could never be credited.
func (c PortalConfig) stripeReady() bool {
	return c.Stripe.Enabled && c.Stripe.SecretEnc != "" && c.Stripe.WebhookSecretEnc != ""
}

// baseURL is where links in mails and OAuth redirects point to.
func (a *App) baseURL(r *http.Request) string {
	if u := strings.TrimRight(strings.TrimSpace(a.portal().PublicURL), "/"); u != "" {
		return u
	}
	return requestBase(r)
}

// requestCountry is the visitor's country as Cloudflare reports it (only when the request
// really came through Cloudflare or the local tunnel).
func requestCountry(r *http.Request) string {
	remote, _ := parseIP(r.RemoteAddr)
	if !trustCFHeader(r, remote) {
		return ""
	}
	cc := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(cc) != 2 || cc == "XX" || cc == "T1" {
		return ""
	}
	return cc
}

// ---------- small sliding-window rate limiter ----------

var rateHits = struct {
	sync.Mutex
	m map[string][]time.Time
}{m: map[string][]time.Time{}}

// rateOK records a hit for key and reports whether it is within max hits per window.
func rateOK(key string, max int, window time.Duration) bool {
	rateHits.Lock()
	defer rateHits.Unlock()
	now := time.Now()
	list := rateHits.m[key][:0]
	for _, t := range rateHits.m[key] {
		if now.Sub(t) < window {
			list = append(list, t)
		}
	}
	if len(list) >= max {
		rateHits.m[key] = list
		return false
	}
	rateHits.m[key] = append(list, now)
	if len(rateHits.m) > 50000 { // drop what has not been used lately, keep the active limits
		for k, l := range rateHits.m {
			if len(l) == 0 || now.Sub(l[len(l)-1]) > time.Hour {
				delete(rateHits.m, k)
			}
		}
	}
	return true
}

// codedErr: user-facing errors carry a code the frontend translates; msg is the Chinese fallback.
func writeCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

var reEmail = regexp.MustCompile(`^[^\s@<>()\[\]\\,;:"\x00-\x1f\x7f]+@[^\s@<>()\[\]\\,;:"\x00-\x1f\x7f]+\.[^\s@<>()\[\]\\,;:"\x00-\x1f\x7f]+$`)

func normEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

var supportedLocales = []string{"ja", "en", "zh-CN", "zh-TW", "ko"}

func normLocale(s string) string {
	for _, l := range supportedLocales {
		if strings.EqualFold(s, l) {
			return l
		}
	}
	return ""
}

// ---------- account gate (checked with the plan before every model call) ----------

var (
	errEmailUnverified = errors.New("请先验证邮箱后再调用模型")
	errTermsNeeded     = errors.New("请先在网页上同意服务条款")
)

// accountGate: self-registered customers must verify their email and accept the terms.
func (a *App) accountGate(uid int64) error {
	var src string
	var verified, termsAt int64
	if a.db.QueryRow(`SELECT signup_source,email_verified,terms_at FROM users WHERE id=?`, uid).Scan(&src, &verified, &termsAt) != nil || src == "" {
		return nil
	}
	if termsAt == 0 {
		return errTermsNeeded
	}
	if src == "email" && verified == 0 {
		return errEmailUnverified
	}
	return nil
}

func (a *App) isCustomer(uid int64) bool {
	var src string
	a.db.QueryRow(`SELECT signup_source FROM users WHERE id=?`, uid).Scan(&src)
	return src != ""
}

// ---------- public: portal config ----------

func (a *App) hPortalPublic(w http.ResponseWriter, r *http.Request) {
	c := a.portal()
	providers := []string{}
	for _, p := range []string{"google", "github", "line"} {
		if pc := c.provider(p); pc.Enabled && pc.ClientID != "" && pc.SecretEnc != "" {
			providers = append(providers, p)
		}
	}
	if siteOf(r) == siteAdmin { // customers sign up and sign in on their own domain
		c.SignupEnabled, providers = false, []string{}
	}
	legal := map[string]bool{}
	var texts map[string]map[string]string
	a.getSettingJSON("legal", &texts)
	for k, v := range texts {
		if strings.HasPrefix(k, "_") {
			continue
		}
		for _, t := range v {
			if strings.TrimSpace(t) != "" {
				legal[k] = true
			}
		}
	}
	writeJSON(w, 200, map[string]any{
		"signup":       c.SignupEnabled,
		"email_signup": c.SignupEnabled && c.EmailSignup && c.mailReady(),
		"mail":         c.mailReady(),
		"providers":    providers,
		"legal":        legal,
		"country":      requestCountry(r),
		"blocked":      c.BlockedCountries,
		"terms":        c.TermsVersion,
	})
}

// ---------- public: sign-up, verify, forgot, reset ----------

func (a *App) hSignup(w http.ResponseWriter, r *http.Request) {
	c := a.portal()
	ip := panelIP(r)
	if !c.SignupEnabled || !c.EmailSignup || !c.mailReady() {
		writeCode(w, 403, "signup_closed", "暂未开放注册")
		return
	}
	if !rateOK("signup:"+ip, 5, time.Hour) {
		writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
		return
	}
	var in struct {
		Email     string `json:"email"`
		Password  string `json:"password"`
		Name      string `json:"name"`
		Country   string `json:"country"`
		Locale    string `json:"locale"`
		Accept    bool   `json:"accept"`
		Marketing bool   `json:"marketing"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Email = normEmail(in.Email)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	switch {
	case !reEmail.MatchString(in.Email) || len(in.Email) > 200:
		writeCode(w, 400, "bad_email", "邮箱格式不正确")
		return
	case len(in.Password) < 8 || len(in.Password) > 200:
		writeCode(w, 400, "weak_password", "密码至少 8 位")
		return
	case len(in.Country) != 2:
		writeCode(w, 400, "need_country", "请选择国家或地区")
		return
	case !in.Accept:
		writeCode(w, 400, "need_terms", "请先同意服务条款和隐私政策")
		return
	}
	if c.countryBlocked(in.Country) || c.countryBlocked(requestCountry(r)) {
		writeCode(w, 403, "region_blocked", "很抱歉，本服务暂不向你所在的国家或地区提供")
		return
	}
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE email=? OR username=?`, in.Email, in.Email).Scan(&n)
	if n > 0 {
		writeCode(w, 409, "email_taken", "该邮箱已注册，请直接登录或找回密码")
		return
	}
	now := time.Now().Unix()
	name := strings.TrimSpace(in.Name)
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	id, err := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,display_name,locale,country,signup_source,terms_version,terms_at,marketing_ok) VALUES(?,?,'user',?,?,0,?,?,?,'email',?,?,?)`,
		in.Email, hashPassword(in.Password), now, in.Email, name, normLocale(in.Locale), in.Country, c.TermsVersion, now, b2i(in.Marketing))
	if err != nil {
		writeCode(w, 409, "email_taken", "该邮箱已注册")
		return
	}
	u := &User{ID: id, Username: in.Email}
	a.audit(u, ip, "signup", in.Email, map[string]string{"country": in.Country, "ip_country": requestCountry(r)})
	if err := a.sendVerifyMail(r, id, in.Email, normLocale(in.Locale)); err != nil {
		a.audit(u, ip, "mail_failed", in.Email, err.Error())
	}
	a.newSession(w, r, id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) newEmailToken(uid int64, purpose, email string, ttl time.Duration) string {
	tok := randString(40)
	a.db.Exec(`DELETE FROM email_tokens WHERE user_id=? AND purpose=?`, uid, purpose)
	a.db.Exec(`DELETE FROM email_tokens WHERE expires_at<?`, time.Now().Unix())
	a.db.Exec(`INSERT INTO email_tokens(token_hash,user_id,purpose,email,expires_at,created_at) VALUES(?,?,?,?,?,?)`,
		sha256hex(tok), uid, purpose, email, time.Now().Add(ttl).Unix(), time.Now().Unix())
	return tok
}

// useEmailToken consumes a token and returns its user and email.
func (a *App) useEmailToken(tok, purpose string) (int64, string, bool) {
	var uid, exp int64
	var email string
	h := sha256hex(strings.TrimSpace(tok))
	if a.db.QueryRow(`SELECT user_id,email,expires_at FROM email_tokens WHERE token_hash=? AND purpose=?`, h, purpose).Scan(&uid, &email, &exp) != nil {
		return 0, "", false
	}
	a.db.Exec(`DELETE FROM email_tokens WHERE token_hash=?`, h)
	return uid, email, exp > time.Now().Unix()
}

func (a *App) sendVerifyMail(r *http.Request, uid int64, email, locale string) error {
	base, ok := a.linkBase(r)
	if !ok {
		return errNoLinkBase
	}
	tok := a.newEmailToken(uid, "verify", email, 48*time.Hour)
	link := base + "/#/verify?token=" + url.QueryEscape(tok)
	return a.sendTemplateMail(email, locale, "verify", link)
}

func (a *App) hVerifyEmail(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token string }
	readJSON(r, &in)
	uid, email, ok := a.useEmailToken(in.Token, "verify")
	if !ok {
		writeCode(w, 400, "bad_token", "链接无效或已过期，请重新发送验证邮件")
		return
	}
	var cur string
	a.db.QueryRow(`SELECT email FROM users WHERE id=?`, uid).Scan(&cur)
	if cur != email {
		writeCode(w, 400, "bad_token", "邮箱已更改，请重新发送验证邮件")
		return
	}
	a.markVerified(uid)
	a.audit(&User{ID: uid, Username: email}, panelIP(r), "email_verified", email, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// markVerified sets email_verified and gives the trial product the first time.
func (a *App) markVerified(uid int64) {
	res, _ := a.db.Exec(`UPDATE users SET email_verified=1 WHERE id=? AND email_verified=0`, uid)
	if res != nil {
		if n, _ := res.RowsAffected(); n > 0 {
			a.grantTrial(uid)
		}
	}
	invalidatePlanCache(uid)
}

var trialNames = map[string]string{"ja": "お試しクレジット", "en": "Trial credits", "zh-CN": "测试额度", "zh-TW": "測試額度", "ko": "체험 크레딧"}

// grantTrial gives a new user the trial set in 商用设置, once: a token amount or a product.
func (a *App) grantTrial(uid int64) {
	c := a.portal()
	var pr Product
	if c.TrialTokens > 0 {
		var locale string
		a.db.QueryRow(`SELECT locale FROM users WHERE id=?`, uid).Scan(&locale)
		pr = Product{Name: trialNames[locale], TokenQuota: c.TrialTokens, ValidDays: c.TrialDays}
		if pr.Name == "" {
			pr.Name = trialNames[map[bool]string{true: "en", false: "zh-CN"}[a.isCustomer(uid)]]
		}
		if pr.ValidDays < 1 || pr.ValidDays > maxPrepaidDays {
			pr.ValidDays = 30
		}
	} else if c.TrialProductID == 0 {
		return
	} else if p, err := a.productByID(c.TrialProductID); err != nil {
		return
	} else {
		pr = p
	}
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM user_plans WHERE user_id=?`, uid).Scan(&n)
	if n == 0 {
		a.grantPlan(uid, pr, "replace", "新用户赠送")
	}
}

func (a *App) hResendVerify(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var email, locale string
	var verified bool
	a.db.QueryRow(`SELECT email,email_verified,locale FROM users WHERE id=?`, u.ID).Scan(&email, &verified, &locale)
	if email == "" || verified {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if !rateOK("verify:"+strconv.FormatInt(u.ID, 10), 3, time.Hour) {
		writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
		return
	}
	if err := a.sendVerifyMail(r, u.ID, email, locale); err != nil {
		writeCode(w, 502, "mail_failed", "邮件发送失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hForgot(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Locale string }
	readJSON(r, &in)
	email := normEmail(in.Email)
	if !reEmail.MatchString(email) || len(email) > 200 {
		writeCode(w, 400, "bad_email", "邮箱格式不正确")
		return
	}
	if !rateOK("forgot:"+failKey(panelIP(r)), 5, time.Hour) || !rateOK("forgot:"+email, 3, time.Hour) {
		writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
		return
	}
	if !a.portal().mailReady() {
		writeCode(w, 503, "mail_off", "邮件服务未配置，请联系管理员重置密码")
		return
	}
	base, ok := a.linkBase(r)
	if !ok {
		log.Printf("password reset mail: %v", errNoLinkBase)
		a.audit(nil, panelIP(r), "mail_failed", "", errNoLinkBase.Error())
		writeCode(w, 503, "mail_off", "邮件服务未配置，请联系管理员重置密码")
		return
	}
	var uid int64
	var locale, role string
	var disabled bool
	// same answer whether or not the address exists
	if a.db.QueryRow(`SELECT id,locale,disabled,role FROM users WHERE email=?`, email).Scan(&uid, &locale, &disabled, &role) == nil && !disabled &&
		!(siteOf(r) == siteUser && role == "admin") {
		if in.Locale != "" && locale == "" {
			locale = normLocale(in.Locale)
		}
		if siteOf(r) == siteAdmin && role == "admin" {
			if base = a.adminBase(r); base == "" { // no admin domain to link to: use "ollamadeck reset-password"
				a.audit(&User{ID: uid, Username: email}, panelIP(r), "password_reset_skipped", email, "没有登记后台域名")
				writeJSON(w, 200, map[string]any{"ok": true})
				return
			}
		}
		tok := a.newEmailToken(uid, "reset", email, time.Hour)
		go a.sendTemplateMail(email, locale, "reset", base+"/#/reset?token="+url.QueryEscape(tok))
		a.audit(&User{ID: uid, Username: email}, panelIP(r), "password_reset_requested", email, nil)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hReset(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token, Password string }
	readJSON(r, &in)
	if len(in.Password) < 8 || len(in.Password) > 200 {
		writeCode(w, 400, "weak_password", "密码至少 8 位")
		return
	}
	if siteOf(r) == siteUser {
		var role string
		a.db.QueryRow(`SELECT u.role FROM email_tokens t JOIN users u ON u.id=t.user_id WHERE t.token_hash=?`, sha256hex(strings.TrimSpace(in.Token))).Scan(&role)
		if role == "admin" { // an admin's reset link belongs to the admin domain
			writeCode(w, 400, "bad_token", "链接无效或已过期")
			return
		}
	}
	uid, email, ok := a.useEmailToken(in.Token, "reset")
	if !ok {
		writeCode(w, 400, "bad_token", "链接无效或已过期")
		return
	}
	var cur, source string
	var verified bool
	a.db.QueryRow(`SELECT email,email_verified,signup_source FROM users WHERE id=?`, uid).Scan(&cur, &verified, &source)
	if cur != email {
		writeCode(w, 400, "bad_token", "链接无效或已过期")
		return
	}
	a.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, hashPassword(in.Password), uid)
	a.db.Exec(`DELETE FROM sessions WHERE user_id=?`, uid)
	if !verified && source != "" {
		a.resetUnverified(uid, email)
	}
	a.clearFails(accountFailKey(email))
	a.markVerified(uid) // they proved they own the inbox
	a.audit(&User{ID: uid, Username: email}, panelIP(r), "password_reset", email, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// resetUnverified starts a self-registered account afresh when its address is confirmed through a
// password reset for the first time: whatever was attached before that is not kept.
func (a *App) resetUnverified(uid int64, email string) {
	a.db.Exec(`DELETE FROM user_identities WHERE user_id=? AND email<>?`, uid, email)
	a.db.Exec(`UPDATE api_keys SET revoked_at=? WHERE user_id=? AND revoked_at IS NULL`, time.Now().Unix(), uid)
	a.db.Exec(`DELETE FROM telegram_links WHERE user_id=?`, uid)
	a.db.Exec(`DELETE FROM telegram_bots WHERE user_id=?`, uid) // with their chats
	a.tgSync()
	a.db.Exec(`UPDATE users SET totp_enabled=0, totp_secret_enc='', totp_last=0 WHERE id=?`, uid)
}

// ---------- signed-in: account ----------

type Account struct {
	ID              int64      `json:"id"`
	Username        string     `json:"username"`
	Email           string     `json:"email"`
	EmailVerified   bool       `json:"email_verified"`
	DisplayName     string     `json:"display_name"`
	Locale          string     `json:"locale"`
	Country         string     `json:"country"`
	Source          string     `json:"source"`
	TermsVersion    string     `json:"terms_version"`
	TermsAt         int64      `json:"terms_at"`
	Marketing       bool       `json:"marketing"`
	HasPassword     bool       `json:"has_password"`
	Identities      []Identity `json:"identities"`
	NeedsOnboarding bool       `json:"needs_onboarding"`
	NeedsTerms      bool       `json:"needs_terms"` // a newer terms version must be accepted
	Gate            string     `json:"gate"`
}

type Identity struct {
	Provider  string `json:"provider"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"created_at"`
}

func (a *App) account(uid int64) (*Account, error) {
	var ac Account
	var pw string
	err := a.db.QueryRow(`SELECT id,username,email,email_verified,display_name,locale,country,signup_source,terms_version,terms_at,marketing_ok,password_hash FROM users WHERE id=?`, uid).
		Scan(&ac.ID, &ac.Username, &ac.Email, &ac.EmailVerified, &ac.DisplayName, &ac.Locale, &ac.Country, &ac.Source, &ac.TermsVersion, &ac.TermsAt, &ac.Marketing, &pw)
	if err != nil {
		return nil, err
	}
	ac.HasPassword = pw != "" && pw != "!"
	ac.Identities = []Identity{}
	rows, err := a.db.Query(`SELECT provider,email,name,created_at FROM user_identities WHERE user_id=? ORDER BY id`, uid)
	if err == nil {
		for rows.Next() {
			var i Identity
			rows.Scan(&i.Provider, &i.Email, &i.Name, &i.CreatedAt)
			ac.Identities = append(ac.Identities, i)
		}
		rows.Close()
	}
	if ac.Source != "" {
		ac.NeedsOnboarding = ac.TermsAt == 0 || ac.Country == ""
		ac.NeedsTerms = !ac.NeedsOnboarding && ac.TermsVersion != a.portal().TermsVersion
	}
	if err := a.accountGate(uid); err != nil {
		ac.Gate = err.Error()
	}
	return &ac, nil
}

func (a *App) hAccount(w http.ResponseWriter, r *http.Request) {
	ac, err := a.account(currentUser(r).ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, ac)
}

func (a *App) hAccountSave(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		DisplayName *string `json:"display_name"`
		Locale      *string `json:"locale"`
		Marketing   *bool   `json:"marketing"`
		Email       *string `json:"email"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.DisplayName != nil {
		n := strings.TrimSpace(*in.DisplayName)
		if len([]rune(n)) > 60 {
			n = string([]rune(n)[:60])
		}
		a.db.Exec(`UPDATE users SET display_name=? WHERE id=?`, n, u.ID)
	}
	if in.Locale != nil {
		a.db.Exec(`UPDATE users SET locale=? WHERE id=?`, normLocale(*in.Locale), u.ID)
	}
	if in.Marketing != nil {
		a.db.Exec(`UPDATE users SET marketing_ok=? WHERE id=?`, b2i(*in.Marketing), u.ID)
	}
	if in.Email != nil {
		e := normEmail(*in.Email)
		var cur, locale string
		a.db.QueryRow(`SELECT email,locale FROM users WHERE id=?`, u.ID).Scan(&cur, &locale)
		if e != cur {
			if !reEmail.MatchString(e) || len(e) > 200 {
				writeCode(w, 400, "bad_email", "邮箱格式不正确")
				return
			}
			if !rateOK("email_change:"+strconv.FormatInt(u.ID, 10), 5, time.Hour) {
				writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
				return
			}
			if !a.portal().mailReady() {
				writeCode(w, 503, "mail_off", "邮件服务未配置")
				return
			}
			var n int
			a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE (email=? OR username=?) AND id<>?`, e, e, u.ID).Scan(&n)
			if n > 0 {
				writeCode(w, 409, "email_taken", "该邮箱已被其他账号使用")
				return
			}
			a.db.Exec(`UPDATE users SET email=?, email_verified=0 WHERE id=?`, e, u.ID)
			a.db.Exec(`DELETE FROM email_tokens WHERE user_id=?`, u.ID) // links sent to the old address
			invalidatePlanCache(u.ID)
			a.sendVerifyMail(r, u.ID, e, locale)
			a.audit(u, panelIP(r), "email_change", e, map[string]string{"old": cur})
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hOnboard: OAuth sign-ups pick their country and accept the terms before using the service;
// everyone accepts a newer terms version here too.
func (a *App) hOnboard(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	c := a.portal()
	var in struct {
		Country   string `json:"country"`
		Accept    bool   `json:"accept"`
		Marketing bool   `json:"marketing"`
		Locale    string `json:"locale"`
	}
	readJSON(r, &in)
	cc := strings.ToUpper(strings.TrimSpace(in.Country))
	ac, err := a.account(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ac.Country != "" && cc == "" {
		cc = ac.Country
	}
	if len(cc) != 2 {
		writeCode(w, 400, "need_country", "请选择国家或地区")
		return
	}
	if !in.Accept {
		writeCode(w, 400, "need_terms", "请先同意服务条款和隐私政策")
		return
	}
	if c.countryBlocked(cc) || c.countryBlocked(requestCountry(r)) {
		a.audit(u, panelIP(r), "region_blocked", cc, map[string]string{"ip_country": requestCountry(r)})
		writeCode(w, 403, "region_blocked", "很抱歉，本服务暂不向你所在的国家或地区提供")
		return
	}
	a.db.Exec(`UPDATE users SET country=?, terms_version=?, terms_at=?, marketing_ok=? WHERE id=?`, cc, c.TermsVersion, time.Now().Unix(), b2i(in.Marketing), u.ID)
	if l := normLocale(in.Locale); l != "" && ac.Locale == "" {
		a.db.Exec(`UPDATE users SET locale=? WHERE id=?`, l, u.ID)
	}
	invalidatePlanCache(u.ID)
	a.audit(u, panelIP(r), "terms_accepted", c.TermsVersion, map[string]string{"country": cc})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hAccountExport returns everything we keep about the user (APPI / GDPR access request).
func (a *App) hAccountExport(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	ac, _ := a.account(u.ID)
	out := map[string]any{"exported_at": time.Now().UTC().Format(time.RFC3339), "account": ac}
	q := func(name, sql string, args ...any) {
		rows, err := a.db.Query(sql, args...)
		if err != nil {
			return
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		list := []map[string]any{}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rows.Scan(ptrs...)
			m := map[string]any{}
			for i, c := range cols {
				if b, ok := vals[i].([]byte); ok {
					vals[i] = string(b)
				}
				m[c] = vals[i]
			}
			list = append(list, m)
		}
		out[name] = list
	}
	q("api_keys", `SELECT id,name,prefix,scopes,allowed_models,created_at,expires_at,revoked_at,last_used_at,last_used_ip FROM api_keys WHERE user_id=?`, u.ID)
	q("plans", `SELECT product_name,token_quota,monthly_quota,price_usd AS price,currency,starts_at,expires_at,status,created_at FROM user_plans WHERE user_id=?`, u.ID)
	q("orders", `SELECT id,product_name,amount_usd AS amount,currency,pay_currency,pay_minor,status,created_at,paid_at FROM orders WHERE user_id=?`, u.ID)
	q("automatic_purchase", `SELECT status,channel,terms,on_expiry,on_low,threshold_pct,cap_usd AS cap,currency,token_label,consent_at FROM auto_buy WHERE user_id=?`, u.ID)
	q("billing_account", `SELECT company,country,address,invoice_no,contact,phone,website,use_case,monthly_volume,status,created_at FROM billing_accounts WHERE user_id=?`, u.ID)
	q("usage_daily", `SELECT date,model,src AS source,requests,prompt_tokens,completion_tokens FROM `+usageUnion+` WHERE uid=? ORDER BY date`, u.ID)
	q("conversations", `SELECT * FROM conversations WHERE user_id=?`, u.ID)
	q("login_history", `SELECT ts,ip,action FROM audit_logs WHERE user_id=? ORDER BY id DESC LIMIT 500`, u.ID)
	w.Header().Set("Content-Disposition", `attachment; filename="my-data.json"`)
	writeJSON(w, 200, out)
}

func (a *App) hAccountDelete(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct{ Confirm string }
	readJSON(r, &in)
	if u.isAdmin() {
		writeCode(w, 400, "admin_delete", "管理员账号不能在这里删除")
		return
	}
	if strings.TrimSpace(in.Confirm) != u.Username {
		writeCode(w, 400, "confirm_mismatch", "确认内容不一致")
		return
	}
	var unpaid int
	a.db.QueryRow(`SELECT COUNT(*) FROM postpaid_statements s JOIN billing_accounts b ON b.id=s.account_id WHERE b.user_id=? AND s.status<>'paid'`, u.ID).Scan(&unpaid)
	if unpaid > 0 {
		writeCode(w, 400, "unpaid", "还有未结清的后付费账单，结清后才能删除账号")
		return
	}
	a.audit(u, panelIP(r), "account_delete", u.Username, nil)
	a.forgetMethod(u.ID)
	// orders stay for accounting (no foreign key); everything else cascades
	a.db.Exec(`UPDATE orders SET username='(deleted)' WHERE user_id=?`, u.ID)
	a.db.Exec(`DELETE FROM users WHERE id=?`, u.ID)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- admin: portal settings ----------

type portalView struct {
	PortalConfig
	GoogleSecret  bool   `json:"google_secret"`
	GitHubSecret  bool   `json:"github_secret"`
	LINESecret    bool   `json:"line_secret"`
	SMTPPass      bool   `json:"smtp_pass"`
	StripeSecret  bool   `json:"stripe_secret"`
	StripeWebhook bool   `json:"stripe_webhook"`
	CallbackBase  string `json:"callback_base"`
	WebhookURL    string `json:"webhook_url"`
}

func (a *App) hPortalGet(w http.ResponseWriter, r *http.Request) {
	c := a.portal()
	v := portalView{PortalConfig: c, GoogleSecret: c.Google.SecretEnc != "", GitHubSecret: c.GitHub.SecretEnc != "", LINESecret: c.LINE.SecretEnc != "",
		SMTPPass: c.SMTP.PassEnc != "", StripeSecret: c.Stripe.SecretEnc != "", StripeWebhook: c.Stripe.WebhookSecretEnc != ""}
	v.Google.SecretEnc, v.GitHub.SecretEnc, v.LINE.SecretEnc, v.SMTP.PassEnc, v.Stripe.SecretEnc, v.Stripe.WebhookSecretEnc = "", "", "", "", "", ""
	base := a.baseURL(r)
	v.CallbackBase = base + "/panel/api/auth/oauth/"
	v.WebhookURL = base + "/panel/api/billing/stripe/webhook"
	writeJSON(w, 200, v)
}

func (a *App) hPortalSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PortalConfig
		GoogleSecret  string `json:"google_secret_new"`
		GitHubSecret  string `json:"github_secret_new"`
		LINESecret    string `json:"line_secret_new"`
		SMTPPass      string `json:"smtp_pass_new"`
		StripeSecret  string `json:"stripe_secret_new"`
		StripeWebhook string `json:"stripe_webhook_new"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	old := a.portal()
	c := in.PortalConfig
	if c.PostpaidCurrency != old.PostpaidCurrency {
		writeCode(w, 409, "base_changed", "基础货币有变化，请刷新页面后再保存")
		return
	}
	if c.Stripe.Currency != "" && !slices.Contains(baseCurrencies, c.Stripe.Currency) {
		writeErr(w, 400, "Stripe 收款货币不正确")
		return
	}
	c.Google.SecretEnc, c.GitHub.SecretEnc, c.LINE.SecretEnc = old.Google.SecretEnc, old.GitHub.SecretEnc, old.LINE.SecretEnc
	c.SMTP.PassEnc, c.Stripe.SecretEnc, c.Stripe.WebhookSecretEnc = old.SMTP.PassEnc, old.Stripe.SecretEnc, old.Stripe.WebhookSecretEnc
	set := func(dst *string, plain string) {
		plain = strings.TrimSpace(plain)
		if plain == "-" { // explicit clear
			*dst = ""
		} else if plain != "" {
			*dst, _ = a.encrypt(plain)
		}
	}
	set(&c.Google.SecretEnc, in.GoogleSecret)
	set(&c.GitHub.SecretEnc, in.GitHubSecret)
	set(&c.LINE.SecretEnc, in.LINESecret)
	set(&c.SMTP.PassEnc, in.SMTPPass)
	set(&c.Stripe.SecretEnc, in.StripeSecret)
	set(&c.Stripe.WebhookSecretEnc, in.StripeWebhook)
	c.PublicURL = strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	if c.PublicURL != "" {
		if u, err := url.Parse(c.PublicURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			writeErr(w, 400, "对外地址格式应为 https://域名")
			return
		} else if m, err := a.sites(); err == nil && m.split && !m.has(normHost(u.Host), "user") {
			writeErr(w, 400, "后台和用户端已分离，对外地址要用用户端域名："+m.byRole("user")[0].URL)
			return
		}
	}
	cc := []string{}
	for _, x := range c.BlockedCountries {
		x = strings.ToUpper(strings.TrimSpace(x))
		if len(x) == 2 && !slices.Contains(cc, x) {
			cc = append(cc, x)
		}
	}
	c.BlockedCountries = cc
	c.TermsVersion = strings.TrimSpace(c.TermsVersion)
	if c.TermsVersion == "" {
		c.TermsVersion = "1"
	}
	if c.SMTP.Port == 0 {
		c.SMTP.Port = 587
	}
	if c.PostpaidPrice < 0 {
		c.PostpaidPrice = 0
	}
	if c.TrialTokens < 0 || c.TrialTokens > 1e12 || (c.TrialTokens > 0 && (c.TrialDays < 1 || c.TrialDays > maxPrepaidDays)) {
		writeErr(w, 400, "测试额度不能为负，有效期应为 1–180 天")
		return
	}
	if c.TrialTokens > 0 {
		c.TrialProductID = 0
	}
	if c.TrialProductID > 0 {
		if _, err := a.productByID(c.TrialProductID); err != nil {
			writeErr(w, 400, "注册赠送的商品不存在")
			return
		}
	}
	if base := a.baseCurrency(); c.stripeReady() && c.Stripe.currency(base) != base {
		if err := a.ensureRates(r.Context(), base, c.Stripe.currency(base)); err != nil {
			writeErr(w, 502, "Stripe 收款货币和基础货币不同，需要汇率才能换算。"+err.Error())
			return
		}
	}
	a.setSettingJSON("portal", c)
	commercialCache.reset()
	planCache.Lock()
	planCache.m = map[int64]planVerdict{}
	planCache.Unlock()
	a.audit(currentUser(r), panelIP(r), "portal_save", "", map[string]any{"signup": c.SignupEnabled, "blocked": c.BlockedCountries, "commercial_only": c.CommercialOnly, "trial_tokens": c.TrialTokens, "trial_days": c.TrialDays, "auto_buy": c.AutoBuy})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hPortalTestMail(w http.ResponseWriter, r *http.Request) {
	var in struct{ To string }
	readJSON(r, &in)
	if !reEmail.MatchString(strings.TrimSpace(in.To)) {
		writeErr(w, 400, "收件邮箱格式不正确")
		return
	}
	if err := a.sendMail(strings.TrimSpace(in.To), "OllamaDeck test mail", "SMTP works.\n"); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hCustomers lists self-registered users for the admin (with verification, country and B2B status).
func (a *App) hCustomers(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT u.id,u.username,u.email,u.email_verified,u.display_name,u.country,u.signup_source,u.terms_version,u.terms_at,u.created_at,u.last_login_at,u.disabled,COALESCE(b.status,'')
		FROM users u LEFT JOIN billing_accounts b ON b.user_id=u.id WHERE u.signup_source<>'' ORDER BY u.id DESC LIMIT 1000`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	type cust struct {
		ID         int64  `json:"id"`
		Username   string `json:"username"`
		Email      string `json:"email"`
		Verified   bool   `json:"email_verified"`
		Name       string `json:"display_name"`
		Country    string `json:"country"`
		Source     string `json:"source"`
		Terms      string `json:"terms_version"`
		TermsAt    int64  `json:"terms_at"`
		Created    int64  `json:"created_at"`
		LastLogin  *int64 `json:"last_login_at"`
		Disabled   bool   `json:"disabled"`
		B2BStatus  string `json:"b2b_status"`
		Identities string `json:"identities"`
	}
	out := []cust{}
	for rows.Next() {
		var c cust
		rows.Scan(&c.ID, &c.Username, &c.Email, &c.Verified, &c.Name, &c.Country, &c.Source, &c.Terms, &c.TermsAt, &c.Created, &c.LastLogin, &c.Disabled, &c.B2BStatus)
		out = append(out, c)
	}
	writeJSON(w, 200, out)
}

// ---------- legal pages (terms, privacy, 特商法, AUP) ----------

var legalKinds = []string{"terms", "privacy", "tokushoho", "aup"}

func (a *App) hLegalPublic(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !slices.Contains(legalKinds, kind) {
		writeErr(w, 404, "not found")
		return
	}
	var texts map[string]map[string]string
	a.getSettingJSON("legal", &texts)
	byLang := texts[kind]
	want := normLocale(r.URL.Query().Get("lang"))
	// the requested language, then Japanese (the governing text), then English, then anything
	order := []string{want, "ja", "en", "zh-CN", "zh-TW", "ko"}
	for _, l := range order {
		if t := strings.TrimSpace(byLang[l]); l != "" && t != "" {
			writeJSON(w, 200, map[string]any{"kind": kind, "lang": l, "text": byLang[l], "updated_at": texts["_updated"][kind]})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"kind": kind, "lang": "", "text": ""})
}

func (a *App) hLegalAll(w http.ResponseWriter, r *http.Request) {
	texts := map[string]map[string]string{}
	a.getSettingJSON("legal", &texts)
	writeJSON(w, 200, texts)
}

func (a *App) hLegalSave(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	var in struct{ Lang, Text string }
	if err := readJSONLimit(r, &in, 400<<10); err != nil || !slices.Contains(legalKinds, kind) || normLocale(in.Lang) == "" {
		writeErr(w, 400, "参数错误")
		return
	}
	texts := map[string]map[string]string{}
	a.getSettingJSON("legal", &texts)
	if texts[kind] == nil {
		texts[kind] = map[string]string{}
	}
	if texts["_updated"] == nil {
		texts["_updated"] = map[string]string{}
	}
	texts[kind][normLocale(in.Lang)] = in.Text
	texts["_updated"][kind] = time.Now().Format("2006-01-02")
	a.setSettingJSON("legal", texts)
	a.audit(currentUser(r), panelIP(r), "legal_save", kind+"/"+in.Lang, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- commercial-use model whitelist ----------

type ModelLicense struct {
	ID           int64  `json:"id"`
	Pattern      string `json:"pattern"`
	License      string `json:"license"`
	CommercialOK bool   `json:"commercial_ok"`
	URL          string `json:"url"`
	Note         string `json:"note"`
	CreatedAt    int64  `json:"created_at"`
}

var commercialCache = &licCache{}

type licCache struct {
	sync.Mutex
	at    time.Time
	list  []ModelLicense
	on    bool
	roles map[int64]string
}

func (c *licCache) reset() {
	c.Lock()
	c.at = time.Time{}
	c.Unlock()
}

func (a *App) modelLicenses() []ModelLicense {
	out := []ModelLicense{}
	rows, err := a.db.Query(`SELECT id,pattern,license,commercial_ok,url,note,created_at FROM model_licenses ORDER BY pattern`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m ModelLicense
		rows.Scan(&m.ID, &m.Pattern, &m.License, &m.CommercialOK, &m.URL, &m.Note, &m.CreatedAt)
		out = append(out, m)
	}
	return out
}

// licenseMatch: "qwen3" matches every qwen3:* tag, "qwen3:8b" only that tag, "qwen3*" any name starting with qwen3.
func licenseMatch(pattern, model string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	m := strings.ToLower(strings.TrimSpace(model))
	if p == "" || m == "" {
		return false
	}
	if strings.HasSuffix(p, "*") {
		return strings.HasPrefix(m, strings.TrimSuffix(p, "*"))
	}
	if strings.Contains(p, ":") {
		if !strings.Contains(m, ":") {
			m += ":latest"
		}
		return p == m
	}
	base, _, _ := strings.Cut(m, ":")
	return base == p
}

// licenseFor returns the most specific whitelist entry for a model (nil = not listed).
func licenseFor(list []ModelLicense, model string) *ModelLicense {
	var best *ModelLicense
	for i := range list {
		if licenseMatch(list[i].Pattern, model) && (best == nil || len(list[i].Pattern) > len(best.Pattern)) {
			best = &list[i]
		}
	}
	return best
}

// commercialAllowed: with commercial_only on, non-admin users may only see and call models
// whose license entry says commercial use is OK. Cached 30 s.
func (a *App) commercialAllowed(uid int64, model string) bool {
	c := commercialCache
	c.Lock()
	if time.Since(c.at) > 30*time.Second {
		c.on = a.portal().CommercialOnly
		c.list = a.modelLicenses()
		c.roles = map[int64]string{}
		c.at = time.Now()
	}
	on, list := c.on, c.list
	role, ok := c.roles[uid]
	c.Unlock()
	if !on {
		return true
	}
	if !ok {
		a.db.QueryRow(`SELECT role FROM users WHERE id=?`, uid).Scan(&role)
		c.Lock()
		c.roles[uid] = role
		c.Unlock()
	}
	if role == "admin" {
		return true
	}
	l := licenseFor(list, model)
	return l != nil && l.CommercialOK
}

func (a *App) hLicenses(w http.ResponseWriter, r *http.Request) {
	list := a.modelLicenses()
	writeJSON(w, 200, map[string]any{"licenses": list, "commercial_only": a.portal().CommercialOnly, "unlicensed": a.unlicensedModels(list)})
}

// hLicensesPublic: model → license for the customer model catalogue.
func (a *App) hLicensesPublic(w http.ResponseWriter, r *http.Request) {
	out := []ModelLicense{}
	for _, l := range a.modelLicenses() {
		if l.CommercialOK {
			l.Note = ""
			out = append(out, l)
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hLicenseSave(w http.ResponseWriter, r *http.Request) {
	var in ModelLicense
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Pattern = strings.ToLower(strings.TrimSpace(in.Pattern))
	if in.Pattern == "" || len(in.Pattern) > 120 || strings.ContainsAny(in.Pattern, " \t\n") {
		writeErr(w, 400, "模型名不能为空，且不能有空格")
		return
	}
	if in.URL != "" && !strings.HasPrefix(in.URL, "https://") {
		writeErr(w, 400, "许可链接需以 https:// 开头")
		return
	}
	_, err := a.db.Exec(`INSERT INTO model_licenses(pattern,license,commercial_ok,url,note,created_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(pattern) DO UPDATE SET license=excluded.license, commercial_ok=excluded.commercial_ok, url=excluded.url, note=excluded.note`,
		in.Pattern, strings.TrimSpace(in.License), b2i(in.CommercialOK), strings.TrimSpace(in.URL), strings.TrimSpace(in.Note), time.Now().Unix())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	commercialCache.reset()
	a.audit(currentUser(r), panelIP(r), "license_save", in.Pattern, in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hLicenseDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.db.Exec(`DELETE FROM model_licenses WHERE id=?`, id)
	commercialCache.reset()
	a.audit(currentUser(r), panelIP(r), "license_delete", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// licenseSeeds are starting points only: the admin must check each license before relying on it.
var licenseSeeds = []ModelLicense{
	{Pattern: "qwen3", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/qwen3"},
	{Pattern: "qwen3-coder", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/qwen3-coder"},
	{Pattern: "gemma4", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/gemma4"},
	{Pattern: "gpt-oss", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/gpt-oss"},
	{Pattern: "deepseek-r1", License: "MIT", CommercialOK: true, URL: "https://ollama.com/library/deepseek-r1"},
	{Pattern: "phi4", License: "MIT", CommercialOK: true, URL: "https://ollama.com/library/phi4"},
	{Pattern: "mistral", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/mistral"},
	{Pattern: "mixtral", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/mixtral"},
	{Pattern: "granite3.3", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/granite3.3"},
	{Pattern: "nomic-embed-text", License: "Apache-2.0", CommercialOK: true, URL: "https://ollama.com/library/nomic-embed-text"},
	{Pattern: "llama3.1", License: "Llama 3.1 Community", CommercialOK: false, URL: "https://www.llama.com/llama3_1/license/", Note: "可商用但有附加条件（Built with Llama 标注、AUP、7 亿月活），确认后再开启"},
	{Pattern: "llama3.3", License: "Llama 3.3 Community", CommercialOK: false, URL: "https://www.llama.com/llama3_3/license/", Note: "可商用但有附加条件，确认后再开启"},
	{Pattern: "gemma3", License: "Gemma Terms of Use", CommercialOK: false, URL: "https://ai.google.dev/gemma/terms", Note: "Gemma 条款带使用限制，确认后再开启"},
	{Pattern: "qwen2.5", License: "Apache-2.0（3B/72B 为 Qwen License）", CommercialOK: false, URL: "https://ollama.com/library/qwen2.5", Note: "按尺寸分别登记，例如 qwen2.5:7b"},
}

func (a *App) hLicenseSeed(w http.ResponseWriter, r *http.Request) {
	n := 0
	for _, s := range licenseSeeds {
		res, err := a.db.Exec(`INSERT INTO model_licenses(pattern,license,commercial_ok,url,note,created_at) VALUES(?,?,?,?,?,?) ON CONFLICT(pattern) DO NOTHING`,
			s.Pattern, s.License, b2i(s.CommercialOK), s.URL, s.Note, time.Now().Unix())
		if err == nil {
			if k, _ := res.RowsAffected(); k > 0 {
				n++
			}
		}
	}
	commercialCache.reset()
	a.audit(currentUser(r), panelIP(r), "license_seed", "", n)
	writeJSON(w, 200, map[string]any{"added": n})
}

// portalRoutes registers the customer-portal endpoints.
func (a *App) portalRoutes(mux *http.ServeMux, api func(string, string, func(http.ResponseWriter, *http.Request))) {
	// public
	mux.HandleFunc("GET /panel/api/portal", a.hPortalPublic)
	mux.HandleFunc("POST /panel/api/auth/signup", customerOnly(a.csrf(a.hSignup)))
	mux.HandleFunc("POST /panel/api/auth/verify", a.csrf(a.hVerifyEmail))
	mux.HandleFunc("POST /panel/api/auth/forgot", a.csrf(a.hForgot))
	mux.HandleFunc("POST /panel/api/auth/reset", a.csrf(a.hReset))
	mux.HandleFunc("GET /panel/api/auth/oauth/{provider}/start", customerOnly(a.hOAuthStart))
	mux.HandleFunc("GET /panel/api/auth/oauth/{provider}/callback", customerOnly(a.hOAuthCallback))
	mux.HandleFunc("GET /panel/api/legal/{kind}", a.hLegalPublic)
	mux.HandleFunc("POST /panel/api/billing/stripe/webhook", a.hStripeWebhook)
	a.payRoutes(mux, api)
	a.currencyRoutes(api)
	// signed-in customers
	api("GET /panel/api/account", "user", a.hAccount)
	api("PUT /panel/api/account", "user", a.hAccountSave)
	api("POST /panel/api/account/onboard", "user", a.hOnboard)
	api("POST /panel/api/account/verify/resend", "user", a.hResendVerify)
	api("POST /panel/api/account/password", "user", a.hSetPassword)
	api("DELETE /panel/api/account/identities/{provider}", "user", a.hIdentityUnlink)
	api("GET /panel/api/account/export", "user", a.hAccountExport)
	api("POST /panel/api/account/delete", "user", a.hAccountDelete)
	api("GET /panel/api/billing/shop", "user", a.hShop)
	api("POST /panel/api/billing/checkout", "user", a.hCheckout)
	api("GET /panel/api/billing/orders", "user", a.hMyOrders)
	api("GET /panel/api/billing/orders/{id}", "user", a.hMyOrder)
	api("GET /panel/api/billing/autobuy", "user", a.hAutoBuy)
	api("POST /panel/api/billing/autobuy", "user", a.hAutoBuySave)
	api("POST /panel/api/billing/autobuy/off", "user", a.hAutoBuyOff)
	api("GET /panel/api/billing/postpaid", "user", a.hMyPostpaid)
	api("POST /panel/api/billing/postpaid", "user", a.hPostpaidApply)
	api("GET /panel/api/billing/statements", "user", a.hMyStatements)
	api("GET /panel/api/model-licenses", "user", a.hLicensesPublic)
	// admin
	api("GET /panel/api/admin/portal", "admin", a.hPortalGet)
	api("PUT /panel/api/admin/portal", "admin", a.hPortalSave)
	api("POST /panel/api/admin/portal/test-mail", "admin", a.hPortalTestMail)
	api("GET /panel/api/admin/customers", "admin", a.hCustomers)
	api("GET /panel/api/admin/orders", "admin", a.hAllOrders)
	api("POST /panel/api/admin/orders/{id}/paid", "admin", a.hOrderMarkPaid)
	api("GET /panel/api/admin/billing-accounts", "admin", a.hBillingAccounts)
	api("PUT /panel/api/admin/billing-accounts/{id}", "admin", a.hBillingAccountReview)
	api("GET /panel/api/admin/statements", "admin", a.hStatements)
	api("POST /panel/api/admin/statements", "admin", a.hStatementSave)
	api("GET /panel/api/admin/licenses", "admin", a.hLicenses)
	api("POST /panel/api/admin/licenses", "admin", a.hLicenseSave)
	api("POST /panel/api/admin/licenses/seed", "admin", a.hLicenseSeed)
	api("DELETE /panel/api/admin/licenses/{id}", "admin", a.hLicenseDelete)
	api("GET /panel/api/admin/legal", "admin", a.hLegalAll)
	api("PUT /panel/api/admin/legal/{kind}", "admin", a.hLegalSave)
}
