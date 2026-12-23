// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const maxGatewayBody = 32 << 20 // 32 MiB for JSON requests

// classifyPath returns the scope a path needs: "inference", "embed", "read", "models:write" or "" (not allowed).
func classifyPath(method, p string) string {
	switch p {
	case "/v1/chat/completions", "/v1/completions", "/api/chat", "/api/generate":
		return "inference"
	case "/v1/embeddings", "/api/embed", "/api/embeddings":
		return "embed"
	case "/v1/models", "/api/tags", "/api/show", "/api/version", "/api/ps":
		return "read"
	case "/api/pull", "/api/create", "/api/delete", "/api/copy", "/api/push":
		return "models:write"
	}
	if strings.HasPrefix(p, "/v1/models/") {
		return "read"
	}
	if reBlobPath.MatchString(p) {
		return "models:write"
	}
	return ""
}

func hasScope(k *APIKey, s string) bool {
	if s == "read" {
		return true
	}
	if k == nil { // keyless LAN access: inference + embed + read only
		return s == "inference" || s == "embed"
	}
	for _, x := range k.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// openAIError writes an OpenAI-style error JSON.
func openAIError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "type": typ, "code": status, "source": "ollamadeck"}})
}

type reqLog struct {
	ts        time.Time
	key       *APIKey
	ip, entry string
	method    string
	path      string
	model     string
	status    int
	promptTok int64
	complTok  int64
	errMsg    string
	device    int64
	upstream  string // real model when model is a route name
}

func (a *App) writeReqLog(l *reqLog) {
	var keyID any
	keyName := ""
	kid := int64(0)
	if l.key != nil {
		keyID, keyName, kid = l.key.ID, l.key.Name, l.key.ID
	} else if l.status < 400 && l.errMsg == "" {
		keyName = "(局域网免 Key)"
	}
	lat := time.Since(l.ts).Milliseconds()
	l.method, l.path, l.model, l.errMsg = clip(l.method, 20), clip(l.path, 200), clip(l.model, 300), clip(l.errMsg, 2000)
	_, err := a.db.Exec(`INSERT INTO request_logs(ts,api_key_id,key_name,client_ip,entry,method,path,model,status,latency_ms,prompt_tokens,completion_tokens,error,device_id,upstream_model) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.ts.Unix(), keyID, keyName, l.ip, l.entry, l.method, l.path, l.model, l.status, lat, l.promptTok, l.complTok, l.errMsg, l.device, l.upstream)
	if err != nil {
		log.Printf("request log: %v", err)
	}
	if l.status < 400 && (l.key != nil || keyName != "") {
		day := l.ts.Format("2006-01-02")
		a.db.Exec(`INSERT INTO usage_daily(date,api_key_id,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,1,?,?)
			ON CONFLICT(date,api_key_id,model) DO UPDATE SET requests=usage_daily.requests+1, prompt_tokens=usage_daily.prompt_tokens+excluded.prompt_tokens, completion_tokens=usage_daily.completion_tokens+excluded.completion_tokens`,
			day, kid, l.model, l.promptTok, l.complTok)
	}
	if l.key != nil {
		a.db.Exec(`UPDATE api_keys SET last_used_at=?, last_used_ip=? WHERE id=?`, l.ts.Unix(), l.ip, l.key.ID)
	}
}

func clientIP(r *http.Request, entry string) netip.Addr {
	remote, _ := parseIP(r.RemoteAddr)
	if entry == EntryTunnel && trustCFHeader(r, remote) {
		if h := r.Header.Get("CF-Connecting-IP"); h != "" {
			if ip, ok := parseIP(h); ok {
				return ip
			}
		}
	}
	return remote
}

func extractKey(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if strings.HasPrefix(strings.ToLower(h), "bearer ") {
			return strings.TrimSpace(h[7:])
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

func (a *App) gatewayHandler(entry string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l := &reqLog{ts: time.Now(), entry: entry, method: r.Method, path: r.URL.Path}
		ip := clientIP(r, entry)
		l.ip = ip.String()
		fail := func(status int, typ, msg string) {
			l.status, l.errMsg = status, msg
			openAIError(w, status, typ, msg)
			go a.writeReqLog(l)
		}

		if r.URL.Path == "/" || r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"service":"ollamadeck","status":"ok"}`))
			return
		}
		if r.Method == http.MethodOptions {
			setCORS(w)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		setCORS(w)

		isAsync := r.Context().Value(asyncCtxKey{}) != nil
		// Cloudflare quick tunnels refuse past 200 in-flight requests; answer 429 ourselves first.
		// Async jobs hold no Cloudflare connection, so they don't count.
		if entry == EntryTunnel && !isAsync {
			if !a.tgate.acquire(a.tunnelLimit()) {
				fail(429, "rate_limit_exceeded", "外网入口当前并发请求过多，请稍后重试（或改用自有 Cloudflare 隧道 / 直连入口）")
				return
			}
			defer a.tgate.release()
		}

		// 1. global IP rules
		if ok, why := a.acl.checkGlobal(ip, entry); !ok {
			fail(403, "permission_denied", why)
			return
		}
		// 2. API key
		var key *APIKey
		plain := extractKey(r)
		if plain == "" {
			if !(entry == EntryLAN && a.acl.keylessAllowed(ip)) {
				fail(401, "invalid_api_key", "缺少 API Key（Authorization: Bearer <key>）")
				return
			}
		} else {
			k, err := a.lookupKey(plain)
			if err != nil {
				fail(401, "invalid_api_key", "API Key 无效")
				return
			}
			key = k
			l.key = k
			now := time.Now().Unix()
			if k.RevokedAt != nil {
				fail(401, "invalid_api_key", "API Key 已吊销")
				return
			}
			if k.ExpiresAt != nil && *k.ExpiresAt > 0 && *k.ExpiresAt < now {
				fail(401, "invalid_api_key", "API Key 已过期")
				return
			}
			if a.getSetting("allow_key_without_ip") != "1" && !a.acl.keyAllowsEntry(k.ID, entry) {
				fail(403, "permission_denied", "此 Key 没有设置 IP 白名单，已拒绝（只接受白名单内的请求）。请在面板编辑密钥添加允许的 IP")
				return
			}
			if ok, why := a.acl.checkKey(k.ID, ip, entry); !ok {
				fail(403, "permission_denied", "此 Key "+why)
				return
			}
			if sc := classifyPath(r.Method, r.URL.Path); sc == "inference" || sc == "embed" {
				if err := a.planAllows(k.UserID); err != nil {
					fail(planStatus(err), "insufficient_quota", err.Error())
					return
				}
			}
		}
		// async jobs: submit / poll / cancel (only after the IP rules and the key were checked)
		if !isAsync && (r.URL.Path == "/async" || strings.HasPrefix(r.URL.Path, "/async/")) {
			a.handleAsync(w, r, entry, key, ip)
			return
		}
		// 3. path permission
		scope := classifyPath(r.Method, r.URL.Path)
		if scope == "" {
			fail(404, "not_found", "不支持的接口: "+r.URL.Path)
			return
		}
		if !hasScope(key, scope) {
			fail(403, "permission_denied", "此 Key 没有 "+scope+" 权限")
			return
		}
		if !methodAllowed(r.Method, r.URL.Path) {
			fail(405, "invalid_request_error", "这个接口不支持 "+clip(r.Method, 20)+" 方法")
			return
		}
		// 4. model permission (read JSON body)
		injectedUsage := false
		viewer := a.keyViewer(key)
		if scope == "models:write" && !viewer.admin { // the owner may have lost the role since
			fail(403, "permission_denied", "只有管理员的 Key 可以管理模型")
			return
		}
		var reqBody map[string]any // parsed JSON body, nil when there is none
		hbk := hbNone
		var bodyBytes []byte
		if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/api/blobs/") {
			body, err := io.ReadAll(io.LimitReader(r.Body, maxGatewayBody+1))
			if err != nil {
				fail(400, "invalid_request_error", "读取请求体失败")
				return
			}
			if len(body) > maxGatewayBody {
				fail(413, "invalid_request_error", "请求体过大")
				return
			}
			var m map[string]any
			forceRewrite := false
			if err := json.Unmarshal(body, &m); err != nil || m == nil {
				fail(400, "invalid_request_error", "请求体不是有效的 JSON 对象")
				return
			}
			if f := oddField(m); f != "" {
				fail(400, "invalid_request_error", "字段名大小写不正确: "+clip(f, 40))
				return
			}
			model, _ := m["model"].(string)
			if model == "" {
				model, _ = m["name"].(string)
			}
			if model == "" && scope != "models:write" {
				fail(400, "invalid_request_error", "缺少 model")
				return
			}
			if scope == "models:write" {
				for _, k := range []string{"source", "destination", "from"} {
					if s, _ := m[k].(string); s != "" && !a.mayUse(viewer, s, "") {
						fail(403, "permission_denied", "此 Key 或所属用户不允许使用模型 "+clip(s, 200))
						return
					}
				}
			}
			if strings.EqualFold(model, "auto") && scope != "models:write" {
				model = a.pickAuto(viewer, key, scope == "inference")
				if model == "" {
					fail(404, "model_not_found", "model=auto：没有可用的模型")
					return
				}
				if _, has := m["model"]; has || m["name"] == nil {
					m["model"] = model
				} else {
					m["name"] = model
				}
				forceRewrite = true
			}
			l.model = model
			hbk = heartbeatKind(r.URL.Path, m)
			if model != "" && scope != "models:write" {
				switch err := a.checkModel(viewer, model); err {
				case nil:
				case errModelForbidden:
					fail(403, "permission_denied", "此 Key 或所属用户不允许使用模型 "+model)
					return
				default:
					fail(404, "model_not_found", "没有在线设备上有模型 "+model)
					return
				}
			} else if model != "" && !a.mayUse(viewer, model, "") {
				fail(403, "permission_denied", "此 Key 或所属用户不允许使用模型 "+model)
				return
			}
			reqBody = m
			changed := forceRewrite
			if key != nil {
				if p := key.presetPrompt(); p != "" && applyPresetPrompt(r.URL.Path, m, p) {
					changed = true
				}
			}
			// ask Ollama for usage in OpenAI streams so we can count tokens
			if r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/completions" {
				if s, _ := m["stream"].(bool); s {
					so, _ := m["stream_options"].(map[string]any)
					if on, _ := so["include_usage"].(bool); !on {
						if so == nil {
							so = map[string]any{}
						}
						so["include_usage"] = true
						m["stream_options"] = so
						changed = true
						injectedUsage = true
					}
				}
			}
			if changed {
				body, _ = json.Marshal(m)
			}
			bodyBytes = body
			r.ContentLength = int64(len(body))
			r.Header.Set("Content-Length", strconv.Itoa(len(body)))
		}
		// 5. rate limit
		limitID := int64(0)
		rpm, conc := 0, 0
		if key != nil {
			limitID, rpm, conc = key.ID, key.RPMLimit, key.MaxConcurrency
		}
		release, why := a.limiter.acquire(limitID, rpm, conc)
		if release == nil {
			fail(429, "rate_limit_exceeded", why)
			return
		}
		defer release()

		groups := viewer.groups
		// model lists are answered by the gateway itself: the union of all devices the caller may use
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/api/tags") {
			a.gatewayModelList(w, r.URL.Path, viewer)
			l.status = 200
			go a.writeReqLog(l)
			return
		}

		if name := strings.TrimPrefix(r.URL.Path, "/v1/models/"); name != r.URL.Path {
			for _, e := range a.visibleModels(viewer) {
				if normModel(e.Name) == normModel(name) {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(openAIModel(e))
					l.status, l.model = 200, e.Name
					go a.writeReqLog(l)
					return
				}
			}
			fail(404, "model_not_found", "模型不存在: "+name)
			return
		}
		if r.URL.Path == "/api/ps" && !viewer.admin { // would name real models of one device
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"models":[]}`))
			l.status = 200
			go a.writeReqLog(l)
			return
		}

		// 6. pick devices: those that have the model, in the user's group order, fastest first
		var cands []modelPick
		var rt *ModelRoute
		if scope == "models:write" { // manages real models only
			devs, _ := a.route(l.model, groups)
			for _, d := range devs {
				cands = append(cands, modelPick{d, l.model})
			}
		} else {
			cands, rt, _ = a.pickModel(viewer, l.model)
		}
		if rt != nil {
			l.model = rt.Name
		}
		if len(cands) == 0 {
			msg := "没有在线的设备"
			if l.model != "" {
				msg = "没有在线设备上有模型 " + l.model + "（检查模型名，或到面板「设备」页查看设备状态）"
			}
			if len(groups) > 0 {
				msg += "；该密钥所属用户只使用自己选择的设备组"
			}
			fail(404, "model_not_found", msg)
			return
		}

		// 7. proxy, failing over to the next device when one cannot be reached
		var usage usageCounter
		out := w
		if entry == EntryTunnel && hbk != hbNone && !isAsync && a.getSetting("cf_heartbeat") != "0" {
			hb := newHeartbeat(w, hbk, 25*time.Second, 20*time.Second)
			defer hb.done()
			out = hb
		}
		served := false
		finish := func() {
			// an answer cut off half way: the caller pays for what was sent, unless the device failed
			if l.status < 400 && atomic.LoadInt32(&usage.broken) == 1 && r.Context().Err() == nil {
				l.status, l.errMsg = 502, "设备在回答中途断开"
			} else if usage.estimate(reqBody) {
				l.errMsg = hangupNote
			}
			l.promptTok, l.complTok = atomic.LoadInt64(&usage.prompt), atomic.LoadInt64(&usage.completion)
			if l.status == 0 {
				l.status = 200
			}
			go a.writeReqLog(l)
		}
		completed := false
		defer func() { // the proxy panics when an answer is cut off; log it, then let the panic go on
			if !completed {
				finish()
			}
		}()
		for i, pick := range cands {
			dev := pick.dev
			c, err := a.devices.client(dev.ID)
			if err != nil {
				continue
			}
			target, _ := url.Parse(c.base)
			if len(bodyBytes) > 0 || r.Method == http.MethodPost {
				b := bodyBytes
				if rt != nil && reqBody != nil {
					b = withModel(reqBody, pick.model)
				}
				r.Body = io.NopCloser(bytes.NewReader(b))
				r.ContentLength = int64(len(b))
				r.Header.Set("Content-Length", strconv.Itoa(len(b)))
			}
			var ren *renamer
			if rt != nil {
				ren = newRenamer(pick.model, rt.Name)
				l.upstream = pick.model
			}
			unreachable := false
			last := i == len(cands)-1
			proxy := &httputil.ReverseProxy{
				Transport: c.tr,
				Director: func(pr *http.Request) {
					pr.URL.Scheme = target.Scheme
					pr.URL.Host = target.Host
					pr.Host = target.Host
					pr.Header.Del("Authorization")
					pr.Header.Del("X-Api-Key")
					pr.Header.Del("Cookie")
					for _, h := range []string{"CF-Connecting-IP", "X-Forwarded-For", "X-Real-IP", "Origin", "Referer"} {
						pr.Header.Del(h)
					}
				},
				FlushInterval: -1,
				ModifyResponse: func(resp *http.Response) error {
					if !last && scope != "models:write" && tryNext(resp.StatusCode) {
						a.cool.fail(dev.ID, pick.model)
						return errTryNext // nothing sent to the caller yet
					}
					if resp.StatusCode < 400 {
						a.cool.ok(dev.ID, pick.model)
					}
					resp.Header.Del("Access-Control-Allow-Origin")
					resp.Header.Set("X-OllamaDeck-Device", strconv.FormatInt(dev.ID, 10))
					l.status = resp.StatusCode
					if ren != nil {
						if r.URL.Path == "/api/show" && resp.StatusCode == 200 && rt.RealNames == realBlock && !viewer.admin {
							return publicShow(resp)
						}
						ren.fail = resp.StatusCode >= 400
						resp.Header.Del("Content-Length") // the name may have another length
						resp.ContentLength = -1
					}
					resp.Body = &usageReader{rc: resp.Body, u: &usage, dropUsageOnly: injectedUsage, ren: ren}
					return nil
				},
				ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
					if r.Context().Err() == nil && err != errTryNext {
						a.cool.fail(dev.ID, "")
					}
					if !last && r.Context().Err() == nil {
						unreachable = true // nothing written yet: try the next device
						logPickFailure(pick, err)
						return
					}
					l.status, l.errMsg = 502, "设备 "+dev.Name+" 不可用: "+err.Error()
					openAIError(w, 502, "upstream_error", "模型所在设备暂时不可用，请稍后重试")
				},
			}
			l.device = dev.ID
			inf := a.devices.inflightPtr(dev.ID)
			func() {
				atomic.AddInt64(inf, 1)
				defer atomic.AddInt64(inf, -1) // also when the caller hangs up (the proxy panics then)
				proxy.ServeHTTP(out, r)
			}()
			if !unreachable {
				served = true
				break
			}
		}
		if !served {
			l.status, l.errMsg = 502, "没有能连接的设备"
			openAIError(out, 502, "upstream_error", "模型所在设备暂时不可用，请稍后重试")
		}
		completed = true
		finish()
	})
}

// gatewayModelList answers /v1/models and /api/tags from the device caches, filtered by the key.
func (a *App) gatewayModelList(w http.ResponseWriter, path string, v modelViewer) {
	keep := a.visibleModels(v)
	w.Header().Set("Content-Type", "application/json")
	if path == "/api/tags" {
		models := []map[string]any{}
		for _, e := range keep {
			models = append(models, e.Raw)
		}
		json.NewEncoder(w).Encode(map[string]any{"models": models})
		return
	}
	data := []map[string]any{{"id": "auto", "object": "model", "created": 0, "owned_by": "ollamadeck"}}
	for _, e := range keep {
		data = append(data, openAIModel(e))
	}
	json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// pickAutoModel resolves the virtual model "auto": the user's own order first, then the best score.
func (a *App) pickAutoModel(key *APIKey, needChat bool) string {
	return a.pickAuto(a.keyViewer(key), key, needChat)
}

func (a *App) pickAuto(v modelViewer, key *APIKey, needChat bool) string {
	var order []string
	if key != nil {
		order = key.UserModelOrder
	}
	entries := a.visibleModels(v)
	ok := func(e *ModelEntry) bool {
		if needChat {
			for _, c := range e.Capabilities {
				if c == "completion" {
					return true
				}
			}
			return len(e.Capabilities) == 0 && !strings.Contains(strings.ToLower(e.Name), "embed")
		}
		return true
	}
	for _, m := range order {
		for _, e := range entries {
			if normModel(e.Name) == normModel(m) && ok(e) {
				return e.Name
			}
		}
	}
	for _, e := range entries {
		if ok(e) {
			return e.Name
		}
	}
	return ""
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Api-Key")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
}

func filterModelList(resp *http.Response, allowed ...[]string) error {
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		for _, field := range []string{"data", "models"} {
			arr, ok := m[field].([]any)
			if !ok {
				continue
			}
			var keep []any
			for _, it := range arr {
				o, _ := it.(map[string]any)
				name, _ := o["id"].(string)
				if name == "" {
					name, _ = o["name"].(string)
				}
				ok := true
				for _, al := range allowed {
					ok = ok && modelAllowed(al, name)
				}
				if ok {
					keep = append(keep, it)
				}
			}
			if keep == nil {
				keep = []any{}
			}
			m[field] = keep
		}
		body, _ = json.Marshal(m)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

// ---------- token usage sniffing ----------

type usageCounter struct {
	prompt, completion int64
	chunks             int64 // streamed pieces of the answer, about one token each
	broken             int32 // the device failed while answering
}

const hangupNote = "客户端中途断开，用量按已输出的内容估算"

// estimate fills in the counts of an answer that was cut off: Ollama only reports them in the
// last chunk. Nothing is charged when the device never sent any part of the answer.
func (u *usageCounter) estimate(body map[string]any) bool {
	n := atomic.LoadInt64(&u.chunks)
	if n == 0 || atomic.LoadInt64(&u.prompt)+atomic.LoadInt64(&u.completion) > 0 {
		return false
	}
	atomic.StoreInt64(&u.completion, n)
	atomic.StoreInt64(&u.prompt, estimatePromptTokens(body))
	return true
}

// estimatePromptTokens: about 4 ASCII characters or 1.5 other characters per token; images are not counted.
func estimatePromptTokens(body map[string]any) int64 {
	var ascii, other float64
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			for _, r := range x {
				if r < 128 {
					ascii++
				} else {
					other++
				}
			}
		case []any:
			for _, y := range x {
				walk(y)
			}
		case []map[string]any:
			for _, y := range x {
				walk(y)
			}
		case map[string]any:
			for k, y := range x {
				if k != "images" && k != "image_url" && k != "role" && k != "type" {
					walk(y)
				}
			}
		}
	}
	for _, k := range []string{"messages", "prompt", "system", "suffix", "tools"} {
		walk(body[k])
	}
	return int64(ascii/4 + other/1.5)
}

// answerChunk recognises a streamed piece of an answer (OpenAI or Ollama format).
func answerChunk(payload []byte, sse bool) bool {
	if sse {
		return bytes.Contains(payload, []byte(`"choices":[{`))
	}
	return bytes.Contains(payload, []byte(`"done":false`))
}

// usageReader passes the upstream body through line by line, extracting token counts from
// Ollama native (prompt_eval_count/eval_count) and OpenAI-style ("usage") payloads.
// When dropUsageOnly is set, the usage-only SSE chunk we asked for is removed from the stream.
type usageReader struct {
	rc            io.ReadCloser
	u             *usageCounter
	dropUsageOnly bool
	partial       []byte
	out           bytes.Buffer
	eof           bool
	passthrough   bool
	ren           *renamer // set when the caller used a route name
}

const maxLine = 4 << 20

func (ur *usageReader) Read(p []byte) (int, error) {
	for ur.out.Len() == 0 && !ur.eof {
		buf := make([]byte, 32*1024)
		n, err := ur.rc.Read(buf)
		if n > 0 {
			ur.feed(buf[:n])
		}
		if err == io.EOF {
			ur.eof = true
			if len(ur.partial) > 0 {
				ur.processLine(ur.partial)
				ur.partial = nil
			}
		} else if err != nil {
			if !errors.Is(err, context.Canceled) {
				atomic.StoreInt32(&ur.u.broken, 1)
			}
			return 0, err
		}
	}
	if ur.out.Len() > 0 {
		return ur.out.Read(p)
	}
	return 0, io.EOF
}

func (ur *usageReader) feed(b []byte) {
	if ur.passthrough {
		ur.out.Write(b)
		return
	}
	ur.partial = append(ur.partial, b...)
	for {
		i := bytes.IndexByte(ur.partial, '\n')
		if i < 0 {
			break
		}
		line := ur.partial[:i+1]
		ur.processLine(line)
		ur.partial = ur.partial[i+1:]
	}
	limit := maxLine
	if ur.ren != nil {
		limit = 64 << 20 // the model name may come last
	}
	if len(ur.partial) > limit { // huge non-line body (e.g. embeddings): stop parsing
		ur.out.Write(ur.partial)
		ur.partial = nil
		ur.passthrough = true
	}
	// copy remaining partial to a fresh slice to avoid unbounded growth of the backing array
	ur.partial = append([]byte(nil), ur.partial...)
}

func (ur *usageReader) processLine(line []byte) {
	t := bytes.TrimSpace(line)
	payload := t
	isSSE := false
	if bytes.HasPrefix(t, []byte("data:")) {
		payload = bytes.TrimSpace(t[5:])
		isSSE = true
	}
	if answerChunk(payload, isSSE) {
		atomic.AddInt64(&ur.u.chunks, 1)
	}
	if len(payload) > 0 && payload[0] == '{' && (bytes.Contains(payload, []byte(`"usage"`)) || bytes.Contains(payload, []byte(`"eval_count"`)) || bytes.Contains(payload, []byte(`"prompt_eval_count"`))) {
		var m struct {
			Usage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
			} `json:"usage"`
			PromptEval *int64 `json:"prompt_eval_count"`
			Eval       *int64 `json:"eval_count"`
			Choices    []any  `json:"choices"`
		}
		if json.Unmarshal(payload, &m) == nil {
			if m.Usage != nil {
				atomic.StoreInt64(&ur.u.prompt, m.Usage.PromptTokens)
				atomic.StoreInt64(&ur.u.completion, m.Usage.CompletionTokens)
				if isSSE && ur.dropUsageOnly && len(m.Choices) == 0 {
					return // hide the chunk the client did not ask for
				}
			}
			if m.PromptEval != nil {
				atomic.AddInt64(&ur.u.prompt, *m.PromptEval)
			}
			if m.Eval != nil {
				atomic.AddInt64(&ur.u.completion, *m.Eval)
			}
		}
	}
	ur.out.Write(ur.ren.line(line))
}

func (ur *usageReader) Close() error { return ur.rc.Close() }

var _ = fmt.Sprintf
