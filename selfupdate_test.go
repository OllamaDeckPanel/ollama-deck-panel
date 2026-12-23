package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsUpdate(t *testing.T) {
	for _, c := range []struct {
		tag, cur string
		want     bool
	}{
		{"v0.10.1", "0.10.0", true},
		{"v0.10.0", "0.9.9", true},
		{"v0.10.0", "0.10.0", false},
		{"v0.9.0", "0.10.0", false},
		{"v0.12.0", "0.11.0-commercial", true}, // the former commercial edition moves to the only one
		{"v0.11.0", "0.11.0-commercial", false},
		{"v0.12.0-commercial", "0.11.0", false}, // never the other way round
		{"v0.12.0-commercial", "0.11.0-commercial", false},
		{"v0.11.0-rc1", "0.10.0", false},
		{"v0.11.0/../../x", "0.10.0", false},
		{"0.11.0", "0.10.0", false},
	} {
		if got := isUpdate(c.tag, c.cur); got != c.want {
			t.Errorf("isUpdate(%q, %q) = %v", c.tag, c.cur, got)
		}
	}
}

func TestUpdateCheckAndApply(t *testing.T) {
	bin := "ollamadeck-linux-" + runtime.GOARCH
	files := `[{"name":"SHA256SUMS","state":"uploaded"},{"name":"` + bin + `","state":"uploaded"}]`
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(`[
			{"tag_name":"v99.0.1","assets":` + files + `},
			{"tag_name":"v99.1.0-commercial","assets":` + files + `},
			{"tag_name":"v99.0.3","assets":[]},
			{"tag_name":"v99.0.4","draft":true,"assets":` + files + `},
			{"tag_name":"v99.0.2","assets":` + files + `},
			{"tag_name":"v0.0.1","assets":` + files + `}]`))
	}))
	defer srv.Close()
	t.Setenv("OLLAMADECK_UPDATE_API", srv.URL)
	t.Setenv("OLLAMADECK_UPDATE_DIR", t.TempDir())
	app := newTestApp(t)

	got := app.checkUpdate(context.Background())
	var tags []string
	for _, r := range got.Newer {
		tags = append(tags, r.Tag)
	}
	if s := strings.Join(tags, " "); got.Error != "" || s != "v99.0.3 v99.0.2 v99.0.1" {
		t.Fatalf("newer = %q, error %q", s, got.Error)
	}
	if got.Newer[0].Ready || !got.Newer[1].Ready {
		t.Fatal("ready must follow the attached files")
	}

	// a failed check keeps the known releases and says why
	status = 500
	if c := app.checkUpdate(context.Background()); c.Error == "" || len(c.Newer) != 3 {
		t.Fatalf("after failure: %+v", c)
	}

	h := app.panelHandler()
	anon := &tclient{t: t, h: h, cookies: map[string]*http.Cookie{}}
	if code, _, _ := anon.do("POST", "/panel/api/update/apply", map[string]string{"tag": "v99.0.2"}); code != 401 {
		t.Fatalf("anonymous apply: %d", code)
	}
	app.db.Exec(`INSERT INTO users(username,password_hash,role,created_at) VALUES('root',?,'admin',0),('bob',?,'user',0)`, hashPassword("password1"), hashPassword("password1"))
	login := func(name string) *tclient {
		c := &tclient{t: t, h: h, cookies: map[string]*http.Cookie{}}
		if code, body, _ := c.do("POST", "/panel/api/auth/login", map[string]string{"username": name, "password": "password1"}); code != 200 {
			t.Fatalf("login %s: %d %v", name, code, body)
		}
		return c
	}
	bob, admin := login("bob"), login("root")
	for _, p := range [][2]string{{"GET", "/panel/api/update"}, {"POST", "/panel/api/update/apply"}, {"POST", "/panel/api/update/check"}, {"PUT", "/panel/api/update"}} {
		if code, _, _ := bob.do(p[0], p[1], map[string]string{"tag": "v99.0.2"}); code != 403 {
			t.Errorf("user %s %s: %d", p[0], p[1], code)
		}
	}
	if code, _, _ := admin.do("POST", "/panel/api/update/apply", map[string]string{"tag": "v99.0.3"}); code != 409 {
		t.Errorf("release without files: %d", code)
	}
	if code, _, _ := admin.do("POST", "/panel/api/update/apply", map[string]string{"tag": "v99.1.0-commercial"}); code != 400 {
		t.Errorf("former commercial edition: %d", code)
	}
}

func TestInterruptedUpdate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OLLAMADECK_UPDATE_DIR", dir)
	if readUpdateStatus() != nil {
		t.Fatal("no status expected")
	}
	// PID 0 with an old start time: the worker is gone
	st := &UpdateStatus{State: "running", From: Version, To: "99.0.0", StartedAt: 1}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if s := readUpdateStatus(); s.State != "failed" || s.Error == "" {
		t.Fatalf("%+v", s)
	}
	st.To = Version
	st.save()
	if s := readUpdateStatus(); s.State != "success" {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "status.json.new")); err == nil {
		t.Fatal("temporary file left behind")
	}
}
