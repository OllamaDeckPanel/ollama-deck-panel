// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A caller that hangs up mid-answer still pays for what was sent (Ollama only reports token
// counts in the last chunk, which never arrives).
func TestHangupIsBilled(t *testing.T) {
	app := newTestApp(t)
	app.setSetting("allow_key_without_ip", "1")
	uid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('bob','x','user',1)`)
	_, key, err := app.createKey(uid, KeyInput{Name: "u", Scopes: []string{"inference"}})
	if err != nil {
		t.Fatal(err)
	}
	var dead atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		for i := 0; i < 200; i++ {
			if r.URL.Path == "/api/chat" {
				fmt.Fprintf(w, `{"model":"m:1","message":{"role":"assistant","content":"x"},"done":false}`+"\n")
			} else {
				fmt.Fprintf(w, "data: {\"model\":\"m:1\",\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
			}
			w.(http.Flusher).Flush()
			if dead.Load() && i == 20 {
				panic(http.ErrAbortHandler)
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}))
	defer up.Close()
	app.db.Exec(`DELETE FROM devices`)
	id, _ := app.db.Insert(`INSERT INTO devices(name,kind,created_at) VALUES('d','ssh',1)`)
	app.devices.mu.Lock()
	app.devices.status[id] = &DeviceStatus{Online: true, Models: []string{"m:1"}}
	app.devices.clients[id] = &OllamaClient{base: up.URL}
	app.devices.mu.Unlock()
	gw := httptest.NewServer(app.gatewayHandler(EntryLAN))
	defer gw.Close()

	used := func() (n, p, c int64) {
		app.db.QueryRow(`SELECT COALESCE(SUM(requests),0),COALESCE(SUM(prompt_tokens),0),COALESCE(SUM(completion_tokens),0) FROM usage_daily`).Scan(&n, &p, &c)
		return
	}
	call := func(path string, hangup bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+path, strings.NewReader(`{"model":"m:1","stream":true,"messages":[{"role":"user","content":"`+strings.Repeat("word ", 80)+`"}]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if hangup {
			io.ReadFull(resp.Body, make([]byte, 1500))
			return
		}
		io.Copy(io.Discard, resp.Body)
	}
	for i, path := range []string{"/v1/chat/completions", "/api/chat"} {
		_, p0, c0 := used()
		call(path, true)
		var n, p, c int64
		for j := 0; j < 40 && n != int64(i+1); j++ {
			time.Sleep(50 * time.Millisecond)
			n, p, c = used()
		}
		t.Logf("%s: requests=%d prompt=%d completion=%d", path, n, p-p0, c-c0)
		if n != int64(i+1) || p-p0 < 60 || p-p0 > 160 || c-c0 < 10 || c-c0 > 60 {
			t.Errorf("%s: hang-up not billed", path)
		}
	}
	// the device breaking mid-answer is not the caller's fault: logged, not billed
	n0, _, _ := used()
	dead.Store(true)
	call("/api/chat", false)
	status := 0
	for j := 0; j < 40 && status != 502; j++ {
		time.Sleep(50 * time.Millisecond)
		app.db.QueryRow(`SELECT status FROM request_logs ORDER BY id DESC LIMIT 1`).Scan(&status)
	}
	if n, _, _ := used(); status != 502 || n != n0 {
		t.Errorf("device failure: status %d, billed %d", status, n-n0)
	}
}
