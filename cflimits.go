// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Cloudflare limits that matter for LLM APIs behind a tunnel:
//   - a request with no response bytes for ~100 s gets HTTP 524 (long non-streaming answers,
//     slow model loads on CPU machines);
//   - quick tunnels (trycloudflare) accept at most 200 in-flight requests, then 429;
//   - request bodies over 100 MB are rejected (free/pro plans) — the panel uploads in pieces.
// The heartbeat writer below keeps the connection alive for non-streaming JSON answers by
// sending the 200 header early and then whitespace (valid before a JSON value), and SSE
// comments for OpenAI-style streams. Native Ollama NDJSON streams get nothing extra:
// blank lines would break some clients.

import (
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type hbKind int

const (
	hbNone hbKind = iota
	hbJSON
	hbSSE
)

type heartbeatWriter struct {
	w       http.ResponseWriter
	mu      sync.Mutex
	kind    hbKind
	started bool // we sent the header ourselves
	real    bool // the proxy has started its response
	stop    chan struct{}
	once    sync.Once
}

func newHeartbeat(w http.ResponseWriter, kind hbKind, after, every time.Duration) *heartbeatWriter {
	h := &heartbeatWriter{w: w, kind: kind, stop: make(chan struct{})}
	go func() {
		t := time.NewTimer(after)
		defer t.Stop()
		for {
			select {
			case <-h.stop:
				return
			case <-t.C:
			}
			h.mu.Lock()
			if h.real {
				h.mu.Unlock()
				return
			}
			if !h.started {
				h.started = true
				hd := h.w.Header()
				if h.kind == hbSSE {
					hd.Set("Content-Type", "text/event-stream")
				} else {
					hd.Set("Content-Type", "application/json")
				}
				hd.Set("Cache-Control", "no-cache")
				hd.Set("X-Accel-Buffering", "no")
				hd.Set("X-OllamaDeck-Heartbeat", "1")
				h.w.WriteHeader(200)
			}
			if h.kind == hbSSE {
				h.w.Write([]byte(": keep-alive\n\n"))
			} else {
				h.w.Write([]byte(" "))
			}
			if f, ok := h.w.(http.Flusher); ok {
				f.Flush()
			}
			h.mu.Unlock()
			t.Reset(every)
		}
	}()
	return h
}

func (h *heartbeatWriter) done() { h.once.Do(func() { close(h.stop) }) }

func (h *heartbeatWriter) Header() http.Header { return h.w.Header() }

func (h *heartbeatWriter) WriteHeader(code int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.real = true
	if h.started {
		return // status already sent as 200; an error body still follows
	}
	h.w.WriteHeader(code)
}

func (h *heartbeatWriter) Write(b []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.real = true
	return h.w.Write(b)
}

func (h *heartbeatWriter) Flush() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if f, ok := h.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (h *heartbeatWriter) Unwrap() http.ResponseWriter { return h.w }

// heartbeatKind decides whether a request needs keep-alive bytes.
func heartbeatKind(path string, body map[string]any) hbKind {
	stream, has := body["stream"].(bool)
	switch path {
	case "/v1/chat/completions", "/v1/completions", "/v1/responses":
		if has && stream {
			return hbSSE
		}
		return hbJSON
	case "/api/chat", "/api/generate":
		if has && !stream { // Ollama native streams by default
			return hbJSON
		}
		return hbNone
	case "/api/embed", "/api/embeddings", "/v1/embeddings":
		return hbJSON
	}
	return hbNone
}

// tunnelGate caps in-flight requests on the tunnel entry (quick tunnels allow 200).
type tunnelGate struct {
	n       int64
	mu      sync.Mutex
	limit   int64
	checked time.Time
}

func (a *App) tunnelLimit() int64 {
	g := &a.tgate
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.checked) < 10*time.Second {
		return g.limit
	}
	g.checked = time.Now()
	g.limit = a.computeTunnelLimit()
	return g.limit
}

func (a *App) computeTunnelLimit() int64 {
	if v, err := strconv.ParseInt(a.getSetting("tunnel_max_inflight"), 10, 64); err == nil && v > 0 {
		return v
	}
	if a.quick.status()["api"].Running {
		return 180
	}
	return 0
}

func (g *tunnelGate) acquire(limit int64) bool {
	if atomic.AddInt64(&g.n, 1) > limit && limit > 0 {
		atomic.AddInt64(&g.n, -1)
		return false
	}
	return true
}

func (g *tunnelGate) release() { atomic.AddInt64(&g.n, -1) }
