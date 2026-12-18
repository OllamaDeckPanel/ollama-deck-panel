package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const cfBlockedPage = `<!DOCTYPE html><html class="no-js" lang="en-US"><head><title>Attention Required! | Cloudflare</title></head><body><div id="cf-wrapper"><div id="cf-error-details" class="cf-error-details-wrapper"><h1 data-translate="block_headline">Sorry, you have been blocked</h1><h2 class="cf-subheadline">You are unable to access example.com</h2></div><p class="text-13"><span class="cf-footer-item sm:block sm:mb-1">Cloudflare Ray ID: <strong class="font-semibold">a6bcd6189d712f3c</strong></span></p></div></body></html>`

func TestCFBlockDetect(t *testing.T) {
	resp := &http.Response{StatusCode: 403, Header: http.Header{}}
	kind, ray := cfBlock(resp, []byte(cfBlockedPage))
	if kind != "blocked" || ray != "a6bcd6189d712f3c" {
		t.Fatalf("%q %q", kind, ray)
	}
	resp.Header.Set("Cf-Mitigated", "challenge")
	if k, _ := cfBlock(resp, []byte("<html>Just a moment...</html>")); k != "challenge" {
		t.Fatal(k)
	}
	ok := &http.Response{StatusCode: 401, Header: http.Header{}}
	if k, _ := cfBlock(ok, []byte(`{"error":{"source":"ollamadeck"}}`)); k != "" {
		t.Fatal(k)
	}
	if s := shortBody([]byte(cfBlockedPage)); strings.Contains(s, "<") || len(s) > 1000 {
		t.Fatal(s)
	}
}

func TestCFAllowAPI(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var rule map[string]any
	fight := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path)
		ok := func(res any) { json.NewEncoder(w).Encode(map[string]any{"success": true, "result": res}) }
		switch {
		case r.URL.Path == "/zones/z1/rulesets/phases/http_request_firewall_custom/entrypoint" && r.Method == "GET":
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 10003, "message": "not found"}}})
		case r.URL.Path == "/zones/z1/rulesets/phases/http_request_firewall_custom/entrypoint" && r.Method == "PUT":
			var in struct{ Rules []map[string]any }
			json.Unmarshal(b, &in)
			rule = in.Rules[0]
			ok(map[string]any{"id": "rs1", "rules": in.Rules})
		case r.URL.Path == "/zones/z1/bot_management" && r.Method == "GET":
			ok(map[string]any{"fight_mode": fight})
		case r.URL.Path == "/zones/z1/bot_management" && r.Method == "PUT":
			fight = false
			ok(map[string]any{"fight_mode": false})
		default:
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]any{"success": false})
		}
	}))
	defer srv.Close()
	old := cfBase
	cfBase = srv.URL
	defer func() { cfBase = old }()

	app, err := NewApp(&Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := app.encrypt("tok")
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "api", Hostname: "ai.example.com", PanelHostname: "panel.example.com", ZoneID: "z1", APITokenEnc: enc, TunnelTokenEnc: "x"})
	steps, err := app.tunnel.cfAllowAPI(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || !strings.HasPrefix(steps[0], "✓") || !strings.HasPrefix(steps[1], "✓ 已关闭") {
		t.Fatalf("%v", steps)
	}
	if rule["action"] != "skip" || rule["expression"] != `(http.host in {"ai.example.com" "panel.example.com"})` || fight {
		t.Fatalf("%v %v", rule, fight)
	}
	ap := rule["action_parameters"].(map[string]any)
	if ap["ruleset"] != "current" || len(ap["products"].([]any)) == 0 {
		t.Fatal(ap)
	}
}
