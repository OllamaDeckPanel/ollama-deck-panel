// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

type TunnelConfig struct {
	Mode           string   `json:"mode"` // api | manual
	Hostname       string   `json:"hostname"`
	PanelHostname  string   `json:"panel_hostname,omitempty"`
	AccountID      string   `json:"account_id,omitempty"`
	ZoneID         string   `json:"zone_id,omitempty"`
	TunnelID       string   `json:"tunnel_id,omitempty"`
	DNSRecordIDs   []string `json:"dns_record_ids,omitempty"`
	PanelZoneID    string   `json:"panel_zone_id,omitempty"` // panel hostname may be on another domain of the account
	PanelDNSID     string   `json:"panel_dns_id,omitempty"`
	UserHostname   string   `json:"user_hostname,omitempty"` // customer site, separate from the admin panel
	UserZoneID     string   `json:"user_zone_id,omitempty"`
	UserDNSID      string   `json:"user_dns_id,omitempty"`
	APITokenEnc    string   `json:"api_token_enc,omitempty"`
	TunnelTokenEnc string   `json:"tunnel_token_enc"`
	CreatedAt      int64    `json:"created_at"`
}

// hostSlot points at the stored fields of the admin or the customer host name.
type hostSlot struct{ host, zone, dns *string }

func (c *TunnelConfig) slot(role string) hostSlot {
	if role == "user" {
		return hostSlot{&c.UserHostname, &c.UserZoneID, &c.UserDNSID}
	}
	return hostSlot{&c.PanelHostname, &c.PanelZoneID, &c.PanelDNSID}
}

type TunnelManager struct {
	app     *App
	mu      sync.Mutex
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	running bool
	logs    []string
	lastErr string
}

func (tm *TunnelManager) config() (*TunnelConfig, bool) {
	var c TunnelConfig
	if !tm.app.getSettingJSON("tunnel", &c) || c.TunnelTokenEnc == "" {
		return nil, false
	}
	return &c, true
}

func (tm *TunnelManager) addLog(s string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.logs = append(tm.logs, s)
	if len(tm.logs) > 300 {
		tm.logs = tm.logs[len(tm.logs)-300:]
	}
}

func (tm *TunnelManager) startIfConfigured() {
	if c, ok := tm.config(); ok {
		if err := tm.start(c); err != nil {
			log.Printf("tunnel: %v", err)
		}
		if c.Mode == "api" {
			// the ports may have changed since the tunnel was created (a common cause of 502)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if changed, err := tm.syncIngress(ctx); err != nil {
					tm.addLog("同步入口规则失败: " + err.Error())
				} else if changed {
					tm.addLog("入口规则与本机端口不一致，已自动更新")
				}
			}()
		}
	}
}

// start supervises "cloudflared tunnel run" with the token passed via env (not argv).
func (tm *TunnelManager) start(c *TunnelConfig) error {
	token, err := tm.app.decrypt(c.TunnelTokenEnc)
	if err != nil {
		return fmt.Errorf("解密隧道 Token 失败: %w", err)
	}
	bin := tm.app.cfg.Cloudflared
	if _, err := os.Stat(bin); err != nil {
		if p, err2 := exec.LookPath("cloudflared"); err2 == nil {
			bin = p
		} else {
			tm.mu.Lock()
			tm.lastErr = "未找到 cloudflared，请重新运行 install.sh 或手动安装到 " + tm.app.cfg.Cloudflared
			tm.mu.Unlock()
			return errors.New(tm.lastErr)
		}
	}
	tm.stop()
	ctx, cancel := context.WithCancel(context.Background())
	tm.mu.Lock()
	tm.cancel = cancel
	tm.running = true
	tm.lastErr = ""
	tm.mu.Unlock()
	go func() {
		backoff := 2 * time.Second
		for ctx.Err() == nil {
			cmd := exec.CommandContext(ctx, bin, "tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "run")
			cmd.Env = append(os.Environ(), "TUNNEL_TOKEN="+token)
			pr, pw := io.Pipe()
			cmd.Stdout, cmd.Stderr = pw, pw
			started := time.Now()
			if err := cmd.Start(); err != nil {
				tm.addLog("启动 cloudflared 失败: " + err.Error())
			} else {
				tm.mu.Lock()
				tm.cmd = cmd
				tm.mu.Unlock()
				go func() {
					sc := bufio.NewScanner(pr)
					for sc.Scan() {
						tm.addLog(sc.Text())
					}
				}()
				err := cmd.Wait()
				pw.Close()
				if ctx.Err() != nil {
					break
				}
				tm.addLog(fmt.Sprintf("cloudflared 退出: %v，%s 后重启", err, backoff))
			}
			if time.Since(started) > time.Minute {
				backoff = 2 * time.Second
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
		}
		tm.mu.Lock()
		tm.running = false
		tm.cmd = nil
		tm.mu.Unlock()
	}()
	return nil
}

func (tm *TunnelManager) stop() {
	tm.mu.Lock()
	c := tm.cancel
	tm.cancel = nil
	tm.mu.Unlock()
	if c != nil {
		c()
		for i := 0; i < 50; i++ {
			tm.mu.Lock()
			r := tm.running
			tm.mu.Unlock()
			if !r {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

type TunnelStatus struct {
	Configured  bool          `json:"configured"`
	Config      *TunnelConfig `json:"config,omitempty"`
	Running     bool          `json:"running"`
	Connected   bool          `json:"connected"`
	CFStatus    string        `json:"cf_status,omitempty"`
	Logs        []string      `json:"logs"`
	Error       string        `json:"error,omitempty"`
	Cloudflared bool          `json:"cloudflared_installed"`
	GatewayPort string        `json:"gateway_addr"`
}

var reRegistered = regexp.MustCompile(`(?i)registered tunnel connection`)

func (tm *TunnelManager) status(ctx context.Context) TunnelStatus {
	st := TunnelStatus{GatewayPort: tm.app.cfg.TunnelAddr, Logs: []string{}}
	if _, err := os.Stat(tm.app.cfg.Cloudflared); err == nil {
		st.Cloudflared = true
	} else if _, err := exec.LookPath("cloudflared"); err == nil {
		st.Cloudflared = true
	}
	c, ok := tm.config()
	tm.mu.Lock()
	st.Running = tm.running
	st.Error = tm.lastErr
	n := len(tm.logs)
	from := n - 80
	if from < 0 {
		from = 0
	}
	st.Logs = append(st.Logs, tm.logs[from:]...)
	for _, l := range tm.logs {
		if reRegistered.MatchString(l) {
			st.Connected = true
		}
	}
	tm.mu.Unlock()
	if ok {
		st.Configured = true
		cc := *c
		cc.APITokenEnc, cc.TunnelTokenEnc = "", ""
		st.Config = &cc
		if c.Mode == "api" && c.TunnelID != "" {
			if tok, err := tm.app.decrypt(c.APITokenEnc); err == nil && tok != "" {
				var t struct {
					Status string `json:"status"`
				}
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				if err := cfAPI(cctx, tok, "GET", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID, nil, &t); err == nil {
					st.CFStatus = t.Status
				}
				cancel()
			}
		}
	}
	return st
}

// ---------- Cloudflare API ----------

var cfBase = "https://api.cloudflare.com/client/v4"

func cfAPI(ctx context.Context, token, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfBase+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := shortHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Cloudflare API 失败: %w", err)
	}
	defer resp.Body.Close()
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("Cloudflare 返回 %d", resp.StatusCode)
	}
	if !env.Success {
		var msgs []string
		for _, e := range env.Errors {
			msgs = append(msgs, fmt.Sprintf("%d %s", e.Code, e.Message))
		}
		return fmt.Errorf("Cloudflare API 错误: %s", strings.Join(msgs, "; "))
	}
	if out != nil && len(env.Result) > 0 {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

type cfAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type cfZone struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Status  string    `json:"status"`
	Account cfAccount `json:"account"`
}

func cfListZones(ctx context.Context, token string) ([]cfAccount, []cfZone, error) {
	var accounts []cfAccount
	_ = cfAPI(ctx, token, "GET", "/accounts?per_page=50", nil, &accounts) // optional permission
	var zones []cfZone
	if err := cfAPI(ctx, token, "GET", "/zones?per_page=50&status=active", nil, &zones); err != nil {
		return nil, nil, err
	}
	return accounts, zones, nil
}

type TunnelSetupInput struct {
	APIToken  string `json:"api_token"`
	AccountID string `json:"account_id"`
	ZoneID    string `json:"zone_id"`
	Subdomain string `json:"subdomain"`
	PanelSub  string `json:"panel_subdomain"`
	UserSub   string `json:"user_subdomain"`
	Force     bool   `json:"force"`
}

var reSub = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// setupAPI creates a remotely-managed tunnel, ingress, DNS records; rolls back on failure.
func (tm *TunnelManager) setupAPI(ctx context.Context, in TunnelSetupInput, logf func(string), check func(host, role string) error) (*TunnelConfig, error) {
	if _, ok := tm.config(); ok {
		return nil, errors.New("已经绑定了隧道，请先解除绑定")
	}
	in.Subdomain = strings.ToLower(strings.TrimSpace(in.Subdomain))
	in.PanelSub = strings.ToLower(strings.TrimSpace(in.PanelSub))
	if !reSub.MatchString(in.Subdomain) {
		return nil, errors.New("子域名格式错误")
	}
	if in.PanelSub != "" && (!reSub.MatchString(in.PanelSub) || in.PanelSub == in.Subdomain) {
		return nil, errors.New("面板子域名格式错误或与 API 子域名重复")
	}
	in.UserSub = strings.ToLower(strings.TrimSpace(in.UserSub))
	if in.UserSub != "" && (!reSub.MatchString(in.UserSub) || in.UserSub == in.Subdomain || in.UserSub == in.PanelSub) {
		return nil, errors.New("用户端子域名格式错误，或与 API、后台子域名重复")
	}
	tok := strings.TrimSpace(in.APIToken)
	var zone cfZone
	if err := cfAPI(ctx, tok, "GET", "/zones/"+in.ZoneID, nil, &zone); err != nil {
		return nil, err
	}
	accountID := in.AccountID
	if accountID == "" {
		accountID = zone.Account.ID
	}
	c := &TunnelConfig{Mode: "api", AccountID: accountID, ZoneID: zone.ID, Hostname: in.Subdomain + "." + zone.Name, CreatedAt: time.Now().Unix()}
	if in.PanelSub != "" {
		c.PanelHostname = in.PanelSub + "." + zone.Name
	}
	hosts := []string{c.Hostname}
	if c.PanelHostname != "" {
		if err := check(c.PanelHostname, "admin"); err != nil {
			return nil, err
		}
		hosts = append(hosts, c.PanelHostname)
	}
	if in.UserSub != "" {
		c.UserHostname = in.UserSub + "." + zone.Name
		if err := check(c.UserHostname, "user"); err != nil {
			return nil, err
		}
		hosts = append(hosts, c.UserHostname)
	}
	for _, h := range hosts {
		var recs []struct {
			ID string `json:"id"`
		}
		if err := cfAPI(ctx, tok, "GET", "/zones/"+zone.ID+"/dns_records?name="+h, nil, &recs); err != nil {
			return nil, err
		}
		if len(recs) > 0 && !in.Force {
			return nil, fmt.Errorf("DNS 记录 %s 已存在。换一个子域名，或勾选“覆盖已有记录”", h)
		}
		if len(recs) > 0 {
			for _, r := range recs {
				logf("删除已有 DNS 记录 " + h)
				if err := cfAPI(ctx, tok, "DELETE", "/zones/"+zone.ID+"/dns_records/"+r.ID, nil, nil); err != nil {
					return nil, err
				}
			}
		}
	}
	rollback := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, id := range c.DNSRecordIDs {
			cfAPI(rctx, tok, "DELETE", "/zones/"+zone.ID+"/dns_records/"+id, nil, nil)
		}
		if c.TunnelID != "" {
			cfAPI(rctx, tok, "DELETE", "/accounts/"+accountID+"/cfd_tunnel/"+c.TunnelID, nil, nil)
		}
	}
	host, _ := os.Hostname()
	logf("创建隧道")
	var t struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	name := "ollamadeck-" + strings.ReplaceAll(host, ".", "-") + "-" + strings.ToLower(randString(4))
	if err := cfAPI(ctx, tok, "POST", "/accounts/"+accountID+"/cfd_tunnel", map[string]any{"name": name, "config_src": "cloudflare"}, &t); err != nil {
		return nil, err
	}
	c.TunnelID = t.ID
	if t.Token == "" {
		if err := cfAPI(ctx, tok, "GET", "/accounts/"+accountID+"/cfd_tunnel/"+t.ID+"/token", nil, &t.Token); err != nil {
			rollback()
			return nil, err
		}
	}
	logf("写入入口规则")
	ingress := tm.ingressFor(c.Hostname, c.PanelHostname, c.UserHostname)
	if err := cfAPI(ctx, tok, "PUT", "/accounts/"+accountID+"/cfd_tunnel/"+t.ID+"/configurations", map[string]any{"config": map[string]any{"ingress": ingress}}, nil); err != nil {
		rollback()
		return nil, err
	}
	for _, h := range hosts {
		logf("创建 DNS 记录 " + h)
		var rec struct {
			ID string `json:"id"`
		}
		if err := cfAPI(ctx, tok, "POST", "/zones/"+zone.ID+"/dns_records", map[string]any{
			"type": "CNAME", "name": h, "content": t.ID + ".cfargotunnel.com", "proxied": true, "comment": "OllamaDeck",
		}, &rec); err != nil {
			rollback()
			return nil, err
		}
		c.DNSRecordIDs = append(c.DNSRecordIDs, rec.ID)
	}
	c.APITokenEnc, _ = tm.app.encrypt(tok)
	c.TunnelTokenEnc, _ = tm.app.encrypt(t.Token)
	if err := tm.app.setSettingJSON("tunnel", c); err != nil {
		rollback()
		return nil, err
	}
	logf("启动 cloudflared")
	if err := tm.start(c); err != nil {
		return c, err
	}
	return c, nil
}

func localPanelAddr(addr string) string {
	if strings.HasPrefix(addr, "0.0.0.0:") || strings.HasPrefix(addr, ":") {
		return "127.0.0.1:" + addr[strings.LastIndex(addr, ":")+1:]
	}
	return addr
}

func (tm *TunnelManager) setupManual(token, hostname string) (*TunnelConfig, error) {
	if _, ok := tm.config(); ok {
		return nil, errors.New("已经绑定了隧道，请先解除绑定")
	}
	token = strings.TrimSpace(token)
	if strings.HasPrefix(token, "cloudflared ") { // user pasted the whole install command
		f := strings.Fields(token)
		token = f[len(f)-1]
	}
	if len(token) < 40 || strings.ContainsAny(token, " \n\t") {
		return nil, errors.New("隧道 Token 格式不对，应为一长串 base64 文本")
	}
	c := &TunnelConfig{Mode: "manual", Hostname: strings.TrimSpace(hostname), CreatedAt: time.Now().Unix()}
	c.TunnelTokenEnc, _ = tm.app.encrypt(token)
	if err := tm.app.setSettingJSON("tunnel", c); err != nil {
		return nil, err
	}
	return c, tm.start(c)
}

// remove stops cloudflared and, in API mode, deletes DNS records and the tunnel.
func (tm *TunnelManager) remove(ctx context.Context) []string {
	var warns []string
	tm.stop()
	c, ok := tm.config()
	if ok && c.Mode == "api" {
		tok, _ := tm.app.decrypt(c.APITokenEnc)
		for _, role := range []string{"admin", "user"} {
			s := c.slot(role)
			if *s.dns == "" {
				continue
			}
			pz := *s.zone
			if pz == "" {
				pz = c.ZoneID
			}
			if err := cfAPI(ctx, tok, "DELETE", "/zones/"+pz+"/dns_records/"+*s.dns, nil, nil); err != nil {
				warns = append(warns, "删除 "+*s.host+" 的 DNS 记录失败: "+err.Error())
			}
		}
		for _, id := range c.DNSRecordIDs {
			if err := cfAPI(ctx, tok, "DELETE", "/zones/"+c.ZoneID+"/dns_records/"+id, nil, nil); err != nil {
				warns = append(warns, "删除 DNS 记录失败: "+err.Error())
			}
		}
		if c.TunnelID != "" {
			time.Sleep(2 * time.Second)
			cfAPI(ctx, tok, "DELETE", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID+"/connections", nil, nil)
			if err := cfAPI(ctx, tok, "DELETE", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID, nil, nil); err != nil {
				warns = append(warns, "删除隧道失败（可稍后在 Cloudflare 后台手动删除）: "+err.Error())
			}
		}
	}
	tm.app.db.Exec(`DELETE FROM settings WHERE key='tunnel'`)
	tm.app.invalidateSites()
	tm.mu.Lock()
	tm.logs = nil
	tm.mu.Unlock()
	return warns
}

// TunnelTest is the result of requesting the public hostname without a key.
type TunnelTest struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	CFBlocked string `json:"cf_blocked,omitempty"` // blocked | challenge | bic
	Ray       string `json:"ray,omitempty"`
	CanAuto   bool   `json:"can_auto,omitempty"`
}

// test requests the public hostname without a key; our gateway must answer 401 with source=ollamadeck.
func (tm *TunnelManager) test(ctx context.Context) TunnelTest {
	c, ok := tm.config()
	if !ok || c.Hostname == "" {
		return TunnelTest{Message: "没有配置域名"}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+c.Hostname+"/v1/models", nil)
	req.Header.Set("User-Agent", "OllamaDeck/"+Version+" (tunnel self-test)")
	req.Header.Set("Accept", "application/json")
	resp, err := shortHTTP.Do(req)
	if err != nil {
		return TunnelTest{Message: "请求失败: " + err.Error()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 401 && bytes.Contains(b, []byte("ollamadeck")) {
		return TunnelTest{OK: true, Message: "公网地址可达，网关正常要求 API Key（未带 Key 返回 401）"}
	}
	if kind, ray := cfBlock(resp, b); kind != "" {
		canAuto := c.Mode == "api" && c.APITokenEnc != ""
		return TunnelTest{Message: cfBlockAdvice(c.Hostname, kind, ray, canAuto), CFBlocked: kind, Ray: ray, CanAuto: canAuto}
	}
	hint := ""
	switch {
	case resp.StatusCode == 530 || bytes.Contains(b, []byte("1033")):
		hint = "（Cloudflare 连不上隧道：cloudflared 没在运行或隧道 Token 不对，看下面的 cloudflared 日志）"
	case resp.StatusCode == 502 || resp.StatusCode == 504:
		hint = "（隧道通了，但 cloudflared 连不上网关，检查隧道的转发地址是不是 " + tm.app.cfg.TunnelAddr + "）"
	case resp.StatusCode == 404 || resp.StatusCode == 522 || resp.StatusCode == 523:
		hint = "（DNS 刚创建时可能需要等 1–2 分钟）"
	}
	return TunnelTest{Message: fmt.Sprintf("返回 %d：%s%s", resp.StatusCode, shortBody(b), hint)}
}

func (tm *TunnelManager) setPanelHostname(ctx context.Context, sub, zoneID string, force bool) (*TunnelConfig, error) {
	return tm.setHostname(ctx, "admin", sub, zoneID, force, func(string) error { return nil })
}

// setHostname adds (sub != "") or removes (sub == "") the admin or customer hostname on a
// tunnel that is already bound. check may refuse the new name before anything changes.
func (tm *TunnelManager) setHostname(ctx context.Context, role, sub, zoneID string, force bool, check func(host string) error) (*TunnelConfig, error) {
	c, ok := tm.config()
	if !ok {
		return nil, errors.New("还没有绑定隧道")
	}
	slot, other := c.slot(role), c.slot("user")
	if role == "user" {
		other = c.slot("admin")
	}
	if c.Mode != "api" {
		// manual mode: the hostname is added in the Cloudflare dashboard; we only remember it
		h := strings.ToLower(strings.TrimSpace(sub))
		if h != "" && (!strings.Contains(h, ".") || strings.ContainsAny(h, "/: ")) {
			return nil, errors.New("手动模式请填写完整域名，例如 panel.example.com")
		}
		if h != "" && h == strings.ToLower(c.Hostname) {
			return nil, errors.New("面板域名不能和 API 域名相同")
		}
		if h != "" && h == *other.host {
			return nil, errors.New("后台和用户端不能用同一个域名")
		}
		if err := check(h); err != nil {
			return nil, err
		}
		*slot.host = h
		return c, tm.app.setSettingJSON("tunnel", c)
	}
	tok, err := tm.app.decrypt(c.APITokenEnc)
	if err != nil {
		return nil, errors.New("读取已保存的 Cloudflare Token 失败")
	}
	if zoneID == "" {
		zoneID = c.ZoneID
	}
	var zone cfZone
	if err := cfAPI(ctx, tok, "GET", "/zones/"+zoneID, nil, &zone); err != nil {
		return nil, err
	}
	sub = strings.ToLower(strings.TrimSpace(sub))
	newHost := ""
	if sub != "" {
		if !reSub.MatchString(sub) {
			return nil, errors.New("子域名格式错误")
		}
		newHost = sub + "." + zone.Name
		if newHost == c.Hostname {
			return nil, errors.New("面板子域名不能和 API 子域名相同")
		}
		if newHost == *other.host {
			return nil, errors.New("后台和用户端不能用同一个域名")
		}
	}
	if newHost == *slot.host {
		return c, nil
	}
	if err := check(newHost); err != nil {
		return nil, err
	}
	listRecs := func(zid, h string) ([]string, error) {
		var recs []struct {
			ID string `json:"id"`
		}
		if err := cfAPI(ctx, tok, "GET", "/zones/"+zid+"/dns_records?name="+h, nil, &recs); err != nil {
			return nil, err
		}
		ids := []string{}
		for _, r := range recs {
			ids = append(ids, r.ID)
		}
		return ids, nil
	}
	if newHost != "" {
		ids, err := listRecs(zone.ID, newHost)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 && !force {
			return nil, fmt.Errorf("DNS 记录 %s 已存在。换一个子域名，或勾选“覆盖已有记录”", newHost)
		}
		for _, id := range ids {
			if err := cfAPI(ctx, tok, "DELETE", "/zones/"+zone.ID+"/dns_records/"+id, nil, nil); err != nil {
				return nil, err
			}
		}
	}
	// write the new ingress first
	ingress := tm.ingressFor(c.Hostname, newHost, *other.host)
	if err := cfAPI(ctx, tok, "PUT", "/accounts/"+c.AccountID+"/cfd_tunnel/"+c.TunnelID+"/configurations", map[string]any{"config": map[string]any{"ingress": ingress}}, nil); err != nil {
		return nil, err
	}
	// remove the old record
	if *slot.dns != "" {
		oz := *slot.zone
		if oz == "" {
			oz = c.ZoneID
		}
		cfAPI(ctx, tok, "DELETE", "/zones/"+oz+"/dns_records/"+*slot.dns, nil, nil)
		*slot.dns, *slot.zone = "", ""
	} else if *slot.host != "" { // created together with the tunnel: its id is in DNSRecordIDs
		if ids, err := listRecs(c.ZoneID, *slot.host); err == nil {
			keep := []string{}
			for _, id := range c.DNSRecordIDs {
				drop := false
				for _, o := range ids {
					if o == id {
						drop = true
					}
				}
				if drop {
					cfAPI(ctx, tok, "DELETE", "/zones/"+c.ZoneID+"/dns_records/"+id, nil, nil)
				} else {
					keep = append(keep, id)
				}
			}
			c.DNSRecordIDs = keep
		}
	}
	if newHost != "" {
		var rec struct {
			ID string `json:"id"`
		}
		if err := cfAPI(ctx, tok, "POST", "/zones/"+zone.ID+"/dns_records", map[string]any{
			"type": "CNAME", "name": newHost, "content": c.TunnelID + ".cfargotunnel.com", "proxied": true, "comment": "OllamaDeck " + map[string]string{"admin": "panel", "user": "customer site"}[role],
		}, &rec); err != nil {
			return nil, err
		}
		*slot.dns, *slot.zone = rec.ID, zone.ID
	}
	*slot.host = newHost
	if err := tm.app.setSettingJSON("tunnel", c); err != nil {
		return nil, err
	}
	return c, nil
}

// testPanel opens the panel hostname from outside and checks that the OllamaDeck panel answers.
func (tm *TunnelManager) testPanel(ctx context.Context) TunnelTest {
	c, ok := tm.config()
	if !ok || c.PanelHostname == "" {
		return TunnelTest{Message: "还没有设置面板域名"}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+c.PanelHostname+"/panel/api/setup/status", nil)
	req.Header.Set("User-Agent", "OllamaDeck/"+Version+" (panel self-test)")
	resp, err := shortHTTP.Do(req)
	if err != nil {
		return TunnelTest{Message: "请求失败: " + err.Error() + "（DNS 刚创建时可能要等 1–2 分钟）"}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 200 && bytes.Contains(b, []byte(`"needs_setup"`)) {
		return TunnelTest{OK: true, Message: "面板域名可以访问：https://" + c.PanelHostname}
	}
	if kind, ray := cfBlock(resp, b); kind != "" {
		canAuto := c.Mode == "api" && c.APITokenEnc != ""
		return TunnelTest{Message: cfBlockAdvice(c.PanelHostname, kind, ray, canAuto), CFBlocked: kind, Ray: ray, CanAuto: canAuto}
	}
	hint := ""
	if c.Mode != "api" {
		hint = "（手动模式：确认 Cloudflare 后台隧道的 Public Hostname 里有 " + c.PanelHostname + " → http://" + localPanelAddr(tm.app.cfg.PanelAddr) + "）"
	}
	return TunnelTest{Message: fmt.Sprintf("返回 %d：%s%s", resp.StatusCode, shortBody(b), hint)}
}
