// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Sign in with Google, GitHub and LINE (OAuth 2.0 authorization code flow, PKCE where the
// provider supports it). State, PKCE verifier, mode and the linking user travel in a short-lived
// HMAC-signed cookie, because the session cookie is SameSite=Strict and is not sent when the
// provider redirects back.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// provider endpoints (variables so tests can point them at a fake server)
var oauthEndpoints = map[string]struct{ Auth, Token, Info, Emails, Verify, Scope string }{
	"google": {Auth: "https://accounts.google.com/o/oauth2/v2/auth", Token: "https://oauth2.googleapis.com/token",
		Info: "https://openidconnect.googleapis.com/v1/userinfo", Scope: "openid email profile"},
	"github": {Auth: "https://github.com/login/oauth/authorize", Token: "https://github.com/login/oauth/access_token",
		Info: "https://api.github.com/user", Emails: "https://api.github.com/user/emails", Scope: "read:user user:email"},
	"line": {Auth: "https://access.line.me/oauth2/v2.1/authorize", Token: "https://api.line.me/oauth2/v2.1/token",
		Verify: "https://api.line.me/oauth2/v2.1/verify", Scope: "profile openid email"},
}

const oauthCookie = "odk_oauth"

type oauthState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Provider string `json:"p"`
	Mode     string `json:"m"` // login | link
	UID      int64  `json:"u"`
	Locale   string `json:"l"`
	Exp      int64  `json:"e"`
}

func (a *App) oauthMAC(b []byte) []byte {
	m := hmac.New(sha256.New, append([]byte("oauth-state:"), a.masterKey...))
	m.Write(b)
	return m.Sum(nil)
}

func (a *App) sealState(s oauthState) string {
	b, _ := json.Marshal(s)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(a.oauthMAC(b))
}

func (a *App) openState(v string) (*oauthState, bool) {
	p, sig, ok := strings.Cut(v, ".")
	if !ok {
		return nil, false
	}
	b, err1 := base64.RawURLEncoding.DecodeString(p)
	m, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || !hmac.Equal(m, a.oauthMAC(b)) {
		return nil, false
	}
	var s oauthState
	if json.Unmarshal(b, &s) != nil || s.Exp < time.Now().Unix() {
		return nil, false
	}
	return &s, true
}

func pkceChallenge(v string) string {
	h := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func oauthFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/#/login?oauth_error="+url.QueryEscape(code), http.StatusFound)
}

// GET /panel/api/auth/oauth/{provider}/start?mode=login|link
func (a *App) hOAuthStart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("provider")
	c := a.portal()
	pc := c.provider(name)
	ep, ok := oauthEndpoints[name]
	if pc == nil || !ok || !pc.Enabled || pc.ClientID == "" || pc.SecretEnc == "" {
		oauthFail(w, r, "provider_off")
		return
	}
	st := oauthState{State: randString(32), Verifier: randString(64), Provider: name, Mode: "login",
		Locale: normLocale(r.URL.Query().Get("lang")), Exp: time.Now().Add(10 * time.Minute).Unix()}
	if r.URL.Query().Get("mode") == "link" {
		u := a.sessionUser(r)
		if u == nil {
			oauthFail(w, r, "login_first")
			return
		}
		st.Mode, st.UID = "link", u.ID
	} else if !rateOK("oauth:"+panelIP(r), 30, time.Hour) {
		oauthFail(w, r, "rate_limited")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: a.sealState(st), Path: "/panel/api/auth/oauth/", HttpOnly: true,
		Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	q := url.Values{
		"response_type": {"code"},
		"client_id":     {pc.ClientID},
		"redirect_uri":  {a.baseURL(r) + "/panel/api/auth/oauth/" + name + "/callback"},
		"scope":         {ep.Scope},
		"state":         {st.State},
	}
	if name != "github" { // GitHub OAuth apps accept PKCE too, but keep its flow plain
		q.Set("code_challenge", pkceChallenge(st.Verifier))
		q.Set("code_challenge_method", "S256")
	}
	if name == "google" {
		q.Set("prompt", "select_account")
	}
	if name == "line" {
		q.Set("nonce", randString(16))
	}
	http.Redirect(w, r, ep.Auth+"?"+q.Encode(), http.StatusFound)
}

type oauthProfile struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

// GET /panel/api/auth/oauth/{provider}/callback
func (a *App) hOAuthCallback(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("provider")
	ck, err := r.Cookie(oauthCookie)
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: "/panel/api/auth/oauth/", MaxAge: -1})
	if err != nil {
		oauthFail(w, r, "state")
		return
	}
	st, ok := a.openState(ck.Value)
	if !ok || st.Provider != name || r.URL.Query().Get("state") != st.State {
		oauthFail(w, r, "state")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		oauthFail(w, r, "denied")
		return
	}
	c := a.portal()
	pc := c.provider(name)
	if pc == nil || !pc.Enabled {
		oauthFail(w, r, "provider_off")
		return
	}
	secret, _ := a.decrypt(pc.SecretEnc)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	prof, err := oauthExchange(ctx, name, pc.ClientID, secret, a.baseURL(r)+"/panel/api/auth/oauth/"+name+"/callback", r.URL.Query().Get("code"), st.Verifier)
	if err != nil || prof.Subject == "" {
		a.audit(nil, panelIP(r), "oauth_failed", name, fmt.Sprint(err))
		oauthFail(w, r, "exchange")
		return
	}
	uid, code := a.oauthResolve(r, c, name, prof, st)
	if code != "" {
		oauthFail(w, r, code)
		return
	}
	if st.Mode == "link" {
		finishRedirect(w, "/#/account?linked="+name)
		return
	}
	if !siteOf(r).allows(a.userRole(uid)) {
		a.audit(nil, panelIP(r), "login_failed", prof.Email, "管理员账号不能从用户端域名登录")
		oauthFail(w, r, "admin_site")
		return
	}
	a.newSession(w, r, uid)
	a.audit(&User{ID: uid, Username: prof.Email}, panelIP(r), "login", name, nil)
	finishRedirect(w, "/#/")
}

// finishRedirect leaves the provider's cross-site redirect with a same-site navigation,
// so the SameSite=Strict session cookie set above is sent on the next request.
func finishRedirect(w http.ResponseWriter, to string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	t := html.EscapeString(to)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=%s"><a href="%s">Continue</a>`, t, t)
}

// oauthResolve finds or creates the user for a provider identity. Returns an error code on refusal.
func (a *App) oauthResolve(r *http.Request, c PortalConfig, provider string, p *oauthProfile, st *oauthState) (int64, string) {
	now := time.Now().Unix()
	email := normEmail(p.Email)
	if !p.EmailVerified {
		email = ""
	}
	var uid int64
	var disabled bool
	found := a.db.QueryRow(`SELECT u.id,u.disabled FROM user_identities i JOIN users u ON u.id=i.user_id WHERE i.provider=? AND i.subject=?`, provider, p.Subject).Scan(&uid, &disabled) == nil
	if st.Mode == "link" {
		if found && uid != st.UID {
			return 0, "identity_taken"
		}
		if !found {
			a.db.Exec(`INSERT INTO user_identities(user_id,provider,subject,email,name,created_at) VALUES(?,?,?,?,?,?)`, st.UID, provider, p.Subject, email, p.Name, now)
			a.audit(&User{ID: st.UID}, panelIP(r), "identity_link", provider, map[string]string{"email": email})
		}
		return st.UID, ""
	}
	if found {
		if disabled {
			return 0, "disabled"
		}
		return uid, ""
	}
	// an existing account with the same address: link only when both sides proved the address,
	// otherwise someone could pre-register a victim's email and take over the account later
	if email != "" {
		var verified bool
		if a.db.QueryRow(`SELECT id,email_verified,disabled FROM users WHERE email=?`, email).Scan(&uid, &verified, &disabled) == nil {
			if disabled {
				return 0, "disabled"
			}
			if !verified {
				return 0, "email_exists"
			}
			a.db.Exec(`INSERT INTO user_identities(user_id,provider,subject,email,name,created_at) VALUES(?,?,?,?,?,?)`, uid, provider, p.Subject, email, p.Name, now)
			a.audit(&User{ID: uid, Username: email}, panelIP(r), "identity_link", provider, "auto (verified email)")
			return uid, ""
		}
	}
	if !c.SignupEnabled {
		return 0, "signup_closed"
	}
	if c.countryBlocked(requestCountry(r)) {
		return 0, "region_blocked"
	}
	username := email
	if username == "" {
		username = provider + "_" + p.Subject
	}
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username=?`, username).Scan(&n)
	if n > 0 {
		username = provider + "_" + p.Subject
	}
	name := p.Name
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	// "!" can never match a hash: OAuth-only accounts have no password until they set one by reset
	id, err := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,display_name,locale,signup_source) VALUES(?,'!','user',?,?,?,?,?,?)`,
		username, now, email, b2i(email != ""), name, st.Locale, provider)
	if err != nil {
		return 0, "exchange"
	}
	a.db.Exec(`INSERT INTO user_identities(user_id,provider,subject,email,name,created_at) VALUES(?,?,?,?,?,?)`, id, provider, p.Subject, email, p.Name, now)
	if email != "" {
		a.grantTrial(id)
	}
	a.audit(&User{ID: id, Username: username}, panelIP(r), "signup", provider, map[string]string{"ip_country": requestCountry(r)})
	return id, ""
}

func (a *App) hIdentityUnlink(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	p := r.PathValue("provider")
	ac, err := a.account(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// keep at least one way to sign in
	if !ac.HasPassword && len(ac.Identities) <= 1 {
		writeCode(w, 400, "last_login", "这是唯一的登录方式，请先设置密码或绑定其他登录方式")
		return
	}
	a.db.Exec(`DELETE FROM user_identities WHERE user_id=? AND provider=?`, u.ID, p)
	a.audit(u, panelIP(r), "identity_unlink", p, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hSetPassword lets OAuth-only accounts add a password (no old password to check).
func (a *App) hSetPassword(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct{ Password string }
	readJSON(r, &in)
	ac, _ := a.account(u.ID)
	if ac == nil || ac.HasPassword {
		writeCode(w, 400, "has_password", "已经设置过密码，请用修改密码")
		return
	}
	if len(in.Password) < 8 || len(in.Password) > 200 {
		writeCode(w, 400, "weak_password", "密码至少 8 位")
		return
	}
	a.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, hashPassword(in.Password), u.ID)
	a.audit(u, panelIP(r), "set_password", u.Username, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- provider calls ----------

func oauthPost(ctx context.Context, endpoint string, form url.Values, out any) error {
	req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return oauthDo(req, out)
}

func oauthGet(ctx context.Context, endpoint, token string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	return oauthDo(req, out)
}

func oauthDo(req *http.Request, out any) error {
	req.Header.Set("User-Agent", "OllamaDeck")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d %s", req.URL.Host, res.StatusCode, strings.TrimSpace(string(b[:min(len(b), 200)])))
	}
	return json.Unmarshal(b, out)
}

func oauthExchange(ctx context.Context, provider, clientID, secret, redirect, code, verifier string) (*oauthProfile, error) {
	if code == "" {
		return nil, errors.New("no code")
	}
	ep := oauthEndpoints[provider]
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {clientID}, "client_secret": {secret}}
	if provider != "github" {
		form.Set("code_verifier", verifier)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
		Error       string `json:"error"`
	}
	if err := oauthPost(ctx, ep.Token, form, &tok); err != nil {
		return nil, err
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("token: %s", tok.Error)
	}
	p := &oauthProfile{}
	switch provider {
	case "google":
		var info struct {
			Sub           string `json:"sub"`
			Email         string `json:"email"`
			EmailVerified bool   `json:"email_verified"`
			Name          string `json:"name"`
		}
		if err := oauthGet(ctx, ep.Info, tok.AccessToken, &info); err != nil {
			return nil, err
		}
		p.Subject, p.Email, p.EmailVerified, p.Name = info.Sub, info.Email, info.EmailVerified, info.Name
	case "github":
		var info struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Name  string `json:"name"`
		}
		if err := oauthGet(ctx, ep.Info, tok.AccessToken, &info); err != nil {
			return nil, err
		}
		p.Subject, p.Name = strconv.FormatInt(info.ID, 10), info.Name
		if p.Name == "" {
			p.Name = info.Login
		}
		var emails []struct {
			Email    string `json:"email"`
			Primary  bool   `json:"primary"`
			Verified bool   `json:"verified"`
		}
		if oauthGet(ctx, ep.Emails, tok.AccessToken, &emails) == nil {
			for _, e := range emails {
				if e.Primary && e.Verified {
					p.Email, p.EmailVerified = e.Email, true
				}
			}
		}
	case "line":
		// the verify endpoint checks the ID token's signature, audience and expiry for us
		var info struct {
			Sub   string `json:"sub"`
			Name  string `json:"name"`
			Email string `json:"email"`
			Error string `json:"error"`
		}
		if err := oauthPost(ctx, ep.Verify, url.Values{"id_token": {tok.IDToken}, "client_id": {clientID}}, &info); err != nil {
			return nil, err
		}
		// LINE only returns an email the user agreed to share, and LINE has verified it
		p.Subject, p.Name, p.Email, p.EmailVerified = info.Sub, info.Name, info.Email, info.Email != ""
	default:
		return nil, errors.New("unknown provider")
	}
	return p, nil
}
