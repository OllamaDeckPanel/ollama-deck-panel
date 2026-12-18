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
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type OllamaClient struct {
	base  string
	tr    http.RoundTripper // nil = default transport; SSH tunnel for remote devices
	label string
}

func (c *OllamaClient) short() *http.Client {
	if c.tr == nil {
		return shortHTTP
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: c.tr}
}

func (c *OllamaClient) long() *http.Client {
	if c.tr == nil {
		return longHTTP
	}
	return &http.Client{Transport: c.tr}
}

func (c *OllamaClient) name() string {
	if c.label != "" {
		return c.label
	}
	return c.base
}

var shortHTTP = &http.Client{Timeout: 30 * time.Second}
var longHTTP = &http.Client{} // streaming; cancelled via context

func (c *OllamaClient) do(ctx context.Context, method, path string, body any, out any) error {
	return c.doWith(c.short(), ctx, method, path, body, out)
}

// doLong is do without the 60 s timeout (non-streamed generation can take minutes on CPU).
func (c *OllamaClient) doLong(ctx context.Context, method, path string, body any, out any) error {
	return c.doWith(c.long(), ctx, method, path, body, out)
}

func (c *OllamaClient) doWith(hc *http.Client, ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接 Ollama（%s）: %w", c.name(), err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("Ollama 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *OllamaClient) raw(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, method, path, body, &out)
	return out, err
}

func (c *OllamaClient) version(ctx context.Context) (string, error) {
	var v struct{ Version string }
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := c.do(ctx, "GET", "/api/version", nil, &v)
	return v.Version, err
}

// stream posts body and calls fn for each NDJSON line.
func (c *OllamaClient) stream(ctx context.Context, path string, body any, fn func(map[string]any) error) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.long().Do(req)
	if err != nil {
		return fmt.Errorf("无法连接 Ollama（%s）: %w", c.name(), err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			continue
		}
		if e, ok := m["error"].(string); ok && e != "" {
			if u, _ := m["signin_url"].(string); u != "" {
				return &SigninError{Msg: e, URL: u}
			}
			return errors.New(e)
		}
		if err := fn(m); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("Ollama 返回 %d", resp.StatusCode)
	}
	return nil
}

// SigninError means Ollama needs the server to be connected to an ollama.com account.
type SigninError struct {
	Msg string
	URL string
}

func (e *SigninError) Error() string {
	return "需要登录 ollama.com 账号（" + e.Msg + "）。请到「Ollama 服务 → ollama.com 账号」完成登录后重试"
}

func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	var se *SigninError
	if errors.As(err, &se) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unauthorized") || strings.Contains(s, "401") || strings.Contains(s, "sign in") || strings.Contains(s, "signin")
}

// ---------- background tasks ----------

type Task struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`   // running | success | failed | cancelled
	Progress   float64  `json:"progress"` // 0..1, -1 = unknown
	Message    string   `json:"message"`
	Log        []string `json:"log"`
	StartedAt  int64    `json:"started_at"`
	EndedAt    int64    `json:"ended_at,omitempty"`
	NeedSignin bool     `json:"need_signin,omitempty"`
	cancel     context.CancelFunc
}

type TaskManager struct {
	mu    sync.Mutex
	tasks map[string]*Task
	order []string
}

func NewTaskManager() *TaskManager { return &TaskManager{tasks: map[string]*Task{}} }

func (tm *TaskManager) start(typ, title string, fn func(ctx context.Context, t *Task) error) *Task {
	ctx, cancel := context.WithCancel(context.Background())
	t := &Task{ID: randString(12), Type: typ, Title: title, Status: "running", Progress: -1, StartedAt: time.Now().Unix(), cancel: cancel}
	tm.mu.Lock()
	tm.tasks[t.ID] = t
	tm.order = append(tm.order, t.ID)
	if len(tm.order) > 50 {
		old := tm.order[0]
		if ot := tm.tasks[old]; ot != nil && ot.Status != "running" {
			delete(tm.tasks, old)
			tm.order = tm.order[1:]
		}
	}
	tm.mu.Unlock()
	go func() {
		err := fn(ctx, t)
		tm.mu.Lock()
		defer tm.mu.Unlock()
		t.EndedAt = time.Now().Unix()
		switch {
		case ctx.Err() != nil:
			t.Status = "cancelled"
			t.Message = "已取消"
		case err != nil:
			t.Status = "failed"
			t.Message = err.Error()
			if isAuthError(err) {
				t.NeedSignin = true
				if _, ok := err.(*SigninError); !ok {
					t.Message = err.Error() + "。这个模型可能需要登录 ollama.com 账号：到「Ollama 服务 → ollama.com 账号」登录后重试"
				}
			}
		default:
			t.Status = "success"
			t.Progress = 1
			t.Message = "完成"
		}
		cancel()
	}()
	return t
}

func (tm *TaskManager) update(t *Task, fn func(t *Task)) {
	tm.mu.Lock()
	fn(t)
	if len(t.Log) > 500 {
		t.Log = t.Log[len(t.Log)-500:]
	}
	tm.mu.Unlock()
}

func (tm *TaskManager) list() []Task {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	var out []Task
	for i := len(tm.order) - 1; i >= 0; i-- {
		if t := tm.tasks[tm.order[i]]; t != nil {
			c := *t
			c.Log = append([]string(nil), t.Log...)
			out = append(out, c)
		}
	}
	return out
}

func (tm *TaskManager) clearFinished() int {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	n := 0
	var keep []string
	for _, id := range tm.order {
		if t := tm.tasks[id]; t != nil && t.Status != "running" {
			delete(tm.tasks, id)
			n++
			continue
		}
		keep = append(keep, id)
	}
	tm.order = keep
	return n
}

func (tm *TaskManager) cancel(id string) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t := tm.tasks[id]; t != nil && t.cancel != nil && t.Status == "running" {
		t.cancel()
		return true
	}
	return false
}

func (a *App) startPull(c *OllamaClient, dev *Device, name string) *Task {
	return a.tasks.start("pull", "拉取模型 "+name+" → "+dev.Name, func(ctx context.Context, t *Task) error {
		lastStatus := ""
		a.tasks.update(t, func(t *Task) { t.Log = append(t.Log, "名称："+name) })
		return explainPullError(name, c.stream(ctx, "/api/pull", map[string]any{"model": name, "stream": true}, func(m map[string]any) error {
			status, _ := m["status"].(string)
			total, _ := m["total"].(float64)
			completed, _ := m["completed"].(float64)
			a.tasks.update(t, func(t *Task) {
				t.Message = status
				if total > 0 {
					t.Progress = completed / total
					t.Message = fmt.Sprintf("%s  %s / %s", status, humanBytes(completed), humanBytes(total))
				}
				if status != lastStatus {
					t.Log = append(t.Log, status)
				}
			})
			lastStatus = status
			return nil
		}))
	})
}

func humanBytes(b float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for b >= 1024 && i < len(units)-1 {
		b /= 1024
		i++
	}
	return strconv.FormatFloat(b, 'f', 1, 64) + " " + units[i]
}

// ---------- Modelfile → /api/create ----------

// parseModelfile converts the common Modelfile directives into the JSON fields of /api/create.
func parseModelfile(src string) (map[string]any, error) {
	out := map[string]any{}
	params := map[string]any{}
	var messages []map[string]string
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		cmd := strings.ToUpper(parts[0])
		rest := ""
		if len(parts) > 1 {
			rest = strings.TrimSpace(parts[1])
		}
		// multi-line """ ... """ values
		readValue := func(v string) string {
			if strings.HasPrefix(v, `"""`) {
				v = v[3:]
				if idx := strings.Index(v, `"""`); idx >= 0 {
					return v[:idx]
				}
				var sb strings.Builder
				sb.WriteString(v)
				for i++; i < len(lines); i++ {
					if idx := strings.Index(lines[i], `"""`); idx >= 0 {
						sb.WriteString("\n" + lines[i][:idx])
						break
					}
					sb.WriteString("\n" + lines[i])
				}
				return strings.TrimPrefix(sb.String(), "\n")
			}
			if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
				if s, err := strconv.Unquote(v); err == nil {
					return s
				}
			}
			return v
		}
		switch cmd {
		case "FROM":
			out["from"] = rest
		case "SYSTEM":
			out["system"] = readValue(rest)
		case "TEMPLATE":
			out["template"] = readValue(rest)
		case "LICENSE":
			out["license"] = readValue(rest)
		case "PARAMETER":
			kv := strings.SplitN(rest, " ", 2)
			if len(kv) != 2 {
				return nil, fmt.Errorf("第 %d 行 PARAMETER 格式错误", i+1)
			}
			k, v := strings.TrimSpace(kv[0]), readValue(strings.TrimSpace(kv[1]))
			var val any = v
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				val = n
			} else if f, err := strconv.ParseFloat(v, 64); err == nil {
				val = f
			} else if v == "true" || v == "false" {
				val = v == "true"
			}
			if k == "stop" {
				arr, _ := params["stop"].([]any)
				params["stop"] = append(arr, v)
			} else {
				params[k] = val
			}
		case "MESSAGE":
			kv := strings.SplitN(rest, " ", 2)
			if len(kv) != 2 {
				return nil, fmt.Errorf("第 %d 行 MESSAGE 格式错误", i+1)
			}
			messages = append(messages, map[string]string{"role": kv[0], "content": readValue(strings.TrimSpace(kv[1]))})
		case "ADAPTER":
			return nil, errors.New("ADAPTER 暂不支持，请在命令行使用 ollama create")
		default:
			return nil, fmt.Errorf("第 %d 行无法识别的指令: %s", i+1, cmd)
		}
	}
	if out["from"] == nil || out["from"] == "" {
		return nil, errors.New("缺少 FROM 指令")
	}
	if len(params) > 0 {
		out["parameters"] = params
	}
	if len(messages) > 0 {
		out["messages"] = messages
	}
	return out, nil
}

func (a *App) startCreate(c *OllamaClient, dev *Device, name string, req map[string]any) *Task {
	req["model"] = name
	req["stream"] = true
	return a.tasks.start("create", "创建模型 "+name+" → "+dev.Name, func(ctx context.Context, t *Task) error {
		return c.stream(ctx, "/api/create", req, func(m map[string]any) error {
			status, _ := m["status"].(string)
			a.tasks.update(t, func(t *Task) {
				t.Message = status
				t.Log = append(t.Log, status)
			})
			return nil
		})
	})
}

// ---------- recommended model catalog ----------

type CatalogModel struct {
	Name   string  `json:"name"`
	Desc   string  `json:"desc"`
	Kind   string  `json:"kind"`    // chat | code | embed | vision | reasoning
	SizeGB float64 `json:"size_gb"` // download size
	MinRAM float64 `json:"min_ram_gb"`
	CPU    string  `json:"cpu"` // CPU-only experience: good | ok | slow
}

var catalog = []CatalogModel{
	{"qwen3:0.6b", "通义千问 3 极小模型，CPU 上很流畅", "chat", 0.5, 2, "good"},
	{"qwen3:1.7b", "通义千问 3，小机器的中文首选", "chat", 1.4, 3, "good"},
	{"qwen3:4b", "通义千问 3，质量与速度平衡", "chat", 2.5, 5, "ok"},
	{"qwen3:8b", "通义千问 3，质量更好，CPU 上偏慢", "chat", 5.2, 9, "slow"},
	{"qwen2.5:0.5b", "通义千问 2.5 极小模型", "chat", 0.4, 2, "good"},
	{"qwen2.5:1.5b", "通义千问 2.5 小模型", "chat", 1.0, 3, "good"},
	{"qwen2.5:3b", "通义千问 2.5", "chat", 1.9, 4, "ok"},
	{"qwen2.5:7b", "通义千问 2.5，常用主力", "chat", 4.7, 8, "slow"},
	{"llama3.2:1b", "Meta Llama 3.2 小模型（英文为主）", "chat", 1.3, 3, "good"},
	{"llama3.2:3b", "Meta Llama 3.2（英文为主）", "chat", 2.0, 4, "ok"},
	{"gemma3:1b", "Google Gemma 3 小模型", "chat", 0.8, 2, "good"},
	{"gemma3:4b", "Google Gemma 3，支持图片输入", "vision", 3.3, 6, "ok"},
	{"phi4-mini", "微软 Phi-4 mini 3.8B", "chat", 2.5, 5, "ok"},
	{"deepseek-r1:1.5b", "DeepSeek-R1 蒸馏版，带思考过程", "reasoning", 1.1, 3, "ok"},
	{"deepseek-r1:7b", "DeepSeek-R1 蒸馏版 7B", "reasoning", 4.7, 8, "slow"},
	{"qwen2.5-coder:1.5b", "代码补全小模型", "code", 1.0, 3, "good"},
	{"qwen2.5-coder:7b", "代码模型 7B", "code", 4.7, 8, "slow"},
	{"nomic-embed-text", "文本向量（RAG 常用，英文为主）", "embed", 0.3, 1, "good"},
	{"bge-m3", "多语言向量模型，中文效果好", "embed", 1.2, 2, "good"},
	{"mxbai-embed-large", "英文向量模型", "embed", 0.7, 2, "good"},
}
