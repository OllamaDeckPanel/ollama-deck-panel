package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Cloudflare's own security features (WAF custom rules, Bot Fight Mode, Browser Integrity Check,
// Security Level / "I'm under attack") can answer 403 with an HTML block or challenge page before a
// request ever reaches the tunnel. API clients (curl, SDKs, servers) are exactly what bot protection
// targets, so these must be skipped for the API hostname.

var reCFRay = regexp.MustCompile(`Ray ID: (?:<strong[^>]*>)?([0-9a-f]{12,20})`)

// cfBlock tells whether a response is a Cloudflare block/challenge page rather than our gateway.
func cfBlock(resp *http.Response, body []byte) (kind, ray string) {
	ray = resp.Header.Get("CF-Ray")
	if i := strings.IndexByte(ray, '-'); i > 0 {
		ray = ray[:i]
	}
	if m := reCFRay.FindSubmatch(body); m != nil {
		ray = string(m[1])
	}
	s := string(body)
	switch {
	case resp.Header.Get("Cf-Mitigated") == "challenge" || strings.Contains(s, "Just a moment...") || strings.Contains(s, "challenge-platform"):
		kind = "challenge"
	case strings.Contains(s, "Sorry, you have been blocked") || strings.Contains(s, "Attention Required! | Cloudflare"):
		kind = "blocked"
	case strings.Contains(s, "cf-error-details") && (resp.StatusCode == 403 || resp.StatusCode == 429):
		kind = "blocked"
	case resp.StatusCode == 403 && strings.Contains(s, "error code: 1010"):
		kind = "bic" // Browser Integrity Check: banned browser signature
	case resp.StatusCode == 403 && strings.Contains(s, "error code: 1020"):
		kind = "blocked" // firewall rule
	}
	return
}

func cfBlockAdvice(host, kind, ray string, canAuto bool) string {
	what := "Cloudflare 的安全功能拦截了请求（返回“Sorry, you have been blocked”），请求根本没有到达面板和网关"
	if kind == "challenge" {
		what = "Cloudflare 对请求弹出了人机验证（Just a moment… / 挑战页），API 客户端无法通过，请求没有到达网关"
	}
	if kind == "bic" {
		what = "Cloudflare 的“浏览器完整性检查”（Browser Integrity Check, 错误 1010）拦截了请求"
	}
	if ray != "" {
		what += "（Ray ID " + ray + "，可以在 Cloudflare 后台 安全性 → 事件 里搜索它看到是哪条规则）"
	}
	fix := "。处理办法：在 Cloudflare 后台打开这个域名 → ① 安全性 → 机器人：关闭“自动程序攻击模式 / Bot Fight Mode”（免费版无法对单个子域名例外，只能关闭；API 调用方都是程序，开着就会被拦）；② 安全性 → WAF → 自定义规则：新建规则，条件“主机名 等于 " + host + "”，操作“跳过”，勾选所有剩余自定义规则、速率限制、托管规则、Super Bot Fight Mode 以及 浏览器完整性检查、安全级别、User Agent 阻止、区域锁定，并把这条规则拖到第一位；③ 如果开了“I'm Under Attack”模式要关掉。"
	if canAuto {
		fix += "也可以点「自动添加跳过规则」，让面板用你的 Cloudflare Token 完成 ① ②（Token 需要额外的 Zone · WAF · Edit 和 Zone · Bot Management · Edit 权限）。"
	}
	return what + fix
}

// stripHTML turns an HTML error page into a short readable line for messages.
var reTags = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]+>`)

func shortBody(b []byte) string {
	s := string(b)
	if strings.Contains(s, "<") {
		s = reTags.ReplaceAllString(s, " ")
	}
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > 300 {
		s = string([]rune(s)[:300]) + "…"
	}
	return s
}

const odkRuleDesc = "OllamaDeck: skip Cloudflare security for API"

type cfRule struct {
	ID          string         `json:"id,omitempty"`
	Action      string         `json:"action"`
	Expression  string         `json:"expression"`
	Description string         `json:"description"`
	Enabled     bool           `json:"enabled"`
	ActionParam map[string]any `json:"action_parameters,omitempty"`
	Logging     map[string]any `json:"logging,omitempty"`
	Position    map[string]any `json:"position,omitempty"`
}

// cfAllowAPI creates (or updates) a WAF skip rule for the API (and panel) hostname and turns off
// Bot Fight Mode. Returns one line per step.
func (tm *TunnelManager) cfAllowAPI(ctx context.Context) ([]string, error) {
	c, ok := tm.config()
	if !ok || c.Mode != "api" || c.ZoneID == "" || c.APITokenEnc == "" {
		return nil, fmt.Errorf("只有“API 自动创建”模式下面板才有 Cloudflare Token；手动模式请按提示在 Cloudflare 后台操作")
	}
	tok, err := tm.app.decrypt(c.APITokenEnc)
	if err != nil {
		return nil, err
	}
	hosts := []string{`"` + c.Hostname + `"`}
	for _, h := range []string{c.PanelHostname, c.UserHostname} {
		if h != "" {
			hosts = append(hosts, `"`+h+`"`)
		}
	}
	expr := "(http.host in {" + strings.Join(hosts, " ") + "})"
	full := map[string]any{
		"ruleset":  "current",
		"phases":   []string{"http_ratelimit", "http_request_firewall_managed", "http_request_sbfm"},
		"products": []string{"zoneLockdown", "uaBlock", "bic", "hot", "securityLevel", "rateLimit", "waf"},
	}
	basic := map[string]any{
		"ruleset":  "current",
		"products": []string{"zoneLockdown", "uaBlock", "bic", "hot", "securityLevel", "rateLimit", "waf"},
	}
	var steps []string
	base := "/zones/" + c.ZoneID + "/rulesets"
	var rs struct {
		ID    string   `json:"id"`
		Rules []cfRule `json:"rules"`
	}
	err = cfAPI(ctx, tok, "GET", base+"/phases/http_request_firewall_custom/entrypoint", nil, &rs)
	ruleErr := func(e error) string {
		m := e.Error()
		if strings.Contains(m, "10000") || strings.Contains(strings.ToLower(m), "authentication") || strings.Contains(strings.ToLower(m), "permission") {
			return "WAF 跳过规则：Token 没有权限（需要 Zone · WAF · Edit）。请在 Cloudflare 后台手动添加，或给 Token 加上权限后重试。原始错误：" + m
		}
		return "WAF 跳过规则：失败：" + m
	}
	try := func(params map[string]any) error {
		rule := cfRule{Action: "skip", Expression: expr, Description: odkRuleDesc, Enabled: true, ActionParam: params, Logging: map[string]any{"enabled": true}}
		if err != nil || rs.ID == "" { // no custom ruleset in this zone yet
			return cfAPI(ctx, tok, "PUT", base+"/phases/http_request_firewall_custom/entrypoint", map[string]any{"rules": []cfRule{rule}}, &rs)
		}
		for _, r := range rs.Rules {
			if r.Description == odkRuleDesc {
				rule.Position = map[string]any{"index": 1}
				return cfAPI(ctx, tok, "PATCH", base+"/"+rs.ID+"/rules/"+r.ID, rule, nil)
			}
		}
		rule.Position = map[string]any{"index": 1}
		return cfAPI(ctx, tok, "POST", base+"/"+rs.ID+"/rules", rule, nil)
	}
	if e := try(full); e == nil {
		steps = append(steps, "✓ 已添加 WAF 跳过规则（排在第一位）："+expr+" → 跳过其余自定义规则、托管规则、速率限制、Super Bot Fight Mode、浏览器完整性检查和安全级别")
	} else if e2 := try(basic); e2 == nil {
		steps = append(steps, "✓ 已添加 WAF 跳过规则（当前套餐不支持跳过托管规则/SBFM，已跳过其余自定义规则、浏览器完整性检查、安全级别和速率限制）："+expr)
	} else {
		steps = append(steps, ruleErr(e2))
	}
	var bm struct {
		FightMode bool `json:"fight_mode"`
	}
	if e := cfAPI(ctx, tok, "GET", "/zones/"+c.ZoneID+"/bot_management", nil, &bm); e != nil {
		steps = append(steps, "Bot Fight Mode：无法读取（Token 需要 Zone · Bot Management · Read/Edit）。请到 安全性 → 机器人 确认已关闭")
	} else if !bm.FightMode {
		steps = append(steps, "✓ Bot Fight Mode 本来就是关闭的")
	} else if e := cfAPI(ctx, tok, "PUT", "/zones/"+c.ZoneID+"/bot_management", map[string]any{"fight_mode": false}, nil); e != nil {
		steps = append(steps, "Bot Fight Mode 是开启的，但关闭失败（Token 需要 Zone · Bot Management · Edit）："+e.Error()+"。请到 安全性 → 机器人 手动关闭")
	} else {
		steps = append(steps, "✓ 已关闭 Bot Fight Mode（它会拦截所有程序发起的 API 请求）")
	}
	return steps, nil
}

func (a *App) hTunnelCFAllow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	steps, err := a.tunnel.cfAllowAPI(ctx)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "tunnel_cf_allow", "", steps)
	writeJSON(w, 200, map[string]any{"steps": steps})
}
