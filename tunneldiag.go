// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// One-click diagnosis and repair for "502 Bad Gateway" / "Unable to reach the origin service"
// on the Cloudflare tunnel. The usual causes are:
//   - the tunnel's ingress points to a port nothing listens on (e.g. 8090 while the gateway is on 8080)
//   - cloudflared runs in another container/host, where 127.0.0.1 is not this machine
//   - cloudflared is not running at all (that is 530/1033, not 502, but checked too)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type DiagCheck struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

type TunnelDiag struct {
	Checks    []DiagCheck `json:"checks"`
	Summary   string      `json:"summary"`
	CanRepair bool        `json:"can_repair"`
	Repairs   []string    `json:"repairs,omitempty"` // what repair() would do / did
}

// ingressFor builds the remotely-managed ingress for the API host and the optional admin and customer hosts.
func (tm *TunnelManager) ingressFor(apiHost string, panelHosts ...string) []map[string]any {
	ingress := []map[string]any{{"hostname": apiHost, "service": "http://" + localPanelAddr(tm.app.cfg.TunnelAddr), "originRequest": map[string]any{}}}
	for _, h := range panelHosts {
		if h != "" {
			ingress = append(ingress, map[string]any{"hostname": h, "service": "http://" + localPanelAddr(tm.app.cfg.PanelAddr)})
		}
	}
	return append(ingress, map[string]any{"service": "http_status:404"})
}

type ingressRule struct {
	Hostname string `json:"hostname"`
	Service  string `json:"service"`
}

// remoteIngress reads the ingress stored at Cloudflare (API mode only).
func (tm *TunnelManager) remoteIngress(ctx context.Context, c *TunnelConfig) ([]ingressRule, error) {
	tok, err := tm.app.decrypt(c.APITokenEnc)
	if err != nil || tok == "" {
		return nil, errors.New("没有保存 Cloudflare API Token")
	}
	var out struct {
		Config struct {
			Ingress []ingressRule `json:"ingress"`
		} `json:"config"`
	}
	if err := cfAPI(ctx, tok, "GET", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID+"/configurations", nil, &out); err != nil {
		return nil, err
	}
	return out.Config.Ingress, nil
}

// wantedService is what a hostname should point to on this machine.
func (tm *TunnelManager) wantedService(c *TunnelConfig, host string) string {
	switch {
	case strings.EqualFold(host, c.Hostname):
		return "http://" + localPanelAddr(tm.app.cfg.TunnelAddr)
	case host != "" && (strings.EqualFold(host, c.PanelHostname) || strings.EqualFold(host, c.UserHostname)):
		return "http://" + localPanelAddr(tm.app.cfg.PanelAddr)
	}
	return ""
}

func ingressMismatch(tm *TunnelManager, c *TunnelConfig, rules []ingressRule) []string {
	var bad []string
	seen := map[string]bool{}
	for _, r := range rules {
		want := tm.wantedService(c, r.Hostname)
		if want == "" {
			continue
		}
		seen[strings.ToLower(r.Hostname)] = true
		if !sameService(r.Service, want) {
			bad = append(bad, fmt.Sprintf("%s → %s（应为 %s）", r.Hostname, r.Service, want))
		}
	}
	for _, h := range []string{c.Hostname, c.PanelHostname, c.UserHostname} {
		if h != "" && !seen[strings.ToLower(h)] {
			bad = append(bad, h+" 没有入口规则")
		}
	}
	return bad
}

// sameService treats localhost and 127.0.0.1 as equal and ignores a trailing slash.
func sameService(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), "/")
		return strings.Replace(s, "://localhost:", "://127.0.0.1:", 1)
	}
	return norm(a) == norm(b)
}

// syncIngress rewrites the remote ingress when it does not match the local ports.
func (tm *TunnelManager) syncIngress(ctx context.Context) (bool, error) {
	c, ok := tm.config()
	if !ok || c.Mode != "api" || c.TunnelID == "" {
		return false, nil
	}
	rules, err := tm.remoteIngress(ctx, c)
	if err != nil {
		return false, err
	}
	if len(ingressMismatch(tm, c, rules)) == 0 {
		return false, nil
	}
	tok, _ := tm.app.decrypt(c.APITokenEnc)
	err = cfAPI(ctx, tok, "PUT", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID+"/configurations",
		map[string]any{"config": map[string]any{"ingress": tm.ingressFor(c.Hostname, c.PanelHostname, c.UserHostname)}}, nil)
	return err == nil, err
}

var (
	reOriginErr = regexp.MustCompile(`(?i)unable to reach the origin service|dial tcp ([0-9a-z.\[\]:-]+): connect: connection refused|no such host|i/o timeout`)
	reDialAddr  = regexp.MustCompile(`dial tcp ([0-9a-z.\[\]:_-]+?): `)
	reCfgLine   = regexp.MustCompile(`(?i)updated to new configuration`)
	reSvcPair   = regexp.MustCompile(`\\?"hostname\\?"\s*:\s*\\?"([^"\\]+)\\?"[^{}]*?\\?"service\\?"\s*:\s*\\?"([^"\\]+)\\?"`)
)

// logIngress parses the newest "Updated to new configuration" line of cloudflared (manual mode).
// The line looks like: ... config="{\"ingress\":[{\"hostname\":\"a.b\",\"service\":\"http://...\"}]}" version=3
func logIngress(logs []string) []ingressRule {
	for i := len(logs) - 1; i >= 0; i-- {
		l := logs[i]
		if !reCfgLine.MatchString(l) {
			continue
		}
		var cfg struct {
			Ingress []ingressRule `json:"ingress"`
		}
		if j := strings.Index(l, `config="`); j >= 0 {
			rest := l[j+len(`config=`):]
			if k := strings.LastIndex(rest, `}"`); k > 0 {
				if raw, err := strconv.Unquote(rest[:k+2]); err == nil && json.Unmarshal([]byte(raw), &cfg) == nil {
					return cfg.Ingress
				}
			}
		}
		if j := strings.Index(l, `{`); j >= 0 && json.Unmarshal([]byte(l[j:]), &cfg) == nil {
			return cfg.Ingress
		}
		var out []ingressRule
		for _, m := range reSvcPair.FindAllStringSubmatch(l, -1) {
			out = append(out, ingressRule{Hostname: m[1], Service: m[2]})
		}
		return out
	}
	return nil
}

// probe requests url and reports whether it looks like OllamaDeck.
func probe(ctx context.Context, url, marker string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := shortHTTP.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if strings.Contains(string(b), marker) {
		return true, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return false, fmt.Sprintf("HTTP %d，但不是 OllamaDeck 的响应（端口可能被别的程序占用）", resp.StatusCode)
}

func serviceAddr(svc string) string {
	s := strings.TrimPrefix(strings.TrimPrefix(svc, "http://"), "https://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

func isLoopbackAddr(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// diagnose runs every check; it never changes anything.
func (tm *TunnelManager) diagnose(ctx context.Context, public bool) TunnelDiag {
	d := TunnelDiag{}
	add := func(c DiagCheck) { d.Checks = append(d.Checks, c) }
	c, ok := tm.config()
	if !ok {
		add(DiagCheck{Key: "config", Title: "隧道配置", Status: "fail", Detail: "还没有绑定 Cloudflare 隧道"})
		d.Summary = "还没有绑定隧道"
		return d
	}
	st := tm.status(ctx)
	gw := localPanelAddr(tm.app.cfg.TunnelAddr)
	panel := localPanelAddr(tm.app.cfg.PanelAddr)

	// 1. cloudflared
	switch {
	case !st.Cloudflared:
		add(DiagCheck{Key: "cloudflared", Title: "cloudflared 程序", Status: "fail", Detail: "没有安装 cloudflared", Fix: "重新运行 install.sh，或把 cloudflared 放到 " + tm.app.cfg.Cloudflared})
	case !st.Running:
		add(DiagCheck{Key: "cloudflared", Title: "cloudflared 进程", Status: "fail", Detail: "cloudflared 没有在运行", Fix: "自动修复会重新启动它"})
		d.Repairs = append(d.Repairs, "重新启动 cloudflared")
	case !st.Connected:
		add(DiagCheck{Key: "cloudflared", Title: "cloudflared 连接", Status: "warn", Detail: "进程在运行，但日志里还没有 Registered tunnel connection（刚启动时要等几秒；一直没有则检查出站 7844 端口或 Token）"})
	default:
		add(DiagCheck{Key: "cloudflared", Title: "cloudflared 连接", Status: "ok", Detail: "已连上 Cloudflare 边缘节点"})
	}

	// 2. local origins
	if ok2, msg := probe(ctx, "http://"+gw+"/health", "ollamadeck"); ok2 {
		add(DiagCheck{Key: "gateway", Title: "API 网关 " + gw, Status: "ok", Detail: msg})
	} else {
		add(DiagCheck{Key: "gateway", Title: "API 网关 " + gw, Status: "fail", Detail: msg, Fix: "检查 /etc/ollamadeck/ollamadeck.env 里的 OLLAMADECK_TUNNEL_ADDR，并重启 ollamadeck"})
	}
	if c.PanelHostname != "" || c.UserHostname != "" {
		if ok2, msg := probe(ctx, "http://"+panel+"/panel/api/setup/status", `"needs_setup"`); ok2 {
			add(DiagCheck{Key: "panel", Title: "面板 " + panel, Status: "ok", Detail: msg})
		} else {
			add(DiagCheck{Key: "panel", Title: "面板 " + panel, Status: "fail", Detail: msg})
		}
	}

	// 3. ingress
	var rules []ingressRule
	src := ""
	if c.Mode == "api" && c.TunnelID != "" {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		r, err := tm.remoteIngress(cctx, c)
		cancel()
		if err != nil {
			add(DiagCheck{Key: "ingress", Title: "隧道入口规则", Status: "warn", Detail: "读取 Cloudflare 上的入口规则失败: " + err.Error()})
		} else {
			rules, src = r, "Cloudflare API"
		}
	} else {
		tm.mu.Lock()
		logs := append([]string(nil), tm.logs...)
		tm.mu.Unlock()
		rules, src = logIngress(logs), "cloudflared 日志"
		if rules == nil {
			add(DiagCheck{Key: "ingress", Title: "隧道入口规则", Status: "warn",
				Detail: "手动模式下没能从日志读到入口规则（重启隧道后再诊断一次）",
				Fix:    "在 Cloudflare 后台 → Zero Trust → Networks → Tunnels → Public Hostname，确认服务地址是 http://" + gw})
		}
	}
	if rules != nil {
		bad := ingressMismatch(tm, c, rules)
		if len(bad) == 0 {
			add(DiagCheck{Key: "ingress", Title: "隧道入口规则", Status: "ok", Detail: "来自" + src + "，转发地址和本机端口一致"})
		} else {
			chk := DiagCheck{Key: "ingress", Title: "隧道入口规则", Status: "fail", Detail: "来自" + src + "：" + strings.Join(bad, "；")}
			if c.Mode == "api" {
				chk.Fix = "自动修复会把入口规则改回本机端口"
				d.Repairs = append(d.Repairs, "更新 Cloudflare 上的入口规则")
			} else {
				aliases := tm.aliasCandidates(c, rules)
				if len(aliases) > 0 {
					chk.Fix = "可以在 Cloudflare 后台把服务地址改成 http://" + gw + "；或者用自动修复让本机额外监听 " + strings.Join(aliases, "、") + "（只监听 127.0.0.1）"
					d.Repairs = append(d.Repairs, "本机额外监听 "+strings.Join(aliases, "、"))
				} else {
					chk.Fix = "在 Cloudflare 后台把服务地址改成 http://" + gw
				}
			}
			add(chk)
		}
		for _, r := range rules {
			if tm.wantedService(c, r.Hostname) == "" || !strings.HasPrefix(r.Service, "http") {
				continue
			}
			if a := serviceAddr(r.Service); !isLoopbackAddr(a) {
				add(DiagCheck{Key: "remote_origin", Title: r.Hostname + " 转发到非本机地址", Status: "warn",
					Detail: r.Service + " 不是 127.0.0.1。cloudflared 在同一台机器时请用 127.0.0.1；在别的容器里运行时，127.0.0.1 指的是那个容器自己"})
			}
		}
	}

	// 4. origin errors in the recent cloudflared log
	tm.mu.Lock()
	n, targets := 0, map[string]bool{}
	from := len(tm.logs) - 200
	if from < 0 {
		from = 0
	}
	for _, l := range tm.logs[from:] {
		if reOriginErr.MatchString(l) {
			n++
			if m := reDialAddr.FindStringSubmatch(l); m != nil {
				targets[m[1]] = true
			}
		}
	}
	tm.mu.Unlock()
	if n > 0 {
		ts := []string{}
		for t := range targets {
			ts = append(ts, t)
		}
		det := fmt.Sprintf("最近日志里有 %d 次连不上源站", n)
		if len(ts) > 0 {
			det += "，目标 " + strings.Join(ts, "、")
		}
		add(DiagCheck{Key: "origin_errors", Title: "cloudflared 源站错误", Status: "warn", Detail: det + "（修复后旧日志仍会保留，以新的请求为准）"})
	}

	// 5. alias listeners already active
	if al := tm.app.aliasAddrs(); len(al) > 0 {
		add(DiagCheck{Key: "aliases", Title: "额外监听端口", Status: "ok", Detail: strings.Join(al, "、") + " 也转发到 API 网关"})
	}

	// 6. public request
	if public && c.Hostname != "" {
		t := tm.test(ctx)
		chk := DiagCheck{Key: "public", Title: "公网访问 https://" + c.Hostname, Detail: t.Message, Status: "ok"}
		if !t.OK {
			chk.Status = "fail"
			if t.CFBlocked != "" && t.CanAuto {
				chk.Fix = "点“一键放行 API”"
			}
		}
		add(chk)
	}

	d.CanRepair = len(d.Repairs) > 0
	fails := 0
	for _, x := range d.Checks {
		if x.Status == "fail" {
			fails++
		}
	}
	switch {
	case fails == 0:
		d.Summary = "没有发现问题"
	case d.CanRepair:
		d.Summary = fmt.Sprintf("发现 %d 个问题，可以自动修复：%s", fails, strings.Join(d.Repairs, "；"))
	default:
		d.Summary = fmt.Sprintf("发现 %d 个问题，请按提示处理", fails)
	}
	return d
}

// aliasCandidates lists loopback ports the manual-mode ingress points to that nothing serves.
func (tm *TunnelManager) aliasCandidates(c *TunnelConfig, rules []ingressRule) []string {
	var out []string
	for _, r := range rules {
		if !strings.EqualFold(r.Hostname, c.Hostname) {
			continue
		}
		a := serviceAddr(r.Service)
		if !isLoopbackAddr(a) || sameService("http://"+a, "http://"+localPanelAddr(tm.app.cfg.TunnelAddr)) {
			continue
		}
		_, port, _ := net.SplitHostPort(a)
		la := "127.0.0.1:" + port
		if l, err := net.Listen("tcp", la); err == nil {
			l.Close()
			out = append(out, la)
		}
	}
	return out
}

// repair fixes what diagnose found and can be fixed automatically.
func (tm *TunnelManager) repair(ctx context.Context) ([]string, error) {
	c, ok := tm.config()
	if !ok {
		return nil, errors.New("还没有绑定隧道")
	}
	var done []string
	if c.Mode == "api" {
		changed, err := tm.syncIngress(ctx)
		if err != nil {
			return done, fmt.Errorf("更新入口规则失败: %w", err)
		}
		if changed {
			done = append(done, "已把 Cloudflare 上的入口规则改为 http://"+localPanelAddr(tm.app.cfg.TunnelAddr))
		}
	} else {
		tm.mu.Lock()
		logs := append([]string(nil), tm.logs...)
		tm.mu.Unlock()
		if rules := logIngress(logs); rules != nil {
			for _, a := range tm.aliasCandidates(c, rules) {
				if err := tm.app.addAlias(a); err != nil {
					return done, err
				}
				done = append(done, "本机额外监听 "+a+"，转发到 API 网关")
			}
		}
	}
	tm.mu.Lock()
	running := tm.running
	tm.mu.Unlock()
	if !running {
		if err := tm.start(c); err != nil {
			done = append(done, "启动 cloudflared 失败: "+err.Error())
		} else {
			done = append(done, "已重新启动 cloudflared")
		}
	}
	if len(done) == 0 {
		done = append(done, "没有需要自动修复的项目")
	}
	return done, nil
}

// ---------- alias listeners (manual mode: ingress points to another loopback port) ----------

type aliasSet struct {
	mu   sync.Mutex
	srvs map[string]*http.Server
}

func (a *App) aliasAddrs() []string {
	var out []string
	_ = json.Unmarshal([]byte(a.getSetting("tunnel_alias_addrs")), &out)
	return out
}

func (a *App) startAlias(addr string) error {
	a.aliases.mu.Lock()
	defer a.aliases.mu.Unlock()
	if a.aliases.srvs == nil {
		a.aliases.srvs = map[string]*http.Server{}
	}
	if a.aliases.srvs[addr] != nil {
		return nil
	}
	if !isLoopbackAddr(addr) {
		return errors.New("额外端口只允许监听 127.0.0.1")
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", addr, err)
	}
	s := &http.Server{Handler: a.gatewayHandler(EntryTunnel), ReadHeaderTimeout: 15 * time.Second}
	a.aliases.srvs[addr] = s
	go s.Serve(l)
	return nil
}

func (a *App) addAlias(addr string) error {
	if err := a.startAlias(addr); err != nil {
		return err
	}
	cur := a.aliasAddrs()
	for _, x := range cur {
		if x == addr {
			return nil
		}
	}
	b, _ := json.Marshal(append(cur, addr))
	return a.setSetting("tunnel_alias_addrs", string(b))
}

func (a *App) removeAliases() {
	a.aliases.mu.Lock()
	for k, s := range a.aliases.srvs {
		s.Close()
		delete(a.aliases.srvs, k)
	}
	a.aliases.mu.Unlock()
	a.db.Exec(`DELETE FROM settings WHERE key='tunnel_alias_addrs'`)
}

func (a *App) startAliases() {
	for _, x := range a.aliasAddrs() {
		if err := a.startAlias(x); err != nil {
			a.tunnel.addLog(err.Error())
		}
	}
}

// ---------- HTTP ----------

func (a *App) hTunnelDiagnose(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	writeJSON(w, 200, a.tunnel.diagnose(ctx, r.URL.Query().Get("public") != "0"))
}

func (a *App) hTunnelRepair(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	done, err := a.tunnel.repair(ctx)
	a.audit(currentUser(r), panelIP(r), "tunnel_repair", "", done)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error(), "done": done})
		return
	}
	writeJSON(w, 200, map[string]any{"done": done})
}

func (a *App) hTunnelAliasClear(w http.ResponseWriter, r *http.Request) {
	a.removeAliases()
	a.audit(currentUser(r), panelIP(r), "tunnel_alias_clear", "", nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}
