package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLogIngressParse(t *testing.T) {
	line := `2026-12-21T01:02:03Z INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"ai.example.com\", \"originRequest\":{}, \"service\":\"http://127.0.0.1:8090\"}, {\"hostname\":\"panel.example.com\",\"service\":\"http://localhost:9090\"}, {\"service\":\"http_status:404\"}], \"warp-routing\":{\"enabled\":false}}" version=3`
	r := logIngress([]string{"x", line, "y"})
	if len(r) != 3 || r[0].Hostname != "ai.example.com" || r[0].Service != "http://127.0.0.1:8090" || r[1].Service != "http://localhost:9090" {
		t.Fatalf("%+v", r)
	}
	if !sameService("http://localhost:9090/", "http://127.0.0.1:9090") {
		t.Fatal("localhost should equal 127.0.0.1")
	}
	if m := reDialAddr.FindStringSubmatch(`error="Unable to reach the origin service. dial tcp 127.0.0.1:8090: connect: connection refused"`); m == nil || m[1] != "127.0.0.1:8090" {
		t.Fatal(m)
	}
}

func TestSyncIngress(t *testing.T) {
	var mu sync.Mutex
	var put map[string]any
	remote := "http://127.0.0.1:8090"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		ok := func(res any) { json.NewEncoder(w).Encode(map[string]any{"success": true, "result": res}) }
		if strings.HasSuffix(r.URL.Path, "/configurations") && r.Method == "GET" {
			ok(map[string]any{"config": map[string]any{"ingress": []any{
				map[string]any{"hostname": "ai.example.com", "service": remote},
				map[string]any{"service": "http_status:404"}}}})
			return
		}
		if r.Method == "PUT" {
			json.Unmarshal(b, &put)
			remote = "http://127.0.0.1:8080"
		}
		ok(map[string]any{})
	}))
	defer srv.Close()
	old := cfBase
	cfBase = srv.URL
	defer func() { cfBase = old }()
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "0.0.0.0:9090", TunnelAddr: "127.0.0.1:8080"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := app.encrypt("tok")
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "api", Hostname: "ai.example.com", AccountID: "a", TunnelID: "t", APITokenEnc: tok, TunnelTokenEnc: "x"})
	changed, err := app.tunnel.syncIngress(t.Context())
	if err != nil || !changed || put == nil {
		t.Fatal(changed, err, put)
	}
	if !strings.Contains(mustJSON(put), "127.0.0.1:8080") {
		t.Fatal(put)
	}
	changed, err = app.tunnel.syncIngress(t.Context())
	if err != nil || changed {
		t.Fatal("second sync should be a no-op", changed, err)
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// AWS documented example: GET /test.txt with Range, 2013-05-24.
func TestSigV4AWSExample(t *testing.T) {
	c := &s3Client{region: "us-east-1", ak: "AKIAIOSFODNN7EXAMPLE", sk: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }}
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	c.sign(req, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	want := "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if !strings.HasSuffix(req.Header.Get("Authorization"), "Signature="+want) {
		t.Fatal(req.Header.Get("Authorization"))
	}
}

func TestBackupRoundTrip(t *testing.T) {
	objs := map[string][]byte{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			w.WriteHeader(403)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/bkt/")
		switch r.Method {
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			objs[key] = b
		case "GET":
			if r.URL.Query().Get("list-type") == "2" {
				io.WriteString(w, "<ListBucketResult>")
				for k, v := range objs {
					if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
						io.WriteString(w, "<Contents><Key>"+k+"</Key><Size>"+itoa(len(v))+"</Size></Contents>")
					}
				}
				io.WriteString(w, "<IsTruncated>false</IsTruncated></ListBucketResult>")
				return
			}
			w.Write(objs[key])
		case "DELETE":
			delete(objs, key)
		}
	}))
	defer srv.Close()
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	app.db.Exec(`INSERT INTO users(username,password_hash,role,created_at) VALUES('alice','x','admin',1)`)
	app.audit(nil, "1.2.3.4", "test", "a", nil)
	app.audit(nil, "1.2.3.4", "test", "b", map[string]int{"n": 1})
	if c := app.verifyAuditChain(); !c.OK || c.Checked != 2 {
		t.Fatal(c)
	}
	sec, _ := app.encrypt("sk")
	pass, _ := app.encrypt("correct horse battery")
	app.setSettingJSON("backup", BackupSettings{Enabled: true, Endpoint: srv.URL, Bucket: "bkt", Region: "auto", AccessKey: "ak", SecretEnc: sec, PassEnc: pass, Prefix: "odk/", Keep: 2})
	for i := 0; i < 3; i++ {
		if _, _, err := app.runBackup(t.Context(), "test"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	if len(objs) != 2 {
		t.Fatalf("retention: %d objects", len(objs))
	}
	var key string
	for k := range objs {
		key = k
	}
	if _, err := openBackup(objs[key], "wrong password!"); err == nil {
		t.Fatal("wrong passphrase must fail")
	}
	f, err := openBackup(objs[key], "correct horse battery")
	if err != nil || len(f.Tables["users"]) != 1 {
		t.Fatal(err)
	}
	// restore into a fresh database
	app2, _ := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: "127.0.0.1:0"})
	counts, err := app2.importDB(f)
	if err != nil || counts["users"] != 1 {
		t.Fatal(counts, err)
	}
	var n int
	app2.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username='alice'`).Scan(&n)
	if n != 1 {
		t.Fatal("user not restored")
	}
	if c := app2.verifyAuditChain(); !c.OK {
		t.Fatal(c)
	}
	// tampering breaks the chain
	app2.db.Exec(`UPDATE audit_logs SET target='zzz' WHERE target='a'`)
	if c := app2.verifyAuditChain(); c.OK {
		t.Fatal("tamper not detected")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestRewriteSSHD(t *testing.T) {
	orig := "Include /etc/ssh/sshd_config.d/*.conf\nPort 22\n#Port 2200\nPasswordAuthentication yes\n"
	b1 := []string{odkBlockBegin, "Port 22", "Port 2222", "PubkeyAuthentication yes", odkBlockEnd}
	s1 := rewriteSSHD(orig, b1)
	if !strings.HasPrefix(s1, odkBlockBegin+"\nPort 22\nPort 2222") || !strings.Contains(s1, odkPortComment+"Port 22") {
		t.Fatal(s1)
	}
	b2 := []string{odkBlockBegin, "Port 2222", "PasswordAuthentication no", odkBlockEnd}
	s2 := rewriteSSHD(s1, b2)
	if strings.Count(s2, odkBlockBegin) != 1 || strings.Contains(s2, "Port 22\nPort 2222") || !strings.Contains(s2, "PasswordAuthentication no") {
		t.Fatal(s2)
	}
	if strings.Contains(s2, odkPortComment+odkPortComment) {
		t.Fatal("double comment")
	}
}

func TestDiagnoseManualAlias(t *testing.T) {
	gw := httptest.NewServer(nil) // just to grab a free port, then close
	gwAddr := gw.Listener.Addr().String()
	gw.Close()
	alias := httptest.NewServer(nil)
	aliasAddr := alias.Listener.Addr().String()
	alias.Close()
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: gwAddr})
	if err != nil {
		t.Fatal(err)
	}
	app.setSettingJSON("tunnel", TunnelConfig{Mode: "manual", Hostname: "ai.example.com", TunnelTokenEnc: "x"})
	app.tunnel.addLog(`INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"ai.example.com\",\"service\":\"http://` + aliasAddr + `\"},{\"service\":\"http_status:404\"}]}" version=1`)
	app.tunnel.addLog(`ERR error="Unable to reach the origin service. The service may be down or it may not be responding to traffic from cloudflared: dial tcp ` + aliasAddr + `: connect: connection refused"`)
	d := app.tunnel.diagnose(t.Context(), false)
	var ing *DiagCheck
	for i := range d.Checks {
		if d.Checks[i].Key == "ingress" {
			ing = &d.Checks[i]
		}
	}
	if ing == nil || ing.Status != "fail" || !d.CanRepair {
		t.Fatalf("%+v", d)
	}
	done, err := app.tunnel.repair(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.removeAliases()
	resp, err := http.Get("http://" + aliasAddr + "/health")
	if err != nil {
		t.Fatal(done, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "ollamadeck") {
		t.Fatal(string(b))
	}
}

func TestPlanQuota(t *testing.T) {
	app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('carol','x','user',1)`)
	if err := app.planAllows(uid); err != nil {
		t.Fatal("no plan and not enforced must be allowed", err)
	}
	app.setSetting("plans_enforce", "1")
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPlanNone {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	app.db.Exec(`INSERT INTO user_plans(user_id,product_id,product_name,token_quota,monthly_quota,price_usd,starts_at,expires_at,status,note,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		uid, 1, "p", 100, 0, 1.0, now, now+86400, "active", "", now)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != nil {
		t.Fatal(err)
	}
	app.db.Exec(`INSERT INTO usage_user_daily(date,user_id,source,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,?,?,?,?)`, time.Now().Format("2006-01-02"), uid, "web", "m", 1, 60, 50)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPlanExhausted {
		t.Fatal(err)
	}
	app.db.Exec(`UPDATE user_plans SET token_quota=0, expires_at=? WHERE user_id=?`, now-10, uid)
	invalidatePlanCache(uid)
	if err := app.planAllows(uid); err != errPlanExpired {
		t.Fatal(err)
	}
}
