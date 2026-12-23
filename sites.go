// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Separate domains for the admin panel and the customer site. Both are the same listener; the
// host name of a request decides what it may reach:
//   - customer domain: only customer pages and APIs; admin APIs do not exist, admins cannot sign in
//   - admin domain, server IP, localhost: only admins can sign in; no sign-up, no OAuth
//   - any other name: refused (payment callbacks excepted, they are verified by signature)
// Nothing changes until the first customer domain is set, so an upgraded server keeps working.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

type siteKind int

const (
	siteAll     siteKind = iota // not separated: everything on every host
	siteAdmin                   // management only
	siteUser                    // customers only
	siteUnknown                 // separated, but this host name is not registered
)

func (s siteKind) String() string { return [...]string{"all", "admin", "user", "unknown"}[s] }

// allows reports whether an account with this role may be signed in on the site.
func (s siteKind) allows(role string) bool {
	switch s {
	case siteAll:
		return true
	case siteAdmin:
		return role == "admin"
	case siteUser:
		return role != "admin"
	}
	return false
}

// SiteConfig (setting "sites") holds the names that are not known from the tunnel or 域名直连,
// e.g. behind the owner's own nginx.
type SiteConfig struct {
	Off        bool     `json:"off"` // keep the domains but do not separate
	AdminHosts []string `json:"admin_hosts"`
	UserHosts  []string `json:"user_hosts"`
}

type siteHost struct {
	Host   string `json:"host"`
	Role   string `json:"role"`   // admin | user
	Source string `json:"source"` // tunnel | domain | manual
	URL    string `json:"url"`
}

type siteMap struct {
	split bool // separation is in force
	off   bool
	hosts []siteHost
	quick string // host of the temporary panel address
}

type siteCache struct {
	mu     sync.Mutex
	val    siteMap
	at     time.Time
	loaded bool
}

const siteCacheTTL = 2 * time.Second // so that "ollamadeck reset-sites" reaches the running service

func (a *App) invalidateSites() {
	a.siteCache.mu.Lock()
	a.siteCache.at = time.Time{}
	a.siteCache.mu.Unlock()
}

// sites collects every registered panel host name.
func (a *App) sites() (siteMap, error) {
	c := &a.siteCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < siteCacheTTL {
		return c.val, nil
	}
	var sc SiteConfig
	a.getSettingJSON("sites", &sc)
	m, err := a.buildSites(sc)
	if err != nil {
		if c.loaded { // keep the last known separation rather than dropping it
			return c.val, nil
		}
		return m, err
	}
	c.val, c.at, c.loaded = m, time.Now(), true
	return m, nil
}

// buildSites puts the names from the tunnel, 域名直连 and sc together.
func (a *App) buildSites(sc SiteConfig) (siteMap, error) {
	var m siteMap
	add := func(host, role, source, port string) {
		host = normHost(host)
		if host == "" || slices.ContainsFunc(m.hosts, func(h siteHost) bool { return h.Host == host && h.Role == role }) {
			return
		}
		m.hosts = append(m.hosts, siteHost{Host: host, Role: role, Source: source, URL: "https://" + host + port})
	}
	// a direct query first: getSetting hides database errors
	rows, err := a.db.Query(`SELECT host,target FROM domains WHERE target IN ('panel','user') ORDER BY id`)
	if err != nil {
		return m, err
	}
	type dom struct{ host, target string }
	var doms []dom
	for rows.Next() {
		var d dom
		if err := rows.Scan(&d.host, &d.target); err != nil {
			rows.Close()
			return m, err
		}
		doms = append(doms, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return m, err
	}
	if c, ok := a.tunnel.config(); ok {
		add(c.UserHostname, "user", "tunnel", "")
		add(c.PanelHostname, "admin", "tunnel", "")
	}
	port := ""
	hp, _ := a.direct.ports()
	if _, p, err := net.SplitHostPort(hp); err == nil && p != "" && p != "443" {
		port = ":" + p
	}
	for _, d := range doms {
		role := "admin"
		if d.target == "user" {
			role = "user"
		}
		add(d.host, role, "domain", port)
	}
	for _, h := range sc.UserHosts {
		add(h, "user", "manual", "")
	}
	for _, h := range sc.AdminHosts {
		add(h, "admin", "manual", "")
	}
	m.off = sc.Off
	m.split = !sc.Off && len(m.byRole("user")) > 0
	if u, err := url.Parse(a.quick.panelURL()); err == nil {
		m.quick = normHost(u.Host)
	}
	return m, nil
}

func (m siteMap) byRole(role string) []siteHost {
	var out []siteHost
	for _, h := range m.hosts {
		if h.Role == role {
			out = append(out, h)
		}
	}
	return out
}

func (m siteMap) has(host, role string) bool {
	return slices.ContainsFunc(m.hosts, func(h siteHost) bool { return h.Host == host && h.Role == role })
}

// kind decides what a host name may reach. A name registered for both counts as a customer domain.
func (m siteMap) kind(host string) siteKind {
	switch {
	case !m.split:
		return siteAll
	case m.has(host, "user"):
		return siteUser
	case m.has(host, "admin"), isLocalName(host), m.quick != "" && host == m.quick:
		return siteAdmin
	}
	return siteUnknown
}

// customerURL is the base of links and callbacks for customers: the configured address when it is
// a customer domain, else the first customer domain.
func (m siteMap) customerURL(configured string) string {
	if !m.split {
		return configured
	}
	if u, err := url.Parse(strings.TrimSpace(configured)); err == nil && m.has(normHost(u.Host), "user") {
		return configured
	}
	return m.byRole("user")[0].URL
}

// normHost lower-cases a Host header or a typed host name and removes the port.
func normHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if x, _, err := net.SplitHostPort(h); err == nil {
		h = x
	}
	return strings.TrimSuffix(strings.Trim(h, "[]"), ".")
}

// isLocalName: the server's IP address, localhost and LAN names always lead to the admin side,
// so a mistake with the domains never locks the owner out.
func isLocalName(h string) bool {
	if net.ParseIP(strings.SplitN(h, "%", 2)[0]) != nil || !strings.Contains(h, ".") {
		return true
	}
	for _, s := range []string{".local", ".lan", ".internal", ".home.arpa", ".localhost"} {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	return false
}

type siteCtxKey struct{}

func siteOf(r *http.Request) siteKind {
	k, _ := r.Context().Value(siteCtxKey{}).(siteKind)
	return k
}

// isPayCallback: requests from payment providers. They prove themselves by signature, and the
// address registered at the provider may still be an older one.
func isPayCallback(p string) bool {
	return p == "/panel/api/billing/stripe/webhook" || strings.HasPrefix(p, "/panel/api/billing/pay/") ||
		strings.HasPrefix(p, "/panel/api/billing/return/") // only redirects the customer back
}

// siteGate attaches the site to the request and refuses unknown host names.
func (a *App) siteGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, err := a.sites()
		if err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		k := m.kind(normHost(r.Host))
		if k == siteUnknown && !isPayCallback(r.URL.Path) {
			http.Error(w, "This domain is not set up.\n\nAdministrator: open the panel by the server's IP address and add this domain, or run on the server: sudo ollamadeck reset-sites", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), siteCtxKey{}, k)))
	})
}

// adminOnly hides a management endpoint on the customer domain, before any sign-in check.
func adminOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if k := siteOf(r); k == siteUser || k == siteUnknown {
			writeErr(w, 404, "接口不存在")
			return
		}
		h(w, r)
	}
}

// customerOnly hides sign-up and OAuth on the admin domain.
func customerOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if k := siteOf(r); k == siteAdmin || k == siteUnknown {
			writeErr(w, 404, "接口不存在")
			return
		}
		h(w, r)
	}
}

func (a *App) userRole(uid int64) string {
	var role string
	a.db.QueryRow(`SELECT role FROM users WHERE id=?`, uid).Scan(&role)
	return role
}

// customerBase is the customer domain while the sites are separated, else "".
func (a *App) customerBase() string {
	m, err := a.sites()
	if err != nil || !m.split {
		return ""
	}
	return a.portal().PublicURL
}

// adminBase is the registered admin domain for links in mails: the one in use, else the first.
// The Host header alone is not trusted, since any IP address in it counts as the admin side.
func (a *App) adminBase(r *http.Request) string {
	m, err := a.sites()
	if err != nil {
		return ""
	}
	hosts, cur := m.byRole("admin"), normHost(r.Host)
	for _, h := range hosts {
		if h.Host == cur {
			return h.URL
		}
	}
	if len(hosts) > 0 {
		return hosts[0].URL
	}
	return ""
}

// requestBase is the address the visitor is using right now.
func requestBase(r *http.Request) string {
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// ---------- changing the domains ----------

// checkPanelHost says why host cannot get this role. Nothing may turn the address the admin is
// using into something else.
func (a *App) checkPanelHost(r *http.Request, host, role string) error {
	m, err := a.sites()
	if err != nil {
		return err
	}
	return a.checkHostIn(m, r, host, role)
}

func (a *App) checkHostIn(m siteMap, r *http.Request, host, role string) error {
	host = normHost(host)
	if host == "" {
		return nil
	}
	if role != "api" {
		var n int
		a.db.QueryRow(`SELECT COUNT(*) FROM domains WHERE host=? AND target='api'`, host).Scan(&n)
		if c, ok := a.tunnel.config(); n > 0 || (ok && normHost(c.Hostname) == host) {
			return fmt.Errorf("%s 已经用作 API 域名", host)
		}
	}
	return a.checkRoles(m, r, host, role)
}

func (a *App) checkRoles(m siteMap, r *http.Request, host, role string) error {
	if role != "admin" && host == normHost(r.Host) {
		return fmt.Errorf("你现在正用 %s 打开后台，改掉它会把自己锁在外面。请先绑定另一个后台域名，或用服务器 IP 打开后台，再来修改", host)
	}
	if role == "user" && m.has(host, "admin") {
		return fmt.Errorf("%s 已经是后台域名。用户端需要另一个域名；想把它改给用户端用，请先给后台换一个新域名", host)
	}
	if role == "admin" && m.has(host, "user") {
		return fmt.Errorf("%s 已经是用户端域名，后台需要另一个域名", host)
	}
	return nil
}

func siteRole(target string) string {
	if target == "panel" {
		return "admin"
	}
	return target // api | user
}

// checkDomainTarget is checkPanelHost for a 域名直连 entry that changes sides: its own present
// role does not count as a conflict.
func (a *App) checkDomainTarget(r *http.Request, id int64, host, target string) error {
	var cur string
	a.db.QueryRow(`SELECT target FROM domains WHERE id=?`, id).Scan(&cur)
	if cur == target {
		return nil
	}
	m, err := a.sites()
	if err != nil {
		return err
	}
	m.hosts = slices.DeleteFunc(slices.Clone(m.hosts), func(h siteHost) bool { return h.Source == "domain" && h.Host == host })
	if c, ok := a.tunnel.config(); ok && target != "api" && normHost(c.Hostname) == host {
		return fmt.Errorf("%s 已经用作 API 域名", host)
	}
	return a.checkRoles(m, r, host, siteRole(target))
}

// keepCurrentHost registers the name the admin is using right now as an admin domain when the
// separation would otherwise refuse it (e.g. it reaches the panel through the owner's nginx).
func (a *App) keepCurrentHost(r *http.Request) error {
	a.invalidateSites()
	m, err := a.sites()
	if err != nil {
		return err
	}
	host := normHost(r.Host)
	if m.kind(host) != siteUnknown {
		return nil
	}
	var sc SiteConfig
	a.getSettingJSON("sites", &sc)
	sc.AdminHosts = append(sc.AdminHosts, host)
	return a.setSettingJSON("sites", sc)
}

// restoredSites runs after a backup was restored: the domains now come from the backup, which may be
// from another server. The address in use must keep working, and the admin has to know what changed.
func (a *App) restoredSites(r *http.Request, before siteMap) []string {
	if err := a.keepCurrentHost(r); err != nil {
		return []string{"检查域名设置失败：" + err.Error()}
	}
	a.invalidateSites()
	m, err := a.sites()
	if err != nil {
		return []string{"检查域名设置失败：" + err.Error()}
	}
	switch {
	case before.split && !m.split:
		return []string{"这份备份里后台和用户端没有分离，现在所有域名都能打开后台。需要分离时，请到「外网访问」重新设置用户端域名。"}
	case m.kind(normHost(r.Host)) == siteUser:
		return []string{"你正在用的 " + normHost(r.Host) + " 在这份备份里是用户端域名，不能再从这里登录后台。请用后台域名或服务器 IP 打开后台。"}
	case !before.split && m.split:
		return []string{"这份备份里后台和用户端使用不同的域名，现在已按备份分离。请到「外网访问」核对域名是否已经指向这台服务器。"}
	}
	return nil
}

func cleanHosts(in []string) ([]string, error) {
	out := []string{}
	for _, h := range in {
		h = strings.TrimSpace(h)
		if u, err := url.Parse(h); err == nil && u.Host != "" {
			h = u.Host
		}
		h = normHost(h)
		if h == "" || slices.Contains(out, h) {
			continue
		}
		if !reHost(h) || net.ParseIP(h) != nil {
			return nil, fmt.Errorf("域名格式错误：%s（填完整域名，例如 app.example.com）", h)
		}
		out = append(out, h)
	}
	return out, nil
}

// ---------- admin API ----------

func (a *App) hSitesGet(w http.ResponseWriter, r *http.Request) {
	m, err := a.sites()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var sc SiteConfig
	a.getSettingJSON("sites", &sc)
	var raw struct {
		PublicURL string `json:"public_url"`
	}
	a.getSettingJSON("portal", &raw)
	pc := a.portal()
	callbacks := []map[string]string{}
	for _, p := range []struct{ id, name string }{{"google", "Google"}, {"github", "GitHub"}, {"line", "LINE"}} {
		if c := pc.provider(p.id); c.Enabled && c.ClientID != "" {
			callbacks = append(callbacks, map[string]string{"name": p.name, "url": a.baseURL(r) + "/panel/api/auth/oauth/" + p.id + "/callback"})
		}
	}
	if pc.stripeReady() {
		callbacks = append(callbacks, map[string]string{"name": "Stripe Webhook", "url": a.baseURL(r) + "/panel/api/billing/stripe/webhook"})
	}
	// admins who only ever used a third-party login need a password for the admin domain
	noPass := []string{}
	if rows, err := a.db.Query(`SELECT username FROM users WHERE role='admin' AND disabled=0 AND password_hash='!' ORDER BY id`); err == nil {
		for rows.Next() {
			var u string
			rows.Scan(&u)
			noPass = append(noPass, u)
		}
		rows.Close()
	}
	hosts := m.hosts
	if hosts == nil {
		hosts = []siteHost{}
	}
	writeJSON(w, 200, map[string]any{
		"split": m.split, "off": m.off, "hosts": hosts, "current_host": normHost(r.Host),
		"admin_hosts": append([]string{}, sc.AdminHosts...), "user_hosts": append([]string{}, sc.UserHosts...),
		"public_url": pc.PublicURL, "old_public_url": raw.PublicURL, "callbacks": callbacks, "admins_without_password": noPass,
	})
}

func (a *App) hSitesSave(w http.ResponseWriter, r *http.Request) {
	var in SiteConfig
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var err error
	if in.AdminHosts, err = cleanHosts(in.AdminHosts); err == nil {
		in.UserHosts, err = cleanHosts(in.UserHosts)
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	for _, h := range in.UserHosts {
		if slices.Contains(in.AdminHosts, h) {
			writeErr(w, 400, h+" 不能同时是后台域名和用户端域名")
			return
		}
	}
	// check against the names that stay when these two lists are replaced
	rest, err := a.buildSites(SiteConfig{})
	for _, h := range in.UserHosts {
		if err == nil {
			err = a.checkHostIn(rest, r, h, "user")
		}
	}
	for _, h := range in.AdminHosts {
		if err == nil {
			err = a.checkHostIn(rest, r, h, "admin")
		}
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	next, err := a.buildSites(in)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if cur := normHost(r.Host); next.kind(cur) == siteUnknown { // never lock out the address in use
		in.AdminHosts = append(in.AdminHosts, cur)
	}
	if err := a.setSettingJSON("sites", in); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "sites_save", "", in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hSitesTest opens a registered domain from outside and checks that it reaches the right side.
func (a *App) hSitesTest(w http.ResponseWriter, r *http.Request) {
	var in struct{ Host string }
	readJSON(r, &in)
	m, err := a.sites()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	i := slices.IndexFunc(m.hosts, func(h siteHost) bool { return h.Host == normHost(in.Host) })
	if i < 0 {
		writeErr(w, 404, "这个域名还没有保存")
		return
	}
	ok, msg := testSite(r.Context(), m.hosts[i], m.split)
	writeJSON(w, 200, map[string]any{"ok": ok, "message": msg})
}

func testSite(ctx context.Context, h siteHost, split bool) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", h.URL+"/panel/api/setup/status", nil)
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("User-Agent", "OllamaDeck/"+Version+" (panel self-test)")
	resp, err := shortHTTP.Do(req)
	if err != nil {
		return false, "请求失败: " + err.Error() + "（DNS 刚创建时可能要等 1–2 分钟）"
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		NeedsSetup *bool  `json:"needs_setup"`
		Site       string `json:"site"`
	}
	json.Unmarshal(b, &out)
	switch {
	case out.NeedsSetup == nil:
		if kind, ray := cfBlock(resp, b); kind != "" {
			return false, cfBlockAdvice(h.Host, kind, ray, false)
		}
		return false, fmt.Sprintf("返回 %d，不是 OllamaDeck 的页面。确认这个域名转发到面板端口", resp.StatusCode)
	case !split:
		return true, "可以访问（还没有分离，后台和用户端都能打开）"
	case out.Site != h.Role:
		return false, "能打开，但到达面板时域名被改掉了，分离没有生效。反向代理要保留原始域名（nginx 加 proxy_set_header Host $host；Cloudflare 隧道不要设置 HTTP Host Header）"
	case h.Role == "user":
		return true, "正常：这个域名只能打开用户端"
	}
	return true, "正常：这个域名只允许管理员登录"
}
