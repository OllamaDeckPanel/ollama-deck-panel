// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Direct domains: a domain whose DNS A/AAAA record points at this server is served over HTTPS
// on this machine (default :443), routed by SNI to the API gateway or the panel.
// Certificates: Let's Encrypt (free, automatic via HTTP-01 on :80 or TLS-ALPN-01 on :443),
// Cloudflare Origin CA (free, 15 years, for orange-cloud domains), or an uploaded certificate.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

type Domain struct {
	ID        int64  `json:"id"`
	Host      string `json:"host"`
	Target    string `json:"target"`    // api | panel | user (customer site)
	CertMode  string `json:"cert_mode"` // acme | cf_origin | custom
	CertPEM   string `json:"-"`
	KeyEnc    string `json:"-"`
	ExpiresAt int64  `json:"expires_at"`
	LastError string `json:"last_error"`
	CreatedAt int64  `json:"created_at"`
}

type DirectServer struct {
	app      *App
	mu       sync.Mutex
	https    *http.Server
	http     *http.Server
	httpsErr string
	httpErr  string
	certs    map[string]*tls.Certificate // host -> loaded custom/origin cert
	domains  map[string]Domain
	acme     *autocert.Manager
}

var cfNets = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range strings.Fields(`173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18
	108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17 162.158.0.0/15 104.16.0.0/13
	104.24.0.0/14 172.64.0.0/13 131.0.72.0/22 2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32
	2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32`) {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// isCloudflareIP reports whether ip is in Cloudflare's published edge ranges.
func isCloudflareIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range cfNets {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// trustCFHeader: CF-Connecting-IP is believed from loopback (cloudflared) or, on the direct
// HTTPS entry, from a Cloudflare edge address (orange-cloud domain).
func trustCFHeader(r *http.Request, remote netip.Addr) bool {
	if remote.IsLoopback() {
		return true
	}
	return r.Context().Value(directCtxKey{}) != nil && isCloudflareIP(remote)
}

type directCtxKey struct{}

func (ds *DirectServer) load() error {
	rows, err := ds.app.db.Query(`SELECT id,host,target,cert_mode,cert_pem,key_enc,expires_at,last_error,created_at FROM domains ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	doms := map[string]Domain{}
	certs := map[string]*tls.Certificate{}
	for rows.Next() {
		var d Domain
		if err := rows.Scan(&d.ID, &d.Host, &d.Target, &d.CertMode, &d.CertPEM, &d.KeyEnc, &d.ExpiresAt, &d.LastError, &d.CreatedAt); err != nil {
			return err
		}
		doms[d.Host] = d
		if d.CertMode != "acme" && d.CertPEM != "" {
			key, err := ds.app.decrypt(d.KeyEnc)
			if err == nil {
				if c, err := tls.X509KeyPair([]byte(d.CertPEM), []byte(key)); err == nil {
					certs[d.Host] = &c
				}
			}
		}
	}
	ds.mu.Lock()
	ds.domains, ds.certs = doms, certs
	ds.mu.Unlock()
	ds.app.invalidateSites()
	return rows.Err()
}

func (ds *DirectServer) list() []Domain {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	out := []Domain{}
	for _, d := range ds.domains {
		out = append(out, d)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID < out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (ds *DirectServer) ports() (string, string) {
	hp := ds.app.getSetting("direct_https_addr")
	if hp == "" {
		hp = ":443"
	}
	p := ds.app.getSetting("direct_http_addr")
	if p == "" {
		p = ":80"
	}
	if p == "off" {
		p = ""
	}
	return hp, p
}

func (ds *DirectServer) manager() *autocert.Manager {
	if ds.acme != nil {
		return ds.acme
	}
	dir := filepath.Join(ds.app.cfg.DataDir, "acme")
	os.MkdirAll(dir, 0o700)
	m := &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		Cache:  autocert.DirCache(dir),
		Email:  ds.app.getSetting("acme_email"),
		HostPolicy: func(_ context.Context, host string) error {
			ds.mu.Lock()
			d, ok := ds.domains[strings.ToLower(host)]
			ds.mu.Unlock()
			if !ok || d.CertMode != "acme" {
				return fmt.Errorf("域名 %s 没有在 OllamaDeck 里添加为自动证书", host)
			}
			return nil
		},
	}
	if u := os.Getenv("OLLAMADECK_ACME_URL"); u != "" { // e.g. Let's Encrypt staging, for tests
		m.Client = &acme.Client{DirectoryURL: u}
	}
	ds.acme = m
	return m
}

func (ds *DirectServer) getCert(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	host := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
	ds.mu.Lock()
	d, ok := ds.domains[host]
	c := ds.certs[host]
	ds.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("未知域名 %q", host)
	}
	if d.CertMode == "acme" {
		cert, err := ds.manager().GetCertificate(hello)
		if err != nil {
			ds.setError(host, "申请/续期证书失败: "+err.Error())
		} else if cert != nil && cert.Leaf != nil && cert.Leaf.NotAfter.Unix() != d.ExpiresAt {
			ds.setExpiry(host, cert.Leaf.NotAfter.Unix())
		}
		return cert, err
	}
	if c == nil {
		return nil, fmt.Errorf("域名 %s 还没有证书", host)
	}
	return c, nil
}

func (ds *DirectServer) setError(host, msg string) {
	ds.mu.Lock()
	d, ok := ds.domains[host]
	if ok && d.LastError != msg {
		d.LastError = msg
		ds.domains[host] = d
	}
	ds.mu.Unlock()
	if ok {
		ds.app.db.Exec(`UPDATE domains SET last_error=? WHERE host=?`, msg, host)
	}
}

func (ds *DirectServer) setExpiry(host string, exp int64) {
	ds.mu.Lock()
	if d, ok := ds.domains[host]; ok {
		d.ExpiresAt, d.LastError = exp, ""
		ds.domains[host] = d
	}
	ds.mu.Unlock()
	ds.app.db.Exec(`UPDATE domains SET expires_at=?, last_error='' WHERE host=?`, exp, host)
}

// handler routes by Host to the gateway or the panel.
func (ds *DirectServer) handler() http.Handler {
	api := ds.app.gatewayHandler(EntryTunnel)
	panel := ds.app.panelHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		ds.mu.Lock()
		d, ok := ds.domains[host]
		ds.mu.Unlock()
		if !ok {
			http.Error(w, "unknown host", http.StatusMisdirectedRequest)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), directCtxKey{}, true))
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		if d.Target == "panel" || d.Target == "user" {
			panel.ServeHTTP(w, r)
		} else {
			api.ServeHTTP(w, r)
		}
	})
}

// apply starts or stops the listeners to match the domain list.
func (ds *DirectServer) apply() {
	if err := ds.load(); err != nil {
		log.Printf("domains: %v", err)
	}
	ds.mu.Lock()
	n := len(ds.domains)
	hasACME := false
	for _, d := range ds.domains {
		if d.CertMode == "acme" {
			hasACME = true
		}
	}
	ds.mu.Unlock()
	ds.stop()
	if n == 0 {
		return
	}
	hp, p := ds.ports()
	tlsCfg := &tls.Config{GetCertificate: ds.getCert, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1", acme.ALPNProto}}
	hs := &http.Server{Addr: hp, Handler: ds.handler(), TLSConfig: tlsCfg, ReadHeaderTimeout: 15 * time.Second}
	ln, err := net.Listen("tcp", hp)
	ds.mu.Lock()
	ds.httpsErr = ""
	ds.httpErr = ""
	if err != nil {
		ds.httpsErr = portErr(hp, err)
	} else {
		ds.https = hs
		go hs.ServeTLS(ln, "", "")
	}
	ds.mu.Unlock()
	if p == "" {
		return
	}
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		ds.mu.Lock()
		_, ok := ds.domains[strings.ToLower(host)]
		ds.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, port, _ := net.SplitHostPort(hp); port != "" && port != "443" {
			host += ":" + port
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
	var h http.Handler = redirect
	if hasACME {
		h = ds.manager().HTTPHandler(redirect)
	}
	s := &http.Server{Addr: p, Handler: h, ReadHeaderTimeout: 15 * time.Second}
	ln2, err := net.Listen("tcp", p)
	ds.mu.Lock()
	if err != nil {
		ds.httpErr = portErr(p, err)
	} else {
		ds.http = s
		go s.Serve(ln2)
	}
	ds.mu.Unlock()
}

func portErr(addr string, err error) string {
	msg := fmt.Sprintf("监听 %s 失败: %v", addr, err)
	switch {
	case strings.Contains(err.Error(), "permission denied"):
		msg += "。低于 1024 的端口需要权限：重新运行 install.sh（会给服务加上 CAP_NET_BIND_SERVICE），或在下方改用 8443 之类的端口"
	case strings.Contains(err.Error(), "address already in use"):
		msg += "。端口被其他程序（如 nginx/caddy）占用：停掉它，或改用其他端口"
	}
	return msg
}

func (ds *DirectServer) stop() {
	ds.mu.Lock()
	a, b := ds.https, ds.http
	ds.https, ds.http = nil, nil
	ds.mu.Unlock()
	for _, s := range []*http.Server{a, b} {
		if s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			s.Shutdown(ctx)
			cancel()
		}
	}
}

// ---------- certificates ----------

func parseCertKey(certPEM, keyPEM string) (int64, []string, error) {
	c, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		return 0, nil, fmt.Errorf("证书和私钥不匹配或格式错误: %w", err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return 0, nil, err
	}
	return leaf.NotAfter.Unix(), leaf.DNSNames, nil
}

func certCovers(names []string, host string) bool {
	for _, n := range names {
		n = strings.ToLower(n)
		if n == host {
			return true
		}
		if strings.HasPrefix(n, "*.") && strings.Count(host, ".") == strings.Count(n, ".") && strings.HasSuffix(host, n[1:]) {
			return true
		}
	}
	return false
}

// cfOriginCert asks Cloudflare's Origin CA for a 15-year certificate for host.
func (a *App) cfOriginCert(ctx context.Context, token, host string) (certPEM, keyPEM string, exp int64, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}}, k)
	if err != nil {
		return
	}
	csr := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))
	var out struct {
		Certificate string `json:"certificate"`
	}
	if err = cfAPI(ctx, token, "POST", "/certificates", map[string]any{
		"csr": csr, "hostnames": []string{host}, "request_type": "origin-ecc", "requested_validity": 5475,
	}, &out); err != nil {
		err = fmt.Errorf("Cloudflare Origin CA 申请失败（API Token 需要 Zone → SSL and Certificates → Edit 权限）: %w", err)
		return
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	certPEM = out.Certificate
	exp, _, err = parseCertKey(certPEM, keyPEM)
	return
}

// ---------- DNS check ----------

type DNSCheck struct {
	Host      string   `json:"host"`
	Resolved  []string `json:"resolved"`
	ServerIPs []string `json:"server_ips"`
	Proxied   bool     `json:"proxied"` // resolves to Cloudflare edge (orange cloud)
	OK        bool     `json:"ok"`
	Message   string   `json:"message"`
}

// publicIPs returns this server's public addresses (via Cloudflare's trace endpoint) plus local ones.
func publicIPs(ctx context.Context) []string {
	seen := map[string]bool{}
	var out []string
	for _, u := range []string{"https://1.1.1.1/cdn-cgi/trace", "https://[2606:4700:4700::1111]/cdn-cgi/trace"} {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		req, _ := http.NewRequestWithContext(cctx, "GET", u, nil)
		if resp, err := shortHTTP.Do(req); err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			for _, l := range strings.Split(string(b), "\n") {
				if ip, ok := strings.CutPrefix(l, "ip="); ok && !seen[ip] {
					seen[ip] = true
					out = append(out, ip)
				}
			}
		}
		cancel()
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.IsGlobalUnicast() && !n.IP.IsPrivate() && !seen[n.IP.String()] {
				seen[n.IP.String()] = true
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func checkDNS(ctx context.Context, host string) DNSCheck {
	r := DNSCheck{Host: host, Resolved: []string{}, ServerIPs: publicIPs(ctx)}
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(cctx, host)
	if err != nil {
		r.Message = "解析失败: " + err.Error() + "。请先在 DNS 服务商处添加 A 记录指向本机公网 IP"
		return r
	}
	cf := 0
	match := false
	for _, ip := range ips {
		r.Resolved = append(r.Resolved, ip.IP.String())
		if a, ok := netip.AddrFromSlice(ip.IP); ok && isCloudflareIP(a) {
			cf++
		}
		for _, s := range r.ServerIPs {
			if s == ip.IP.String() {
				match = true
			}
		}
	}
	switch {
	case cf > 0:
		r.Proxied, r.OK = true, true
		r.Message = "域名经过 Cloudflare 代理（橙色云）。建议用“Cloudflare 源站证书”，并把 Cloudflare 的 SSL/TLS 模式设为 Full (strict)；用 Let's Encrypt 也可以（:80 需要能被访问）"
	case match:
		r.OK = true
		r.Message = "解析正确，指向本机"
	case len(r.ServerIPs) == 0:
		r.Message = "已解析到 " + strings.Join(r.Resolved, ", ") + "，但无法获取本机公网 IP 做对比"
	default:
		r.Message = "解析到 " + strings.Join(r.Resolved, ", ") + "，但本机公网 IP 是 " + strings.Join(r.ServerIPs, ", ") + "。改好 DNS 后等几分钟再检查"
	}
	return r
}

// ---------- HTTP ----------

var reHost = func(h string) bool {
	if len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !reSub.MatchString(l) {
			return false
		}
	}
	return true
}

func (a *App) hDomains(w http.ResponseWriter, r *http.Request) {
	ds := a.direct
	ds.mu.Lock()
	he, pe := ds.httpsErr, ds.httpErr
	running := ds.https != nil
	ds.mu.Unlock()
	hp, p := ds.ports()
	writeJSON(w, 200, map[string]any{
		"domains": ds.list(), "https_addr": hp, "http_addr": p, "https_error": he, "http_error": pe,
		"running": running, "acme_email": a.getSetting("acme_email"),
		"has_cf_token": a.savedCFToken() != "",
	})
}

func (a *App) savedCFToken() string {
	if c, ok := a.tunnel.config(); ok && c.APITokenEnc != "" {
		if t, err := a.decrypt(c.APITokenEnc); err == nil {
			return t
		}
	}
	return ""
}

func (a *App) hDomainAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Host     string `json:"host"`
		Target   string `json:"target"`
		CertMode string `json:"cert_mode"`
		CertPEM  string `json:"cert_pem"`
		KeyPEM   string `json:"key_pem"`
		CFToken  string `json:"cf_token"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Host), "."))
	if !reHost(in.Host) {
		writeErr(w, 400, "域名格式错误，例如 api.example.com")
		return
	}
	if in.Target != "panel" && in.Target != "user" {
		in.Target = "api"
	}
	if err := a.checkPanelHost(r, in.Host, siteRole(in.Target)); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	d := Domain{Host: in.Host, Target: in.Target, CertMode: in.CertMode, CreatedAt: time.Now().Unix()}
	switch in.CertMode {
	case "acme":
	case "custom":
		exp, names, err := parseCertKey(in.CertPEM, in.KeyPEM)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if !certCovers(names, in.Host) {
			writeErr(w, 400, "证书不包含域名 "+in.Host+"（证书里的域名："+strings.Join(names, ", ")+"）")
			return
		}
		d.CertPEM, d.ExpiresAt = in.CertPEM, exp
		d.KeyEnc, _ = a.encrypt(in.KeyPEM)
	case "cf_origin":
		tok := strings.TrimSpace(in.CFToken)
		if tok == "" {
			tok = a.savedCFToken()
		}
		if tok == "" {
			writeErr(w, 400, "需要 Cloudflare API Token（SSL and Certificates: Edit 权限）")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		cp, kp, exp, err := a.cfOriginCert(ctx, tok, in.Host)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		d.CertPEM, d.ExpiresAt = cp, exp
		d.KeyEnc, _ = a.encrypt(kp)
	default:
		writeErr(w, 400, "证书类型错误")
		return
	}
	if _, err := a.db.Exec(`INSERT INTO domains(host,target,cert_mode,cert_pem,key_enc,expires_at,created_at) VALUES(?,?,?,?,?,?,?)`,
		d.Host, d.Target, d.CertMode, d.CertPEM, d.KeyEnc, d.ExpiresAt, d.CreatedAt); err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "这个域名已经添加过了")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "domain_add", d.Host, map[string]string{"target": d.Target, "cert": d.CertMode})
	a.direct.apply()
	a.keepCurrentHost(r)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDomainUpdate(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Target  string `json:"target"`
		CertPEM string `json:"cert_pem"`
		KeyPEM  string `json:"key_pem"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var host, mode string
	if err := a.db.QueryRow(`SELECT host,cert_mode FROM domains WHERE id=?`, id).Scan(&host, &mode); err != nil {
		writeErr(w, 404, "域名不存在")
		return
	}
	if in.Target == "api" || in.Target == "panel" || in.Target == "user" {
		if err := a.checkDomainTarget(r, id, host, in.Target); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		a.db.Exec(`UPDATE domains SET target=? WHERE id=?`, in.Target, id)
	}
	if in.CertPEM != "" {
		exp, names, err := parseCertKey(in.CertPEM, in.KeyPEM)
		if err != nil || !certCovers(names, host) {
			if err == nil {
				err = errors.New("证书不包含域名 " + host)
			}
			writeErr(w, 400, err.Error())
			return
		}
		ke, _ := a.encrypt(in.KeyPEM)
		a.db.Exec(`UPDATE domains SET cert_mode='custom', cert_pem=?, key_enc=?, expires_at=?, last_error='' WHERE id=?`, in.CertPEM, ke, exp, id)
	}
	a.audit(currentUser(r), panelIP(r), "domain_update", host, map[string]string{"target": in.Target})
	a.direct.apply()
	a.keepCurrentHost(r)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDomainDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var host string
	a.db.QueryRow(`SELECT host FROM domains WHERE id=?`, id).Scan(&host)
	a.db.Exec(`DELETE FROM domains WHERE id=?`, id)
	a.audit(currentUser(r), panelIP(r), "domain_delete", host, nil)
	a.direct.apply()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDomainSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		HTTPSAddr string `json:"https_addr"`
		HTTPAddr  string `json:"http_addr"`
		Email     string `json:"acme_email"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	norm := func(s string) (string, bool) {
		s = strings.TrimSpace(s)
		if s == "" || s == "off" {
			return s, true
		}
		if _, err := strconv.Atoi(s); err == nil {
			s = ":" + s
		}
		_, port, err := net.SplitHostPort(s)
		n, _ := strconv.Atoi(port)
		return s, err == nil && n > 0 && n < 65536
	}
	hp, ok1 := norm(in.HTTPSAddr)
	p, ok2 := norm(in.HTTPAddr)
	if !ok1 || !ok2 || hp == "off" {
		writeErr(w, 400, "端口格式错误，例如 443 或 0.0.0.0:8443")
		return
	}
	a.setSetting("direct_https_addr", hp)
	a.setSetting("direct_http_addr", p)
	a.setSetting("acme_email", strings.TrimSpace(in.Email))
	a.direct.acme = nil // pick up the new email
	a.audit(currentUser(r), panelIP(r), "domain_settings", "", in)
	a.direct.apply()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDomainCheck(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("host")))
	if !reHost(host) {
		writeErr(w, 400, "域名格式错误")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, 200, checkDNS(ctx, host))
}

// hDomainTest connects to the local HTTPS port with the domain as SNI and checks the certificate
// and the answer, without depending on hairpin NAT.
func (a *App) hDomainTest(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var host, target string
	if err := a.db.QueryRow(`SELECT host,target FROM domains WHERE id=?`, id).Scan(&host, &target); err != nil {
		writeErr(w, 404, "域名不存在")
		return
	}
	hp, _ := a.direct.ports()
	_, port, _ := net.SplitHostPort(hp)
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, "127.0.0.1:"+port)
		},
		TLSClientConfig: &tls.Config{ServerName: host},
	}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, Timeout: 60 * time.Second}
	path := "/health"
	if target != "api" {
		path = "/panel/api/setup/status"
	}
	resp, err := cl.Get("https://" + host + path)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "certificate") || strings.Contains(msg, "tls") {
			msg += "（自动证书第一次申请可能需要 10–60 秒，或 :80/:443 没有从公网放行；Cloudflare 源站证书只被 Cloudflare 信任，本地验证会报不受信任，这是正常的）"
		}
		writeJSON(w, 200, map[string]any{"ok": false, "message": msg})
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	exp := ""
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		exp = resp.TLS.PeerCertificates[0].NotAfter.Format("2006-01-02")
		a.direct.setExpiry(host, resp.TLS.PeerCertificates[0].NotAfter.Unix())
	}
	ok := resp.StatusCode == 200 && (strings.Contains(string(b), "ollamadeck") || strings.Contains(string(b), `"needs_setup"`))
	writeJSON(w, 200, map[string]any{"ok": ok, "message": fmt.Sprintf("HTTPS 正常，证书有效期到 %s，返回 %d", exp, resp.StatusCode)})
}

func isUniqueErr(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "unique") || strings.Contains(m, "duplicate key") || strings.Contains(m, "23505")
}
