// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Shared input checks and attempt limits used by the panel, the gateway and the root helper.

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ---------- passwords ----------

// pwSlots bounds parallel password hashing: each one takes 64 MB.
var pwSlots = make(chan struct{}, max(2, runtime.NumCPU()))

var dummyHash = "argon2id$" + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)

// checkPasswordOrDummy does the same work whether or not the account exists.
func checkPasswordOrDummy(found bool, hash, pw string) bool {
	if !found || strings.Count(hash, "$") != 2 {
		checkPassword(dummyHash, pw)
		return false
	}
	return checkPassword(hash, pw)
}

// ---------- failed attempts ----------

const (
	maxFailsIP      = 5  // per address
	maxFailsTOTP    = 5  // per user
	maxFailsAccount = 20 // per account name, over all addresses
	failMemory      = time.Hour
)

// failKey groups IPv6 clients by /64: one customer line usually has a whole /64.
func failKey(k string) string {
	ip, err := netip.ParseAddr(k)
	if err != nil {
		return k
	}
	ip = ip.Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.WithZone("").Prefix(64)
	return p.String()
}

func (f *failInfo) stale(now time.Time) bool {
	return now.After(f.until) && now.Sub(f.last) > failMemory
}

func (a *App) attemptsBlocked(key string) bool {
	v, ok := a.loginFail.Load(failKey(key))
	if !ok {
		return false
	}
	f := v.(*failInfo)
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Now().Before(f.until)
}

// recordFail counts a failed attempt; from the max-th on, the key is blocked for a growing time.
func (a *App) recordFail(key string, max int) {
	now := time.Now()
	v, loaded := a.loginFail.LoadOrStore(failKey(key), &failInfo{last: now})
	if !loaded && a.failSeen.Add(1)%1000 == 0 {
		a.loginFail.Range(func(k, v any) bool {
			f := v.(*failInfo)
			f.mu.Lock()
			old := f.stale(now)
			f.mu.Unlock()
			if old {
				a.loginFail.Delete(k)
			}
			return true
		})
	}
	f := v.(*failInfo)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stale(now) {
		f.count = 0
	}
	f.count++
	f.last = now
	if f.count >= max {
		f.until = now.Add(min(time.Duration(f.count-max+1)*2*time.Minute, 24*time.Hour))
	}
}

func (a *App) clearFails(key string) { a.loginFail.Delete(failKey(key)) }

func totpFailKey(uid int64) string { return "totp:" + strconv.FormatInt(uid, 10) }

func accountFailKey(name string) string { return "acct:" + sha256hex(normEmail(name)) }

// knownLoginIP: the user signed in from this address in the last 30 days, so the per-account
// limit must not keep them out while somebody else is guessing.
func (a *App) knownLoginIP(uid int64, ip string) bool {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE user_id=? AND action='login' AND ip=? AND ts>?`, uid, ip, time.Now().AddDate(0, 0, -30).Unix()).Scan(&n)
	return n > 0
}

// ---------- links in mails ----------

// linkBase is the panel address used in mails. Unlike baseURL it only ever returns an address
// this installation is configured with (or its own IP), never one that merely came with the request.
func (a *App) linkBase(r *http.Request) (string, bool) {
	if u := strings.TrimRight(strings.TrimSpace(a.portal().PublicURL), "/"); u != "" {
		return u, true
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = strings.Trim(r.Host, "[]"), ""
	}
	host = strings.ToLower(host)
	if n, err := strconv.Atoi(port); port != "" && (err != nil || n < 1 || n > 65535) {
		host, port = "", ""
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	own := func() string {
		h := host
		if strings.Contains(h, ":") {
			h = "[" + h + "]"
		}
		if port != "" {
			h += ":" + port
		}
		return scheme + "://" + h
	}
	if host == "localhost" || isOwnIP(host) {
		return own(), true
	}
	var known []string
	if c, ok := a.tunnel.config(); ok && c.PanelHostname != "" {
		known = append(known, "https://"+strings.ToLower(c.PanelHostname))
	}
	hp, _ := a.direct.ports()
	_, dport, _ := net.SplitHostPort(hp)
	for _, d := range a.direct.list() {
		if d.Target != "panel" {
			continue
		}
		u := "https://" + d.Host
		if dport != "" && dport != "443" {
			u += ":" + dport
		}
		known = append(known, u)
	}
	if q := a.quick.status()["panel"]; q.Running && q.URL != "" {
		known = append(known, strings.TrimRight(q.URL, "/"))
	}
	for _, k := range known {
		if u, err := url.Parse(k); err == nil && u.Hostname() == host {
			return k, true
		}
	}
	if len(known) > 0 {
		return known[0], true
	}
	return "", false
}

var errNoLinkBase = errors.New("没有配置面板的对外地址，无法生成邮件里的链接：请在「商用设置」填写对外地址")

func isOwnIP(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, _ := net.InterfaceAddrs()
	for _, x := range addrs {
		if n, ok := x.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// ---------- gateway requests ----------

var reBlobPath = regexp.MustCompile(`^/api/blobs/sha256[:-][0-9a-f]{64}$`)

// methodAllowed: every API path is used with fixed methods; anything else is refused here.
func methodAllowed(method, p string) bool {
	switch {
	case p == "/api/delete":
		return method == http.MethodDelete || method == http.MethodPost
	case strings.HasPrefix(p, "/api/blobs/"):
		return method == http.MethodHead || method == http.MethodPost
	case p == "/api/tags", p == "/api/version", p == "/api/ps", p == "/v1/models", strings.HasPrefix(p, "/v1/models/"):
		return method == http.MethodGet || method == http.MethodHead
	}
	return method == http.MethodPost
}

// gatewayFields are the top-level request fields the gateway itself acts on.
var gatewayFields = []string{"model", "name", "from", "source", "destination", "stream", "stream_options"}

// oddField returns a field that is spelled like one of gatewayFields except for upper/lower case.
// Such requests are refused, so that the gateway and the model server always read the same values.
func oddField(m map[string]any) string {
	for k := range m {
		for _, f := range gatewayFields {
			if k != f && strings.EqualFold(k, f) {
				return k
			}
		}
	}
	return ""
}

// clip shortens caller-supplied text before it is stored in a log.
func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

// ---------- files ----------

var reUnsafeName = regexp.MustCompile(`[^A-Za-z0-9._@-]+`)

// safeName makes a user-supplied string usable as part of a file name.
func safeName(s string) string {
	s = strings.TrimLeft(reUnsafeName.ReplaceAllString(s, "_"), ".")
	return clip(s, 64)
}

func attachment(name string) string {
	return "attachment; filename*=UTF-8''" + urlPathEscape(filepath.Base(name))
}

// writablePath returns the real location of p (links in parent directories resolved, the last
// element kept as it is) after checking that it may be changed.
func writablePath(p string) (string, error) {
	if err := checkWritable(p); err != nil {
		return "", err
	}
	p = filepath.Clean(p)
	dir, rest := filepath.Dir(p), filepath.Base(p)
	for { // the parents may not exist yet (mkdir -p)
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			p = filepath.Join(real, rest)
			break
		}
		if !os.IsNotExist(err) || dir == "/" {
			return "", err
		}
		if _, lerr := os.Lstat(dir); lerr == nil { // a link that points nowhere
			return "", err
		}
		dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest)
	}
	return p, checkWritable(p)
}

// writableTarget is writablePath for operations that follow a link in the last element too.
func writableTarget(p string) (string, error) {
	p, err := writablePath(p)
	if err != nil {
		return "", err
	}
	if _, lerr := os.Lstat(p); lerr != nil {
		return p, nil // new file
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return real, checkWritable(real)
}
