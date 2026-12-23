package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Async jobs: a way around Cloudflare's 100-second limit that needs no open connection.
//
//	POST /async/v1/chat/completions  (any inference/embed path, same body and key)
//	  -> 202 {"id":"job_…","status":"queued","poll_url":"/async/jobs/job_…"}
//	GET  /async/jobs/{id}?wait=60    -> status; result once done (wait = long-poll seconds, max 90)
//	DELETE /async/jobs/{id}          -> cancel
//	GET  /async/jobs                 -> the caller's recent jobs
//
// Jobs run through the same gateway code as normal requests (IP rules, key, scopes, model
// permissions, rate limits, routing, logging), with streaming turned off. They live in memory
// for an hour after they finish; a restart of the panel drops them.

type asyncCtxKey struct{}

type asyncJob struct {
	ID         string          `json:"id"`
	Owner      string          `json:"-"`
	Path       string          `json:"path"`
	Model      string          `json:"model,omitempty"`
	Status     string          `json:"status"` // queued, running, done, error, canceled
	Created    int64           `json:"created_at"`
	Started    int64           `json:"started_at,omitempty"`
	Finished   int64           `json:"finished_at,omitempty"`
	HTTPStatus int             `json:"http_status,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Text       string          `json:"result_text,omitempty"`
	Error      string          `json:"error,omitempty"`
	cancel     context.CancelFunc
	done       chan struct{}
}

type asyncStore struct {
	mu   sync.Mutex
	jobs map[string]*asyncJob
}

var asyncJobs = &asyncStore{jobs: map[string]*asyncJob{}}

const (
	asyncTTL         = time.Hour
	asyncMaxPerOwner = 20
	asyncMaxTotal    = 2000
	asyncMaxResult   = 32 << 20
)

func (s *asyncStore) gc() {
	now := time.Now().Unix()
	for id, j := range s.jobs {
		if j.Finished > 0 && now-j.Finished > int64(asyncTTL/time.Second) {
			delete(s.jobs, id)
		}
	}
}

func (s *asyncStore) snapshot(j *asyncJob) asyncJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *j
	return c
}

// jobRecorder collects the inner response in memory.
type jobRecorder struct {
	h      http.Header
	status int
	buf    bytes.Buffer
	over   bool
}

func (r *jobRecorder) Header() http.Header { return r.h }
func (r *jobRecorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
}
func (r *jobRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	if r.buf.Len()+len(b) > asyncMaxResult {
		r.over = true
		return len(b), nil
	}
	return r.buf.Write(b)
}
func (r *jobRecorder) Flush() {}

func asyncOwner(key *APIKey, ip netip.Addr) string {
	if key != nil {
		return "k:" + strconv.FormatInt(key.ID, 10)
	}
	return "ip:" + ip.String()
}

func asyncTimeout(a *App) time.Duration {
	m, _ := strconv.Atoi(a.getSetting("async_timeout_min"))
	if m <= 0 || m > 24*60 {
		m = 30
	}
	return time.Duration(m) * time.Minute
}

// handleAsync is called by the gateway after the IP rules and the key were checked.
func (a *App) handleAsync(w http.ResponseWriter, r *http.Request, entry string, key *APIKey, ip netip.Addr) {
	owner := asyncOwner(key, ip)
	p := r.URL.Path
	if p == "/async/jobs" || strings.HasPrefix(p, "/async/jobs/") {
		id := strings.TrimPrefix(strings.TrimPrefix(p, "/async/jobs"), "/")
		a.asyncJobEndpoint(w, r, owner, id)
		return
	}
	if r.Method != http.MethodPost {
		openAIError(w, 405, "invalid_request_error", "异步接口只接受 POST，例如 POST /async/v1/chat/completions")
		return
	}
	inner := strings.TrimPrefix(p, "/async")
	scope := classifyPath(http.MethodPost, inner)
	if scope != "inference" && scope != "embed" {
		openAIError(w, 404, "not_found", "异步接口只支持推理和向量接口："+inner)
		return
	}
	if !hasScope(key, scope) {
		openAIError(w, 403, "permission_denied", "此 Key 没有 "+scope+" 权限")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGatewayBody+1))
	if err != nil || len(body) > maxGatewayBody {
		openAIError(w, 400, "invalid_request_error", "读取请求体失败或请求体过大")
		return
	}
	model := ""
	var m map[string]any
	if json.Unmarshal(body, &m) == nil && m != nil {
		model, _ = m["model"].(string)
		if _, has := m["stream"]; has || strings.HasPrefix(inner, "/api/") {
			m["stream"] = false
			delete(m, "stream_options")
			body, _ = json.Marshal(m)
		}
	} else {
		openAIError(w, 400, "invalid_request_error", "请求体不是 JSON")
		return
	}

	asyncJobs.mu.Lock()
	asyncJobs.gc()
	active := 0
	for _, j := range asyncJobs.jobs {
		if j.Owner == owner && j.Finished == 0 {
			active++
		}
	}
	if active >= asyncMaxPerOwner || len(asyncJobs.jobs) >= asyncMaxTotal {
		asyncJobs.mu.Unlock()
		openAIError(w, 429, "rate_limit_exceeded", "未完成的异步任务太多，请先取回结果或稍后再试")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), asyncTimeout(a))
	job := &asyncJob{ID: "job_" + randString(20), Owner: owner, Path: inner, Model: model, Status: "queued",
		Created: time.Now().Unix(), cancel: cancel, done: make(chan struct{})}
	asyncJobs.jobs[job.ID] = job
	asyncJobs.mu.Unlock()

	req := r.Clone(context.WithValue(ctx, asyncCtxKey{}, job.ID))
	req.URL.Path = inner
	req.URL.RawPath = ""
	req.RequestURI = ""
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	go func() {
		defer cancel()
		defer close(job.done)
		asyncJobs.mu.Lock()
		job.Status, job.Started = "running", time.Now().Unix()
		asyncJobs.mu.Unlock()
		rec := &jobRecorder{h: http.Header{}}
		a.gatewayHandler(entry).ServeHTTP(rec, req)
		asyncJobs.mu.Lock()
		defer asyncJobs.mu.Unlock()
		job.Finished = time.Now().Unix()
		job.HTTPStatus = rec.status
		out := rec.buf.Bytes()
		switch {
		case ctx.Err() == context.Canceled && job.Status == "canceled":
		case ctx.Err() == context.DeadlineExceeded:
			job.Status, job.Error = "error", "超过异步任务的最长时间（"+asyncTimeout(a).String()+"）"
		case rec.over:
			job.Status, job.Error = "error", "结果超过 32 MB"
		case rec.status >= 400 || rec.status == 0:
			job.Status = "error"
			var e struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(out, &e) == nil && e.Error.Message != "" {
				job.Error = e.Error.Message
			} else {
				job.Error = strings.TrimSpace(string(out))
			}
			if job.Error == "" {
				job.Error = "请求失败"
			}
		default:
			job.Status = "done"
		}
		if job.Status == "done" || job.Status == "error" && len(out) > 0 {
			if json.Valid(out) {
				job.Result = append(json.RawMessage(nil), out...)
			} else if job.Status == "done" {
				job.Text = string(out)
			}
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Location", "/async/jobs/"+job.ID)
	w.WriteHeader(202)
	json.NewEncoder(w).Encode(map[string]any{"id": job.ID, "status": "queued", "poll_url": "/async/jobs/" + job.ID,
		"hint": "GET poll_url?wait=60 取结果（同一个 Key）；DELETE poll_url 取消；结果保留 1 小时"})
}

func (a *App) asyncJobEndpoint(w http.ResponseWriter, r *http.Request, owner, id string) {
	asyncJobs.mu.Lock()
	asyncJobs.gc()
	if id == "" {
		var list []asyncJob
		for _, j := range asyncJobs.jobs {
			if j.Owner == owner {
				c := *j
				c.Result, c.Text = nil, ""
				list = append(list, c)
			}
		}
		asyncJobs.mu.Unlock()
		sort.Slice(list, func(i, k int) bool { return list[i].Created > list[k].Created })
		if list == nil {
			list = []asyncJob{}
		}
		writeJSON(w, 200, map[string]any{"jobs": list})
		return
	}
	j := asyncJobs.jobs[id]
	asyncJobs.mu.Unlock()
	if j == nil || j.Owner != owner {
		openAIError(w, 404, "not_found", "任务不存在、已过期（结果保留 1 小时），或不属于这个 Key")
		return
	}
	switch r.Method {
	case http.MethodDelete:
		asyncJobs.mu.Lock()
		if j.Finished == 0 {
			j.Status = "canceled"
			j.cancel()
		} else {
			delete(asyncJobs.jobs, id)
		}
		asyncJobs.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	case http.MethodGet:
	default:
		openAIError(w, 405, "invalid_request_error", "只支持 GET / DELETE")
		return
	}
	if wait, _ := strconv.Atoi(r.URL.Query().Get("wait")); wait > 0 {
		if wait > 90 {
			wait = 90 // stay under Cloudflare's 100 s
		}
		select {
		case <-j.done:
		case <-time.After(time.Duration(wait) * time.Second):
		case <-r.Context().Done():
			return
		}
	}
	writeJSON(w, 200, asyncJobs.snapshot(j))
}
