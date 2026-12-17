// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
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
	if strings.HasPrefix(p, "/api/blobs/") {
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
	_, err := a.db.Exec(`INSERT INTO request_logs(ts,api_key_id,key_name,client_ip,entry,method,path,model,status,latency_ms,prompt_tokens,completion_tokens,error) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.ts.Unix(), keyID, keyName, l.ip, l.entry, l.method, l.path, l.model, l.status, lat, l.promptTok, l.complTok, l.errMsg)
	if err != nil {
		log.Printf("request log: %v", err)
	}
	if l.status < 400 && (l.key != nil || keyName != "") {
		day := l.ts.Format("2006-01-02")
		a.db.Exec(`INSERT INTO usage_daily(date,api_key_id,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,1,?,?)
			ON CONFLICT(date,api_key_id,model) DO UPDATE SET requests=requests+1, prompt_tokens=prompt_tokens+excluded.prompt_tokens, completion_tokens=completion_tokens+excluded.completion_tokens`,
			day, kid, l.model, l.promptTok, l.complTok)
	}
	if l.key != nil {
		a.db.Exec(`UPDATE api_keys SET last_used_at=?, last_used_ip=? WHERE id=?`, l.ts.Unix(), l.ip, l.key.ID)
	}
}

func clientIP(r *http.Request, entry string) netip.Addr {
	remote, _ := parseIP(r.RemoteAddr)
	if entry == EntryTunnel && remote.IsLoopback() {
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
	target, _ := url.Parse(a.cfg.OllamaURL)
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
			if ok, why := a.acl.checkKey(k.ID, ip, entry); !ok {
				fail(403, "permission_denied", "此 Key "+why)
				return
			}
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
		// 4. model permission (read JSON body)
		injectedUsage := false
		if r.Body != nil && r.Method == http.MethodPost && !strings.HasPrefix(r.URL.Path, "/api/blobs/") {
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
			if len(body) > 0 && json.Unmarshal(body, &m) == nil {
				model, _ := m["model"].(string)
				if model == "" {
					model, _ = m["name"].(string)
				}
				l.model = model
				if key != nil && model != "" && !modelAllowed(key.AllowedModels, model) {
					fail(403, "permission_denied", "此 Key 不允许使用模型 "+model)
					return
				}
				if key != nil && model != "" && !modelAllowed(key.UserAllowedModels, model) {
					fail(403, "permission_denied", "此 Key 所属用户不允许使用模型 "+model)
					return
				}
				changed := false
				if key != nil {
					if p := key.presetPrompt(); p != "" && applyPresetPrompt(r.URL.Path, m, p) {
						changed = true
					}
				}
				// ask Ollama for usage in OpenAI streams so we can count tokens
				if r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/completions" {
					if s, _ := m["stream"].(bool); s {
						if _, has := m["stream_options"]; !has {
							m["stream_options"] = map[string]any{"include_usage": true}
							changed = true
							injectedUsage = true
						}
					}
				}
				if changed {
					body, _ = json.Marshal(m)
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.Header.Set("Content-Length", strconv.Itoa(len(body)))
		} else if strings.HasPrefix(r.URL.Path, "/v1/models/") && key != nil {
			m := strings.TrimPrefix(r.URL.Path, "/v1/models/")
			if !modelAllowed(key.AllowedModels, m) || !modelAllowed(key.UserAllowedModels, m) {
				fail(404, "not_found", "模型不存在: "+m)
				return
			}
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

		// 6. proxy
		var usage usageCounter
		proxy := &httputil.ReverseProxy{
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
				resp.Header.Del("Access-Control-Allow-Origin")
				l.status = resp.StatusCode
				if key != nil && (len(key.AllowedModels) > 0 || len(key.UserAllowedModels) > 0) && (r.URL.Path == "/v1/models" || r.URL.Path == "/api/tags") && resp.StatusCode == 200 {
					return filterModelList(resp, key.AllowedModels, key.UserAllowedModels)
				}
				resp.Body = &usageReader{rc: resp.Body, u: &usage, dropUsageOnly: injectedUsage}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				l.status, l.errMsg = 502, "Ollama 不可用: "+err.Error()
				openAIError(w, 502, "upstream_error", "Ollama 服务不可用，请在面板检查 Ollama 状态")
			},
		}
		proxy.ServeHTTP(w, r)
		l.promptTok, l.complTok = atomic.LoadInt64(&usage.prompt), atomic.LoadInt64(&usage.completion)
		if l.status == 0 {
			l.status = 200
		}
		go a.writeReqLog(l)
	})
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

type usageCounter struct{ prompt, completion int64 }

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
	if len(ur.partial) > maxLine { // huge non-line body (e.g. embeddings): stop parsing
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
	ur.out.Write(line)
}

func (ur *usageReader) Close() error { return ur.rc.Close() }

var _ = fmt.Sprintf
