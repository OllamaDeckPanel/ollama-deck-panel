// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTOTP(t *testing.T) {
	// RFC 6238 test vector (SHA1, secret "12345678901234567890", T=59s -> 94287082 → 287082 for 6 digits)
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	c, err := totpCode(secret, 59/30)
	if err != nil || c != "287082" {
		t.Fatalf("code=%s err=%v", c, err)
	}
	s := newTOTPSecret()
	now := time.Now().Unix() / 30
	code, _ := totpCode(s, now)
	got, ok := totpCheck(s, code, 0)
	if !ok || got != now {
		t.Fatal("current code rejected")
	}
	if _, ok := totpCheck(s, code, now); ok {
		t.Fatal("replayed code accepted")
	}
	if _, ok := totpCheck(s, "000000x", 0); ok {
		t.Fatal("garbage accepted")
	}
}

func TestHFToModel(t *testing.T) {
	cases := map[string]string{
		"https://huggingface.co/bartowski/Qwen2.5-7B-Instruct-GGUF":                                           "hf.co/bartowski/Qwen2.5-7B-Instruct-GGUF",
		"hf.co/bartowski/Qwen2.5-7B-Instruct-GGUF:Q4_K_M":                                                     "hf.co/bartowski/Qwen2.5-7B-Instruct-GGUF:Q4_K_M",
		"https://huggingface.co/bartowski/Qwen2.5-7B-Instruct-GGUF/blob/main/Qwen2.5-7B-Instruct-Q4_K_M.gguf": "hf.co/bartowski/Qwen2.5-7B-Instruct-GGUF:Q4_K_M",
		"https://example.com/files/my-model.Q4_K_M.gguf":                                                      "",
	}
	for in, want := range cases {
		m, direct, err := hfToModel(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if want == "" {
			if direct == "" {
				t.Fatalf("%s: want direct download link, got model=%q direct=%q", in, m, direct)
			}
			continue
		}
		if !strings.HasPrefix(m, want) {
			t.Fatalf("%s: got %q want %q", in, m, want)
		}
	}
}

func TestRebind(t *testing.T) {
	if got := rebind(true, "SELECT a FROM t WHERE x=? AND z=?"); got != "SELECT a FROM t WHERE x=$1 AND z=$2" {
		t.Fatal(got)
	}
	if got := rebind(false, "x=?"); got != "x=?" {
		t.Fatal(got)
	}
}

func TestCosineAndRegion(t *testing.T) {
	if c := cosine([]float64{1, 0}, []float64{1, 0}); c < 0.999 {
		t.Fatal(c)
	}
	if !regionMatch("California, US", []string{"us"}) || regionMatch("Tokyo, JP", []string{"US", "CA"}) || !regionMatch("", nil) {
		t.Fatal("regionMatch")
	}
}

// slow upstream: the client must get keep-alive bytes before the answer, and valid JSON overall
func TestHeartbeatJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hb := newHeartbeat(w, hbJSON, 50*time.Millisecond, 30*time.Millisecond)
		defer hb.done()
		time.Sleep(200 * time.Millisecond)
		hb.Header().Set("Content-Type", "application/json")
		hb.WriteHeader(500) // ignored: 200 already sent
		hb.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("X-OllamaDeck-Heartbeat") != "1" {
		t.Fatalf("status %d hdr %v", resp.StatusCode, resp.Header)
	}
	if !strings.HasPrefix(string(b), " ") {
		t.Fatalf("no heartbeat bytes: %q", b)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil || v["ok"] != true {
		t.Fatalf("body not valid JSON: %q", b)
	}
}

func TestHeartbeatFastPassThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hb := newHeartbeat(w, hbJSON, time.Second, time.Second)
		defer hb.done()
		hb.WriteHeader(404)
		hb.Write([]byte(`{}`))
	}))
	defer srv.Close()
	resp, _ := http.Get(srv.URL)
	if resp.StatusCode != 404 {
		t.Fatal(resp.StatusCode)
	}
}

func TestHeartbeatKind(t *testing.T) {
	if heartbeatKind("/v1/chat/completions", map[string]any{"stream": true}) != hbSSE ||
		heartbeatKind("/v1/chat/completions", map[string]any{}) != hbJSON ||
		heartbeatKind("/api/chat", map[string]any{}) != hbNone ||
		heartbeatKind("/api/chat", map[string]any{"stream": false}) != hbJSON {
		t.Fatal("kinds")
	}
}
