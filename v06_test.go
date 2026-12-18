package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPanelHostnameModes(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path)
		ok := func(res any) { json.NewEncoder(w).Encode(map[string]any{"success": true, "result": res}) }
		switch {
		case r.URL.Path == "/zones/z2" && r.Method == "GET":
			ok(map[string]any{"id": "z2", "name": "other.net"})
		case strings.HasSuffix(r.URL.Path, "/dns_records") && r.Method == "GET":
			ok([]any{})
		case strings.HasSuffix(r.URL.Path, "/dns_records") && r.Method == "POST":
			ok(map[string]any{"id": "rec-panel"})
		default:
			ok(map[string]any{})
		}
	}))
	defer srv.Close()
	old := cfBase
	cfBase = srv.URL
	defer func() { cfBase = old }()
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "0.0.0.0:9090", TunnelAddr: "127.0.0.1:8080"})
	if err != nil {
		t.Fatal(err)
	}
	// manual mode: remembers a full hostname
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "manual", Hostname: "ai.example.com", TunnelTokenEnc: "x"})
	if _, err := app.tunnel.setPanelHostname(t.Context(), "panel", "", false); err == nil {
		t.Fatal("manual mode must need a full hostname")
	}
	c, err := app.tunnel.setPanelHostname(t.Context(), "Panel.Example.com", "", false)
	if err != nil || c.PanelHostname != "panel.example.com" {
		t.Fatal(c, err)
	}
	// API mode on another zone of the account
	enc, _ := app.encrypt("tok")
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "api", Hostname: "ai.example.com", ZoneID: "z1", AccountID: "a1", TunnelID: "t1", APITokenEnc: enc, TunnelTokenEnc: "x"})
	c, err = app.tunnel.setPanelHostname(t.Context(), "admin", "z2", false)
	if err != nil || c.PanelHostname != "admin.other.net" || c.PanelZoneID != "z2" || c.PanelDNSID != "rec-panel" {
		t.Fatal(c, err)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "PUT /accounts/a1/cfd_tunnel/t1/configurations") || !strings.Contains(joined, "POST /zones/z2/dns_records") {
		t.Fatal(joined)
	}
	// unbinding deletes the record in the panel's zone
	calls = nil
	if _, err := app.tunnel.setPanelHostname(t.Context(), "", "", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "DELETE /zones/z2/dns_records/rec-panel") {
		t.Fatal(calls)
	}
}

func TestUserUsageSQLite(t *testing.T) {
	app, err := NewApp(&Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app.db.Exec(`INSERT INTO users(id,username,password_hash,role,created_at) VALUES(7,'carol','x','user',1)`)
	u := app.userByID(7)
	if u == nil {
		t.Fatal("no user")
	}
	app.recordUserUsage(userUsage{user: u, source: "web", model: "qwen3", start: time.Now(), prompt: 10, complete: 20})
	app.recordUserUsage(userUsage{user: u, source: "telegram", model: "qwen3", start: time.Now(), prompt: 1, complete: 2})
	var n, p, c int64
	if err := app.db.QueryRow(`SELECT SUM(requests),SUM(prompt_tokens),SUM(completion_tokens) FROM `+usageUnion+` WHERE t.uid=?`, 7).Scan(&n, &p, &c); err != nil {
		t.Fatal(err)
	}
	if n != 2 || p != 11 || c != 22 {
		t.Fatal(n, p, c)
	}
	var label string
	app.db.QueryRow(`SELECT t.klabel FROM ` + usageUnion + ` WHERE t.src='网页对话'`).Scan(&label)
	if label != "网页对话 · carol" {
		t.Fatal(label)
	}
}

func TestNDJSONUsage(t *testing.T) {
	var n ndjsonUsage
	n.feed([]byte(`{"message":{"content":"a"},"done":false}` + "\n" + `{"done":true,"prompt_eval`))
	n.feed([]byte(`_count":12,"eval_count":34}`))
	n.flush()
	if n.prompt != 12 || n.compl != 34 {
		t.Fatal(n.prompt, n.compl)
	}
}

func TestUnsuitableReason(t *testing.T) {
	if unsuitableReason(benchFailReason(errErr("model requires more system memory"), "", 0)) != "内存不足" {
		t.Fatal()
	}
	if unsuitableReason("测试被取消") != "" {
		t.Fatal()
	}
}

type errErr string

func (e errErr) Error() string { return string(e) }
