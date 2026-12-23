// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Direct entries ("直连入口"): a remote device runs a copy of this binary in edge mode
// (gateway only, panel on 127.0.0.1) plus its own Cloudflare tunnel. API traffic for that
// device then goes client → Cloudflare → remote, instead of through the manager, which
// spreads bandwidth and Cloudflare per-tunnel limits over several tunnels.
//
// The manager stays the source of truth: over SSH it pushes the users / keys / IP rules
// that may use the device (only users whose device groups include it), and pulls the
// edge's request logs back so usage stays in one place.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	edgeBin     = "/usr/local/lib/ollamadeck/ollamadeck-edge"
	edgeEnvFile = "/etc/ollamadeck/edge.env"
	edgeData    = "/var/lib/ollamadeck-edge"
	edgeGateway = "127.0.0.1:18090"
	edgePanel   = "127.0.0.1:19091"
	releaseBase = "https://github.com/OllamaDeckPanel/ollama-deck-panel/releases"
)

// ---------- manager side ----------

type EdgeInput struct {
	Mode      string `json:"mode"`      // quick | token | api | off
	Token     string `json:"token"`     // mode token: tunnel token from the CF dashboard
	Hostname  string `json:"hostname"`  // mode token: public hostname routed to http://127.0.0.1:18090
	Subdomain string `json:"subdomain"` // mode api: created under the manager tunnel's zone
}

type edgeCF struct {
	AccountID string `json:"account_id"`
	ZoneID    string `json:"zone_id"`
	TunnelID  string `json:"tunnel_id"`
	DNSID     string `json:"dns_id"`
}

type edgeState struct {
	mu       sync.Mutex
	pushed   map[int64]string // device -> snapshot hash last pushed
	binOK    map[int64]string // device -> arch, binary verified this run
	pushedAt map[int64]time.Time
}

func dumpRows(db *DB, q string, args ...any) ([]map[string]any, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			v := vals[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			m[c] = v
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

type edgeSnapshot struct {
	Version  string                      `json:"version"`
	Tables   map[string][]map[string]any `json:"tables"`
	Settings map[string]string           `json:"settings"`
	Tunnel   struct {
		Mode  string `json:"mode"`
		Token string `json:"token,omitempty"`
	} `json:"tunnel"`
}

// snapshot: the users allowed on this device (by device group), their keys and IP rules.
func (a *App) edgeSnapshot(d *Device) (*edgeSnapshot, string, error) {
	users, err := dumpRows(a.db, `SELECT * FROM users WHERE disabled=0 ORDER BY id`)
	if err != nil {
		return nil, "", err
	}
	allowed := map[int64]bool{}
	var keepUsers []map[string]any
	for _, u := range users {
		var order []int64
		if s, _ := u["group_order"].(string); s != "" {
			json.Unmarshal([]byte(s), &order)
		}
		ok := len(order) == 0 || (d.GroupID != nil && containsID(order, *d.GroupID))
		if !ok {
			continue
		}
		id := toInt64(u["id"])
		allowed[id] = true
		// the edge never logs anyone in: strip everything secret or personal
		u["password_hash"] = "!edge"
		u["totp_secret_enc"] = ""
		u["profile"] = ""
		u["group_order"] = "[]"
		keepUsers = append(keepUsers, u)
	}
	keys, err := dumpRows(a.db, `SELECT * FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, "", err
	}
	keyOK := map[int64]bool{}
	var keepKeys []map[string]any
	for _, k := range keys {
		if !allowed[toInt64(k["user_id"])] {
			continue
		}
		k["key_enc"] = ""
		keyOK[toInt64(k["id"])] = true
		keepKeys = append(keepKeys, k)
	}
	rules, err := dumpRows(a.db, `SELECT * FROM ip_rules ORDER BY id`)
	if err != nil {
		return nil, "", err
	}
	var keepRules []map[string]any
	for _, r := range rules {
		if r["scope"] == "global" || keyOK[toInt64(r["api_key_id"])] {
			keepRules = append(keepRules, r)
		}
	}
	meta, _ := dumpRows(a.db, `SELECT * FROM model_meta`)
	s := &edgeSnapshot{Version: Version, Tables: map[string][]map[string]any{
		"users": keepUsers, "api_keys": keepKeys, "ip_rules": keepRules, "model_meta": meta,
	}, Settings: map[string]string{}}
	for _, k := range []string{"allow_key_without_ip", "tunnel_max_inflight", "cf_heartbeat", "async_timeout_min"} {
		s.Settings[k] = a.getSetting(k)
	}
	s.Settings["model_routes"] = a.edgeRoutes(d.ID)
	s.Tunnel.Mode = d.EdgeMode
	if d.EdgeMode == "token" || d.EdgeMode == "api" {
		var enc string
		a.db.QueryRow(`SELECT edge_token_enc FROM devices WHERE id=?`, d.ID).Scan(&enc)
		s.Tunnel.Token, _ = a.decrypt(enc)
	}
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return s, hex.EncodeToString(h[:]), nil
}

func containsID(l []int64, id int64) bool {
	for _, x := range l {
		if x == id {
			return true
		}
	}
	return false
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

// edgeRun runs a script on the device with the edge env loaded.
func (a *App) edgeRun(ctx context.Context, d *Device, script string, onLine func(string)) error {
	return a.devices.exec(ctx, d.ID, "set -a; [ -f "+edgeEnvFile+" ] && . "+edgeEnvFile+"; set +a\n"+script, onLine)
}

func (a *App) edgeSync(ctx context.Context, d *Device) error {
	snap, hash, err := a.edgeSnapshot(d)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(snap)
	enc := base64.StdEncoding.EncodeToString(b)
	var out []string
	script := "base64 -d <<'ODK_EOF' | " + edgeBin + " edge-sync\n" + wrap76(enc) + "\nODK_EOF\n" +
		"sleep 0.5; for i in $(seq 1 20); do [ -s " + edgeData + "/quick-tunnel-api ] && break; [ \"$EDGE_MODE\" = quick ] || break; sleep 1; done\n" +
		"echo EDGE_URL=$(cat " + edgeData + "/quick-tunnel-api 2>/dev/null)\n"
	err = a.edgeRun(ctx, d, script, func(l string) { out = append(out, l) })
	if err != nil {
		msg := err.Error()
		if len(out) > 0 {
			msg += ": " + out[len(out)-1]
		}
		a.db.Exec(`UPDATE devices SET edge_error=? WHERE id=?`, msg, d.ID)
		return errors.New(msg)
	}
	url := ""
	for _, l := range out {
		if strings.HasPrefix(l, "EDGE_URL=") {
			url = strings.TrimSpace(strings.TrimPrefix(l, "EDGE_URL="))
		}
	}
	if d.EdgeMode != "quick" && d.EdgeHostname != "" {
		url = "https://" + d.EdgeHostname
	}
	a.db.Exec(`UPDATE devices SET edge_url=?, edge_error='', edge_synced_at=? WHERE id=?`, url, time.Now().Unix(), d.ID)
	a.edge.mu.Lock()
	a.edge.pushed[d.ID] = hash
	a.edge.pushedAt[d.ID] = time.Now()
	a.edge.mu.Unlock()
	return nil
}

func wrap76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76])
		b.WriteByte('\n')
		s = s[76:]
	}
	b.WriteString(s)
	return b.String()
}

// edgeIngest pulls request logs the edge recorded since the last pull.
func (a *App) edgeIngest(ctx context.Context, d *Device) error {
	var after int64
	a.db.QueryRow(`SELECT edge_log_id FROM devices WHERE id=?`, d.ID).Scan(&after)
	var buf bytes.Buffer
	err := a.edgeRun(ctx, d, edgeBin+" edge-export "+strconv.FormatInt(after, 10)+"\n", func(l string) { buf.WriteString(l); buf.WriteByte('\n') })
	if err != nil {
		return err
	}
	var logs []edgeLog
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &logs); err != nil {
		return fmt.Errorf("解析直连入口日志失败: %v", err)
	}
	if len(logs) == 0 {
		return nil
	}
	for _, l := range logs {
		var keyID any
		if l.APIKeyID != nil {
			keyID = *l.APIKeyID
		}
		a.db.Exec(`INSERT INTO request_logs(ts,api_key_id,key_name,client_ip,entry,method,path,model,status,latency_ms,prompt_tokens,completion_tokens,error,device_id,upstream_model) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			l.TS, keyID, l.KeyName, l.ClientIP, "edge", l.Method, l.Path, l.Model, l.Status, l.Latency, l.Prompt, l.Completion, l.Error, d.ID, l.Upstream)
		if l.Status < 400 && l.APIKeyID != nil {
			day := time.Unix(l.TS, 0).Format("2006-01-02")
			a.db.Exec(`INSERT INTO usage_daily(date,api_key_id,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,1,?,?)
				ON CONFLICT(date,api_key_id,model) DO UPDATE SET requests=usage_daily.requests+1, prompt_tokens=usage_daily.prompt_tokens+excluded.prompt_tokens, completion_tokens=usage_daily.completion_tokens+excluded.completion_tokens`,
				day, *l.APIKeyID, l.Model, l.Prompt, l.Completion)
			a.db.Exec(`UPDATE api_keys SET last_used_at=?, last_used_ip=? WHERE id=? AND (last_used_at IS NULL OR last_used_at<?)`, l.TS, l.ClientIP, *l.APIKeyID, l.TS)
		}
		if l.ID > after {
			after = l.ID
		}
	}
	a.db.Exec(`UPDATE devices SET edge_log_id=? WHERE id=?`, after, d.ID)
	return nil
}

type edgeLog struct {
	ID         int64  `json:"id"`
	TS         int64  `json:"ts"`
	APIKeyID   *int64 `json:"api_key_id"`
	KeyName    string `json:"key_name"`
	ClientIP   string `json:"client_ip"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Model      string `json:"model"`
	Status     int    `json:"status"`
	Latency    int64  `json:"latency_ms"`
	Prompt     int64  `json:"prompt_tokens"`
	Completion int64  `json:"completion_tokens"`
	Error      string `json:"error"`
	Upstream   string `json:"upstream_model"`
}

// edgeLoop keeps every direct entry's users/keys in sync and collects its logs.
func (a *App) edgeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		devs, _ := a.devices.list()
		for _, d := range devs {
			if d.EdgeMode == "" || !d.Enabled || d.Kind != "ssh" {
				continue
			}
			if st := a.devices.getStatus(d.ID); st == nil || !st.Online {
				continue
			}
			_, hash, err := a.edgeSnapshot(d)
			if err != nil {
				continue
			}
			a.edge.mu.Lock()
			stale := a.edge.pushed[d.ID] != hash || time.Since(a.edge.pushedAt[d.ID]) > 5*time.Minute
			a.edge.mu.Unlock()
			c, cancel := context.WithTimeout(ctx, 90*time.Second)
			if stale {
				if err := a.edgeSync(c, d); err != nil {
					log.Printf("edge sync %s: %v", d.Name, err)
				}
			}
			if err := a.edgeIngest(c, d); err != nil {
				log.Printf("edge logs %s: %v", d.Name, err)
			}
			cancel()
		}
	}
}

func remoteArch(m string) string {
	switch strings.TrimSpace(m) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	}
	return ""
}

// edgeDeploy installs/updates the edge binary + cloudflared on the device, (re)creates the
// tunnel for the chosen mode, starts the service and pushes the first snapshot.
func (a *App) edgeDeploy(ctx context.Context, d *Device, in EdgeInput, logf func(string)) error {
	if d.Kind != "ssh" {
		return errors.New("本机使用面板自己的隧道（「外网访问」页），不需要直连入口")
	}
	if in.Mode == "off" {
		return a.edgeRemove(ctx, d, logf)
	}
	// 1. tunnel credentials
	switch in.Mode {
	case "quick":
	case "token":
		tok := strings.TrimSpace(in.Token)
		if strings.HasPrefix(tok, "cloudflared ") || strings.Contains(tok, " ") {
			f := strings.Fields(tok)
			tok = f[len(f)-1]
		}
		if len(tok) < 40 {
			return errors.New("隧道 Token 格式不对")
		}
		host := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(in.Hostname, "https://"), "http://"))
		if host == "" {
			return errors.New("请填写这个隧道绑定的域名（在 Cloudflare 后台把它指向 http://" + edgeGateway + "）")
		}
		enc, _ := a.encrypt(tok)
		a.db.Exec(`UPDATE devices SET edge_mode='token', edge_token_enc=?, edge_hostname=?, edge_cf='' WHERE id=?`, enc, host, d.ID)
	case "api":
		if err := a.edgeCreateCFTunnel(ctx, d, in.Subdomain, logf); err != nil {
			return err
		}
	default:
		return errors.New("未知模式")
	}
	if in.Mode == "quick" {
		a.db.Exec(`UPDATE devices SET edge_mode='quick', edge_token_enc='', edge_hostname='' WHERE id=?`, d.ID)
	}
	d, _ = a.devices.get(d.ID)

	// 2. binary
	arch, err := a.ensureRemoteBin(ctx, d, logf)
	if err != nil {
		return err
	}

	// 3. cloudflared + env + service
	script := `set -e
if ! command -v cloudflared >/dev/null 2>&1 && [ ! -x /usr/local/bin/cloudflared ]; then
  echo ">>> 安装 cloudflared"
  command -v curl >/dev/null 2>&1 || { apt-get update -q && apt-get install -y -q curl ca-certificates; }
  curl -fL --retry 3 -o /usr/local/bin/cloudflared https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-` + arch + `
  chmod 755 /usr/local/bin/cloudflared
fi
mkdir -p /etc/ollamadeck ` + edgeData + `
CF=$(command -v cloudflared || echo /usr/local/bin/cloudflared)
cat > ` + edgeEnvFile + ` <<EOF
OLLAMADECK_EDGE=1
EDGE_MODE=` + d.EdgeMode + `
OLLAMADECK_DATA=` + edgeData + `
OLLAMADECK_PANEL_ADDR=` + edgePanel + `
OLLAMADECK_TUNNEL_ADDR=` + edgeGateway + `
OLLAMADECK_LAN_ADDR=
OLLAMADECK_OLLAMA_URL=http://127.0.0.1:` + strconv.Itoa(d.OllamaPort) + `
OLLAMADECK_CLOUDFLARED=$CF
EOF
chmod 600 ` + edgeEnvFile + `
set +e
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  cat > /etc/systemd/system/ollamadeck-edge.service <<EOF
[Unit]
Description=OllamaDeck direct entry (edge gateway + Cloudflare tunnel)
After=network-online.target
[Service]
EnvironmentFile=` + edgeEnvFile + `
ExecStart=` + edgeBin + ` serve
Restart=always
RestartSec=3
[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload; systemctl enable ollamadeck-edge >/dev/null 2>&1; systemctl restart ollamadeck-edge
  echo ">>> 已用 systemd 启动 ollamadeck-edge"
else
  pkill -f "` + edgeBin + ` serve" 2>/dev/null; sleep 1
  ( set -a; . ` + edgeEnvFile + `; set +a; nohup ` + edgeBin + ` serve >> /var/log/ollamadeck-edge.log 2>&1 < /dev/null & )
  echo ">>> 没有 systemd，已用 nohup 启动，日志 /var/log/ollamadeck-edge.log"
  if [ -f /root/onstart.sh ] && ! grep -q "ollamadeck-edge serve" /root/onstart.sh; then
    echo "( set -a; . ` + edgeEnvFile + `; set +a; nohup ` + edgeBin + ` serve >> /var/log/ollamadeck-edge.log 2>&1 & )" >> /root/onstart.sh
  fi
fi
for i in $(seq 1 20); do curl -fs http://` + edgeGateway + `/health >/dev/null 2>&1 && { echo ">>> 直连网关已就绪"; exit 0; }; sleep 1; done
echo ">>> 直连网关 20 秒内没有就绪，查看 /var/log/ollamadeck-edge.log 或 journalctl -u ollamadeck-edge"; exit 1
`
	if err := a.devices.exec(ctx, d.ID, script, logf); err != nil {
		a.db.Exec(`UPDATE devices SET edge_error=? WHERE id=?`, err.Error(), d.ID)
		return err
	}
	logf(">>> 同步用户、密钥和 IP 白名单")
	if err := a.edgeSync(ctx, d); err != nil {
		return err
	}
	d, _ = a.devices.get(d.ID)
	if d.EdgeURL != "" {
		logf(">>> 直连地址: " + d.EdgeURL)
	} else if d.EdgeMode == "quick" {
		logf(">>> 临时隧道地址还没生成，稍后在设备卡片上查看")
	}
	return nil
}

// edgeCreateCFTunnel creates a dedicated tunnel + DNS record using the API token the
// manager's own tunnel was set up with (「外网访问」 → API 模式).
func (a *App) edgeCreateCFTunnel(ctx context.Context, d *Device, sub string, logf func(string)) error {
	mc, ok := a.tunnel.config()
	if !ok || mc.Mode != "api" || mc.APITokenEnc == "" {
		return errors.New("自动创建隧道需要先在「外网访问」页用 API Token 方式绑定面板的隧道（会复用那个 Token 和域名）")
	}
	sub = strings.ToLower(strings.TrimSpace(sub))
	if !reSub.MatchString(sub) {
		return errors.New("子域名格式错误")
	}
	tok, err := a.decrypt(mc.APITokenEnc)
	if err != nil {
		return err
	}
	var zone cfZone
	if err := cfAPI(ctx, tok, "GET", "/zones/"+mc.ZoneID, nil, &zone); err != nil {
		return err
	}
	host := sub + "." + zone.Name
	var recs []struct {
		ID string `json:"id"`
	}
	if err := cfAPI(ctx, tok, "GET", "/zones/"+zone.ID+"/dns_records?name="+host, nil, &recs); err != nil {
		return err
	}
	if len(recs) > 0 {
		return fmt.Errorf("DNS 记录 %s 已存在，换一个子域名", host)
	}
	a.edgeDeleteCFTunnel(ctx, d, logf) // replace an older one
	logf(">>> 创建 Cloudflare 隧道 " + host)
	var t struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	name := "ollamadeck-edge-" + strings.ToLower(randString(6))
	if err := cfAPI(ctx, tok, "POST", "/accounts/"+mc.AccountID+"/cfd_tunnel", map[string]any{"name": name, "config_src": "cloudflare"}, &t); err != nil {
		return err
	}
	cf := edgeCF{AccountID: mc.AccountID, ZoneID: zone.ID, TunnelID: t.ID}
	if t.Token == "" {
		if err := cfAPI(ctx, tok, "GET", "/accounts/"+mc.AccountID+"/cfd_tunnel/"+t.ID+"/token", nil, &t.Token); err != nil {
			cfAPI(ctx, tok, "DELETE", "/accounts/"+mc.AccountID+"/cfd_tunnel/"+t.ID, nil, nil)
			return err
		}
	}
	ingress := []map[string]any{
		{"hostname": host, "service": "http://" + edgeGateway, "originRequest": map[string]any{"keepAliveTimeout": "90s"}},
		{"service": "http_status:404"},
	}
	if err := cfAPI(ctx, tok, "PUT", "/accounts/"+mc.AccountID+"/cfd_tunnel/"+t.ID+"/configurations", map[string]any{"config": map[string]any{"ingress": ingress}}, nil); err != nil {
		cfAPI(ctx, tok, "DELETE", "/accounts/"+mc.AccountID+"/cfd_tunnel/"+t.ID, nil, nil)
		return err
	}
	var rec struct {
		ID string `json:"id"`
	}
	if err := cfAPI(ctx, tok, "POST", "/zones/"+zone.ID+"/dns_records", map[string]any{
		"type": "CNAME", "name": host, "content": t.ID + ".cfargotunnel.com", "proxied": true, "comment": "OllamaDeck edge " + d.Name,
	}, &rec); err != nil {
		cfAPI(ctx, tok, "DELETE", "/accounts/"+mc.AccountID+"/cfd_tunnel/"+t.ID, nil, nil)
		return err
	}
	cf.DNSID = rec.ID
	cfj, _ := json.Marshal(cf)
	enc, _ := a.encrypt(t.Token)
	_, err = a.db.Exec(`UPDATE devices SET edge_mode='api', edge_token_enc=?, edge_hostname=?, edge_cf=? WHERE id=?`, enc, host, string(cfj), d.ID)
	return err
}

func (a *App) edgeDeleteCFTunnel(ctx context.Context, d *Device, logf func(string)) {
	var cfs string
	a.db.QueryRow(`SELECT edge_cf FROM devices WHERE id=?`, d.ID).Scan(&cfs)
	var cf edgeCF
	if cfs == "" || json.Unmarshal([]byte(cfs), &cf) != nil || cf.TunnelID == "" {
		return
	}
	mc, ok := a.tunnel.config()
	if !ok || mc.APITokenEnc == "" {
		logf(">>> 面板隧道已解绑，无法自动删除旧的边缘隧道 " + cf.TunnelID + "，请在 Cloudflare 后台手动删除")
		return
	}
	tok, _ := a.decrypt(mc.APITokenEnc)
	if cf.DNSID != "" {
		cfAPI(ctx, tok, "DELETE", "/zones/"+cf.ZoneID+"/dns_records/"+cf.DNSID, nil, nil)
	}
	// connections must be cleaned before the tunnel can be deleted
	cfAPI(ctx, tok, "DELETE", "/accounts/"+cf.AccountID+"/cfd_tunnel/"+cf.TunnelID+"/connections", nil, nil)
	if err := cfAPI(ctx, tok, "DELETE", "/accounts/"+cf.AccountID+"/cfd_tunnel/"+cf.TunnelID, nil, nil); err != nil {
		logf(">>> 删除隧道失败（可在 Cloudflare 后台手动删除）: " + err.Error())
	} else {
		logf(">>> 已删除 Cloudflare 隧道和 DNS 记录")
	}
	a.db.Exec(`UPDATE devices SET edge_cf='' WHERE id=?`, d.ID)
}

func (a *App) edgeRemove(ctx context.Context, d *Device, logf func(string)) error {
	logf(">>> 停止直连入口")
	if st := a.devices.getStatus(d.ID); st != nil && st.Online {
		ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
		a.edgeIngest(ictx, d) // keep the last logs
		cancel()
		a.devices.exec(ctx, d.ID, `if [ -d /run/systemd/system ] && systemctl cat ollamadeck-edge >/dev/null 2>&1; then systemctl disable --now ollamadeck-edge; rm -f /etc/systemd/system/ollamadeck-edge.service; systemctl daemon-reload; fi
pkill -f "`+edgeBin+` serve" 2>/dev/null; [ -f /root/onstart.sh ] && sed -i '/ollamadeck-edge serve/d' /root/onstart.sh; echo ">>> 已停止"`, logf)
	}
	a.edgeDeleteCFTunnel(ctx, d, logf)
	_, err := a.db.Exec(`UPDATE devices SET edge_mode='', edge_token_enc='', edge_hostname='', edge_url='', edge_error='', edge_cf='' WHERE id=?`, d.ID)
	return err
}

func (a *App) hDeviceEdge(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	var in EdgeInput
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	title := map[string]string{"quick": "开启直连入口（临时隧道）", "token": "开启直连入口（自有隧道）", "api": "开启直连入口（自动建隧道）", "off": "关闭直连入口"}[in.Mode]
	if title == "" {
		writeErr(w, 400, "未知模式")
		return
	}
	t := a.tasks.start("device", title+" @ "+d.Name, func(ctx context.Context, t *Task) error {
		return a.edgeDeploy(ctx, d, in, func(l string) {
			a.tasks.update(t, func(t *Task) { t.Message = l; t.Log = append(t.Log, l) })
		})
	})
	a.audit(currentUser(r), panelIP(r), "device_edge_"+in.Mode, d.Name, nil)
	writeJSON(w, 202, t)
}

// Endpoint is an address a user can call the API on.
type Endpoint struct {
	Kind   string   `json:"kind"` // tunnel | quick | lan | edge
	URL    string   `json:"url"`
	Label  string   `json:"label"`
	Device string   `json:"device,omitempty"`
	Online bool     `json:"online"`
	Models []string `json:"models,omitempty"`
	Notes  string   `json:"notes,omitempty"`
}

// hEndpoints lists where the current user can send API calls: the manager's tunnel and
// every direct entry on devices in the user's groups.
func (a *App) hEndpoints(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	groups := a.userGroups(u)
	visible := a.visibleModels(a.userViewer(u))
	out := []Endpoint{}
	if c, ok := a.tunnel.config(); ok && c.Hostname != "" {
		out = append(out, Endpoint{Kind: "tunnel", URL: "https://" + c.Hostname, Label: "主入口（面板服务器的 Cloudflare 隧道）", Online: true,
			Notes: "一个地址即可使用所有设备上的模型，网关自动调配到合适的设备"})
	}
	if qs := a.quick.status()["api"]; qs.URL != "" {
		out = append(out, Endpoint{Kind: "quick", URL: qs.URL, Label: "主入口（临时隧道）", Online: qs.Running,
			Notes: "trycloudflare 临时地址：重启会变，最多 200 个并发，不支持 /v1 的 SSE 流式输出"})
	}
	devs, _ := a.devices.list()
	if a.isCustomer(u.ID) {
		devs = nil // customers use the main entry only: plans are checked there
	}
	for _, d := range devs {
		if d.EdgeMode == "" || d.EdgeURL == "" || !d.Enabled {
			continue
		}
		if len(groups) > 0 && (d.GroupID == nil || !containsID(groups, *d.GroupID)) {
			continue
		}
		e := Endpoint{Kind: "edge", URL: d.EdgeURL, Label: "直连入口 · " + d.Name, Device: d.Name}
		if st := a.devices.getStatus(d.ID); st != nil {
			e.Online = st.Online
			for _, m := range visible {
				for _, x := range m.Devices {
					if x.ID == d.ID {
						e.Models = append(e.Models, m.Name)
					}
				}
			}
		}
		e.Notes = "直接连到这台设备，只能用这台设备上的模型；流量不经过面板服务器"
		if d.EdgeMode == "quick" {
			e.Notes += "。临时隧道：地址会变，最多 200 个并发，不支持 /v1 的 SSE 流式输出"
		}
		out = append(out, e)
	}
	writeJSON(w, 200, map[string]any{"endpoints": out, "lan_port": portOf(a.cfg.LanAddr)})
}

func portOf(addr string) string {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i+1:]
	}
	return ""
}

// ---------- edge side (runs on the remote) ----------

// edgeImport applies a manager snapshot (stdin) to the local database.
func edgeImport(app *App, r io.Reader) error {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var s edgeSnapshot
	if err := dec.Decode(&s); err != nil {
		return err
	}
	tx, err := app.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order := []struct{ table, pk string }{{"users", "id"}, {"api_keys", "id"}, {"ip_rules", "id"}, {"model_meta", "model"}}
	// deletes first, children before parents
	for i := len(order) - 1; i >= 0; i-- {
		t := order[i]
		keep := map[string]bool{}
		for _, row := range s.Tables[t.table] {
			keep[fmt.Sprint(row[t.pk])] = true
		}
		rows, err := tx.Query(`SELECT ` + t.pk + ` FROM ` + t.table)
		if err != nil {
			return err
		}
		var del []string
		for rows.Next() {
			var v string
			rows.Scan(&v)
			if !keep[v] {
				del = append(del, v)
			}
		}
		rows.Close()
		for _, v := range del {
			if _, err := tx.Exec(`DELETE FROM `+t.table+` WHERE `+t.pk+`=?`, v); err != nil {
				return err
			}
		}
	}
	for _, t := range order {
		cols, err := tableCols(tx, t.table)
		if err != nil {
			return err
		}
		for _, row := range s.Tables[t.table] {
			var names, marks, sets []string
			var vals []any
			for _, c := range cols {
				v, ok := row[c]
				if !ok {
					continue
				}
				if n, isNum := v.(json.Number); isNum {
					if i, err := n.Int64(); err == nil {
						v = i
					} else {
						f, _ := n.Float64()
						v = f
					}
				}
				if b, isBool := v.(bool); isBool {
					v = b2i(b)
				}
				names = append(names, c)
				marks = append(marks, "?")
				vals = append(vals, v)
				if c != t.pk {
					sets = append(sets, c+"=excluded."+c)
				}
			}
			q := `INSERT INTO ` + t.table + `(` + strings.Join(names, ",") + `) VALUES(` + strings.Join(marks, ",") + `) ON CONFLICT(` + t.pk + `) DO UPDATE SET ` + strings.Join(sets, ",")
			if _, err := tx.Exec(q, vals...); err != nil {
				return fmt.Errorf("%s: %w", t.table, err)
			}
		}
	}
	for k, v := range s.Settings {
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	tun := map[string]string{"mode": s.Tunnel.Mode}
	if s.Tunnel.Token != "" {
		tun["token_enc"], _ = app.encrypt(s.Tunnel.Token)
		tun["token_hash"] = sha256hex(s.Tunnel.Token)
	}
	tb, _ := json.Marshal(tun)
	if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES('edge_tunnel',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(tb)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(app.cfg.DataDir, "edge-sync-stamp"), []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
}

func tableCols(tx *Tx, table string) ([]string, error) {
	rows, err := tx.Query(`SELECT * FROM ` + table + ` WHERE 1=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return rows.Columns()
}

func edgeExport(app *App, after int64, w io.Writer) error {
	rows, err := app.db.Query(`SELECT id,ts,api_key_id,COALESCE(key_name,''),COALESCE(client_ip,''),COALESCE(method,''),COALESCE(path,''),COALESCE(model,''),COALESCE(status,0),COALESCE(latency_ms,0),COALESCE(prompt_tokens,0),COALESCE(completion_tokens,0),COALESCE(error,''),COALESCE(upstream_model,'') FROM request_logs WHERE id>? ORDER BY id LIMIT 5000`, after)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []edgeLog{}
	for rows.Next() {
		var l edgeLog
		var kid sql.NullInt64
		if err := rows.Scan(&l.ID, &l.TS, &kid, &l.KeyName, &l.ClientIP, &l.Method, &l.Path, &l.Model, &l.Status, &l.Latency, &l.Prompt, &l.Completion, &l.Error); err != nil {
			return err
		}
		if kid.Valid {
			v := kid.Int64
			l.APIKeyID = &v
		}
		out = append(out, l)
	}
	// keep the edge database small: rows the manager already has can go
	if after > 0 {
		app.db.Exec(`DELETE FROM request_logs WHERE id<=? AND ts<?`, after, time.Now().Add(-24*time.Hour).Unix())
	}
	return json.NewEncoder(w).Encode(out)
}

// edgeWatch (edge mode) reloads caches and the tunnel after each sync.
func (a *App) edgeWatch(ctx context.Context) {
	stamp := filepath.Join(a.cfg.DataDir, "edge-sync-stamp")
	var last time.Time
	applied := ""
	for {
		if fi, err := os.Stat(stamp); err == nil && fi.ModTime() != last {
			last = fi.ModTime()
			a.acl.invalidate()
			var t map[string]string
			a.getSettingJSON("edge_tunnel", &t)
			sig := t["mode"] + "|" + t["token_hash"]
			if sig != applied {
				applied = sig
				switch t["mode"] {
				case "quick":
					a.tunnel.stop()
					if !a.quick.status()["api"].Running {
						a.quick.setEnabled("api", true)
					}
				case "token", "api":
					a.quick.setEnabled("api", false)
					if err := a.tunnel.start(&TunnelConfig{Mode: "manual", TunnelTokenEnc: t["token_enc"]}); err != nil {
						log.Printf("edge tunnel: %v", err)
					}
				default:
					a.quick.setEnabled("api", false)
					a.tunnel.stop()
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// ensureRemoteBin makes sure the device has this exact version of the binary at edgeBin
// (used by direct entries and by the file / process / security pages). Returns the arch.
func (a *App) ensureRemoteBin(ctx context.Context, d *Device, logf func(string)) (string, error) {
	a.edge.mu.Lock()
	if v, ok := a.edge.binOK[d.ID]; ok {
		a.edge.mu.Unlock()
		return v, nil
	}
	a.edge.mu.Unlock()
	var arch, have string
	a.devices.exec(ctx, d.ID, "uname -m; "+edgeBin+" version 2>/dev/null || true", func(l string) {
		if arch == "" {
			arch = remoteArch(l)
		} else if have == "" {
			have = strings.TrimSpace(l)
		}
	})
	if arch == "" {
		return "", errors.New("无法识别远程机的 CPU 架构（只支持 x86_64 / arm64）")
	}
	if have != Version {
		self, _ := os.Executable()
		if arch == runtime.GOARCH && runtime.GOOS == "linux" && self != "" {
			logf(">>> 上传 OllamaDeck " + Version + " 到远程机")
			f, err := os.Open(self)
			if err != nil {
				return "", err
			}
			err = a.devices.upload(ctx, d.ID, edgeBin, f)
			f.Close()
			if err != nil {
				return "", fmt.Errorf("上传失败: %w", err)
			}
		} else {
			logf(">>> 从 GitHub Release 下载 OllamaDeck " + Version + " (" + arch + ")")
			url := releaseBase + "/download/v" + Version + "/ollamadeck-linux-" + arch
			if err := a.devices.exec(ctx, d.ID, "set -e; mkdir -p "+filepath.Dir(edgeBin)+"; curl -fL --retry 3 -o "+edgeBin+".new "+url+"; chmod 755 "+edgeBin+".new; mv -f "+edgeBin+".new "+edgeBin, logf); err != nil {
				return "", fmt.Errorf("下载失败（这个版本的 Release 是否已发布？）: %w", err)
			}
		}
	} else {
		logf(">>> 远程机已是 " + Version)
	}

	a.edge.mu.Lock()
	a.edge.binOK[d.ID] = arch
	a.edge.mu.Unlock()
	return arch, nil
}
