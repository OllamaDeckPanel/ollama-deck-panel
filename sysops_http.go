// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// sysop runs `helper sysop <op> <json>` as root on the device: locally through sudo,
// remotely over SSH with the uploaded binary. stdin/stdout are streamed.
func (a *App) sysop(ctx context.Context, devID int64, op string, args any, stdin io.Reader, stdout io.Writer) error {
	js, _ := json.Marshal(args)
	var stderr bytes.Buffer
	if devID == 0 {
		devID = a.devices.localID()
	}
	d, err := a.devices.get(devID)
	if err != nil {
		return errors.New("设备不存在")
	}
	if d.Kind == "local" {
		var cmd *exec.Cmd
		if os.Geteuid() == 0 {
			cmd = exec.CommandContext(ctx, a.cfg.SelfBin, "helper", "sysop", op, string(js))
		} else {
			cmd = exec.CommandContext(ctx, "sudo", "-n", a.cfg.SelfBin, "helper", "sysop", op, string(js))
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
		if err := cmd.Run(); err != nil {
			return sysopErr(err, stderr.String())
		}
		return nil
	}
	if _, err := a.ensureRemoteBin(ctx, d, func(string) {}); err != nil {
		return err
	}
	c, err := a.devices.sshClient(devID)
	if err != nil {
		return err
	}
	s, err := c.NewSession()
	if err != nil {
		a.devices.reset(devID)
		return err
	}
	defer s.Close()
	go func() {
		<-ctx.Done()
		s.Signal(ssh.SIGTERM)
		s.Close()
	}()
	cmd := edgeBin + " helper sysop " + shellQuote(op) + " " + shellQuote(string(js))
	if d.Username != "root" {
		cmd = "sudo -n " + cmd
	}
	s.Stdin, s.Stdout, s.Stderr = stdin, stdout, &stderr
	if err := s.Run(cmd); err != nil {
		if strings.Contains(stderr.String(), "No such file") || strings.Contains(stderr.String(), "not found") {
			a.edge.mu.Lock()
			delete(a.edge.binOK, devID)
			a.edge.mu.Unlock()
		}
		return sysopErr(err, stderr.String())
	}
	return nil
}

func sysopErr(err error, stderr string) error {
	msg := strings.TrimSpace(stderr)
	msg = strings.TrimPrefix(msg, "错误: ")
	if msg == "" {
		msg = err.Error()
	}
	if strings.Contains(msg, "a password is required") || strings.Contains(msg, "sudo:") {
		msg = "没有 root 权限执行（本机请重新运行 install.sh 更新 sudoers；远程机的 SSH 用户需要免密 sudo）: " + msg
	}
	return errors.New(msg)
}

func (a *App) sysopJSON(ctx context.Context, devID int64, op string, args any, out any) error {
	var buf bytes.Buffer
	if err := a.sysop(ctx, devID, op, args, nil, &buf); err != nil {
		return err
	}
	return json.Unmarshal(buf.Bytes(), out)
}

func qDevice(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("device"), 10, 64)
	return n
}

func (a *App) sysopHandler(op string, timeout time.Duration, argsFn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		args, err := argsFn(r)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		var out json.RawMessage
		if err := a.sysopJSON(ctx, qDevice(r), op, args, &out); err != nil {
			writeErr(w, 502, err.Error())
			return
		}
		if strings.HasPrefix(op, "fs.") && op != "fs.list" && op != "fs.du" || op == "kill" {
			a.audit(currentUser(r), panelIP(r), "sys_"+op, fmt.Sprint(args), map[string]any{"device": qDevice(r)})
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(out)
	}
}

func pathArg(r *http.Request) (any, error) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = "/"
	}
	if !filepath.IsAbs(p) {
		return nil, errors.New("路径必须以 / 开头")
	}
	return fsArgs{Path: filepath.Clean(p)}, nil
}

func bodyArgs(r *http.Request) (any, error) {
	var a fsArgs
	if err := readJSON(r, &a); err != nil {
		return nil, errors.New("参数错误")
	}
	return a, nil
}

func (a *App) hFsDownload(w http.ResponseWriter, r *http.Request) {
	args, err := pathArg(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	fa := args.(fsArgs)
	view := r.URL.Query().Get("view") == "1"
	if view {
		fa.Limit = 256 << 10
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(filepath.Base(fa.Path)))
	}
	// errors after the first byte can't change the status any more; buffer the first chunk
	pw := &firstWrite{w: w}
	if err := a.sysop(r.Context(), qDevice(r), "fs.read", fa, nil, pw); err != nil && !pw.started {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Del("Content-Disposition")
		writeErr(w, 502, err.Error())
		return
	}
	if !view {
		a.audit(currentUser(r), panelIP(r), "sys_fs.download", fa.Path, map[string]any{"device": qDevice(r)})
	}
}

type firstWrite struct {
	w       http.ResponseWriter
	started bool
}

func (f *firstWrite) Write(b []byte) (int, error) {
	f.started = true
	return f.w.Write(b)
}

func urlPathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// hFsUpload: one ≤ 32 MiB piece of a file, appended at ?offset= (browser sends pieces in order).
func (a *App) hFsUpload(w http.ResponseWriter, r *http.Request) {
	args, err := pathArg(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	fa := args.(fsArgs)
	fa.Offset, _ = strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	var out json.RawMessage
	var buf bytes.Buffer
	if err := a.sysop(r.Context(), qDevice(r), "fs.write", fa, io.LimitReader(r.Body, 64<<20), &buf); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	out = buf.Bytes()
	if fa.Offset == 0 {
		a.audit(currentUser(r), panelIP(r), "sys_fs.upload", fa.Path, map[string]any{"device": qDevice(r)})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

// ---------- security events ----------

type SecEvent struct {
	ID       int64  `json:"id"`
	TS       int64  `json:"ts"`
	DeviceID int64  `json:"device_id"`
	Device   string `json:"device"`
	Level    string `json:"level"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Acked    bool   `json:"acked"`
}

func (a *App) hSecEvents(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT e.id,e.ts,e.device_id,COALESCE(d.name,''),e.level,e.kind,e.title,e.detail,e.acked FROM security_events e LEFT JOIN devices d ON d.id=e.device_id ORDER BY e.id DESC LIMIT 300`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []SecEvent{}
	for rows.Next() {
		var e SecEvent
		rows.Scan(&e.ID, &e.TS, &e.DeviceID, &e.Device, &e.Level, &e.Kind, &e.Title, &e.Detail, &e.Acked)
		out = append(out, e)
	}
	writeJSON(w, 200, out)
}

func (a *App) hSecAck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs   []int64 `json:"ids"`
		All   bool    `json:"all"`
		Clear bool    `json:"clear"`
	}
	readJSON(r, &in)
	switch {
	case in.Clear:
		a.db.Exec(`DELETE FROM security_events WHERE acked=1`)
	case in.All:
		a.db.Exec(`UPDATE security_events SET acked=1`)
	default:
		for _, id := range in.IDs {
			a.db.Exec(`UPDATE security_events SET acked=1 WHERE id=?`, id)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// model integrity check runs as a task (hashing big blobs takes minutes); last result kept per device
var (
	modelCheckMu  sync.Mutex
	modelCheckRes = map[int64]json.RawMessage{}
)

func (a *App) hModelCheck(w http.ResponseWriter, r *http.Request) {
	dev := qDevice(r)
	if dev == 0 {
		dev = a.devices.localID()
	}
	if r.Method == http.MethodGet {
		modelCheckMu.Lock()
		res := modelCheckRes[dev]
		modelCheckMu.Unlock()
		if res == nil {
			writeJSON(w, 200, map[string]any{})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(res)
		return
	}
	full := r.URL.Query().Get("full") == "1"
	d, err := a.devices.get(dev)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	title := "模型快速检查 @ " + d.Name
	if full {
		title = "模型完整校验（计算 SHA-256）@ " + d.Name
	}
	t := a.tasks.start("security", title, func(ctx context.Context, t *Task) error {
		var buf bytes.Buffer
		sig := ""
		if full {
			sig = "full"
		}
		if err := a.sysop(ctx, dev, "sec.models", fsArgs{Signal: sig}, nil, &buf); err != nil {
			return err
		}
		var res struct {
			Models []ModelCheck `json:"models"`
		}
		json.Unmarshal(buf.Bytes(), &res)
		bad := 0
		for _, m := range res.Models {
			if len(m.Bad) > 0 || len(m.Missing) > 0 {
				bad++
				a.secEvent(dev, Finding{Level: "high", Kind: "model_integrity", Title: "模型文件校验失败: " + m.Name, Detail: fmt.Sprintf("哈希不符 %d 个，缺失 %d 个", len(m.Bad), len(m.Missing)), Key: "model:" + m.Name})
			}
		}
		modelCheckMu.Lock()
		modelCheckRes[dev] = buf.Bytes()
		modelCheckMu.Unlock()
		a.tasks.update(t, func(t *Task) {
			t.Message = fmt.Sprintf("检查了 %d 个模型，%d 个有问题", len(res.Models), bad)
		})
		return nil
	})
	writeJSON(w, 202, t)
}

func (a *App) hSecScanNow(w http.ResponseWriter, r *http.Request) {
	dev := qDevice(r)
	if dev == 0 {
		dev = a.devices.localID()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := a.runSecScan(ctx, dev)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (a *App) sysRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/sys/fs", "admin", a.sysopHandler("fs.list", 30*time.Second, pathArg))
	api("GET /panel/api/sys/fs/du", "admin", a.sysopHandler("fs.du", 40*time.Second, pathArg))
	api("POST /panel/api/sys/fs/delete", "admin", a.sysopHandler("fs.delete", 5*time.Minute, bodyArgs))
	api("POST /panel/api/sys/fs/rename", "admin", a.sysopHandler("fs.rename", 30*time.Second, bodyArgs))
	api("POST /panel/api/sys/fs/mkdir", "admin", a.sysopHandler("fs.mkdir", 30*time.Second, bodyArgs))
	api("GET /panel/api/sys/fs/download", "admin", a.hFsDownload)
	api("POST /panel/api/sys/fs/upload", "admin", a.hFsUpload)
	api("GET /panel/api/sys/ps", "admin", a.sysopHandler("ps", 30*time.Second, func(*http.Request) (any, error) { return fsArgs{}, nil }))
	api("POST /panel/api/sys/kill", "admin", a.sysopHandler("kill", 30*time.Second, func(r *http.Request) (any, error) {
		v, err := bodyArgs(r)
		if err != nil {
			return nil, err
		}
		if fa := v.(fsArgs); fa.PID == os.Getpid() && (qDevice(r) == 0 || qDevice(r) == a.devices.localID()) {
			return nil, errors.New("不能结束面板自己的进程（要重启面板请用 systemctl restart ollamadeck）")
		}
		return v, nil
	}))
	api("GET /panel/api/sys/net", "admin", a.sysopHandler("net", 30*time.Second, func(*http.Request) (any, error) { return fsArgs{}, nil }))
	api("GET /panel/api/sys/security/attacks", "admin", a.sysopHandler("sec.attacks", 60*time.Second, func(*http.Request) (any, error) { return fsArgs{}, nil }))
	api("GET /panel/api/sys/security/egress", "admin", a.sysopHandler("sec.egress", 30*time.Second, func(*http.Request) (any, error) { return fsArgs{}, nil }))
	api("POST /panel/api/sys/security/scan", "admin", a.hSecScanNow)
	api("GET /panel/api/sys/security/inspect", "admin", a.hInspectList)
	api("POST /panel/api/sys/security/inspect", "admin", a.hInspectRun)
	api("POST /panel/api/sys/security/inspect/baseline", "admin", a.hInspectAccept)
	api("POST /panel/api/sys/security/inspect/settings", "admin", a.hInspectSettings)
	api("GET /panel/api/sys/security/models", "admin", a.hModelCheck)
	api("POST /panel/api/sys/security/models", "admin", a.hModelCheck)
	api("GET /panel/api/sys/security/events", "admin", a.hSecEvents)
	api("POST /panel/api/sys/security/events/ack", "admin", a.hSecAck)
}
