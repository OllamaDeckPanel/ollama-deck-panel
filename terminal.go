// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Web terminal for devices: a root shell over WebSocket.
// Local device: PTY running "sudo -n <self> helper shell". SSH device: an SSH session with a PTY.
// Opening one needs an admin, a fresh Google Authenticator check and a one-time ticket;
// every session is audited and its output is kept in $DATA/terminal/ for later review.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/websocket"
)

const (
	termIdle       = 30 * time.Minute
	termMaxLog     = 5 << 20
	termMaxSession = 6
)

type termTicket struct {
	user   *User
	device int64
	ip     string
	exp    time.Time
}

type termState struct {
	mu      sync.Mutex
	tickets map[string]termTicket
	active  int
}

var terms = &termState{tickets: map[string]termTicket{}}

func (a *App) terminalEnabled() bool { return a.getSetting("terminal_disabled") != "1" }

// hTermTicket: POST /devices/{id}/terminal → {ticket}. Needs TOTP verified in this session.
func (a *App) hTermTicket(w http.ResponseWriter, r *http.Request) {
	if !a.terminalEnabled() {
		writeErr(w, 403, "网页终端已在“设置”里关闭")
		return
	}
	if !a.requireTOTP(w, r) {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, err := a.devices.get(id); err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	t := randString(32)
	terms.mu.Lock()
	for k, v := range terms.tickets {
		if time.Now().After(v.exp) {
			delete(terms.tickets, k)
		}
	}
	terms.tickets[t] = termTicket{user: currentUser(r), device: id, ip: panelIP(r), exp: time.Now().Add(30 * time.Second)}
	terms.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ticket": t})
}

// termMsg is what the browser sends: input or a resize.
type termMsg struct {
	T string `json:"t"` // i | r | p (ping)
	D string `json:"d,omitempty"`
	C int    `json:"c,omitempty"`
	R int    `json:"r,omitempty"`
}

type termBackend interface {
	io.ReadWriter
	Resize(cols, rows int) error
	Close() error
}

type localTerm struct {
	f   *os.File
	cmd *exec.Cmd
}

func (l *localTerm) Read(p []byte) (int, error)  { return l.f.Read(p) }
func (l *localTerm) Write(p []byte) (int, error) { return l.f.Write(p) }
func (l *localTerm) Resize(c, r int) error {
	return pty.Setsize(l.f, &pty.Winsize{Cols: uint16(c), Rows: uint16(r)})
}
func (l *localTerm) Close() error {
	if l.cmd.Process != nil {
		l.cmd.Process.Signal(syscall.SIGHUP)
	}
	l.f.Close()
	go func() {
		t := time.AfterFunc(3*time.Second, func() { l.cmd.Process.Kill() })
		l.cmd.Wait()
		t.Stop()
	}()
	return nil
}

type sshTerm struct {
	s  *ssh.Session
	in io.WriteCloser
	r  io.Reader
}

func (t *sshTerm) Read(p []byte) (int, error)  { return t.r.Read(p) }
func (t *sshTerm) Write(p []byte) (int, error) { return t.in.Write(p) }
func (t *sshTerm) Resize(c, r int) error       { return t.s.WindowChange(r, c) }
func (t *sshTerm) Close() error                { t.in.Close(); return t.s.Close() }

func (a *App) openTerm(devID int64, cols, rows int) (termBackend, error) {
	d, err := a.devices.get(devID)
	if err != nil {
		return nil, errors.New("设备不存在")
	}
	if d.Kind == "local" {
		var cmd *exec.Cmd
		if os.Geteuid() == 0 {
			cmd = exec.Command(a.cfg.SelfBin, "helper", "shell")
		} else {
			cmd = exec.Command("sudo", "-n", a.cfg.SelfBin, "helper", "shell")
		}
		cmd.Env = []string{"TERM=xterm-256color", "LANG=C.UTF-8", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
		f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
		if err != nil {
			return nil, fmt.Errorf("启动终端失败: %w", err)
		}
		return &localTerm{f: f, cmd: cmd}, nil
	}
	c, err := a.devices.sshClient(devID)
	if err != nil {
		return nil, err
	}
	s, err := c.NewSession()
	if err != nil {
		a.devices.reset(devID)
		return nil, err
	}
	if err := s.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}); err != nil {
		s.Close()
		return nil, err
	}
	in, _ := s.StdinPipe()
	pr, pw := io.Pipe()
	s.Stdout, s.Stderr = pw, pw
	if d.Username == "root" {
		err = s.Shell()
	} else {
		err = s.Start(`sudo -n -i 2>/dev/null || { echo "（没有免密 sudo，以 ` + d.Username + ` 身份登录）"; exec "${SHELL:-/bin/bash}" -l; }`)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	go func() { s.Wait(); pw.Close() }()
	return &sshTerm{s: s, in: in, r: pr}, nil
}

func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// hTermWS: GET /panel/api/terminal/ws?ticket=…&cols=&rows= (WebSocket).
func (a *App) hTermWS(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeErr(w, 403, "来源不一致")
		return
	}
	tk := r.URL.Query().Get("ticket")
	terms.mu.Lock()
	t, ok := terms.tickets[tk]
	delete(terms.tickets, tk)
	busy := terms.active >= termMaxSession
	terms.mu.Unlock()
	u := a.sessionUser(r)
	if !ok || time.Now().After(t.exp) || u == nil || u.ID != t.user.ID {
		writeErr(w, 403, "终端票据无效或已过期，请重新打开")
		return
	}
	if busy {
		writeErr(w, 429, "同时打开的终端太多")
		return
	}
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols < 20 || cols > 500 {
		cols = 120
	}
	if rows < 5 || rows > 200 {
		rows = 32
	}
	websocket.Server{Handshake: func(*websocket.Config, *http.Request) error { return nil }, Handler: func(ws *websocket.Conn) {
		a.runTerm(ws, t, cols, rows)
	}}.ServeHTTP(w, r)
}

func (a *App) runTerm(ws *websocket.Conn, t termTicket, cols, rows int) {
	defer ws.Close()
	terms.mu.Lock()
	terms.active++
	terms.mu.Unlock()
	defer func() { terms.mu.Lock(); terms.active--; terms.mu.Unlock() }()
	be, err := a.openTerm(t.device, cols, rows)
	if err != nil {
		websocket.Message.Send(ws, []byte("\r\n\x1b[31m"+err.Error()+"\x1b[0m\r\n"))
		return
	}
	defer be.Close()
	started := time.Now()
	dir := filepath.Join(a.cfg.DataDir, "terminal")
	os.MkdirAll(dir, 0o700)
	logName := fmt.Sprintf("%s-dev%d-%s.log", started.Format("20060102-150405"), t.device, t.user.Username)
	lf, _ := os.OpenFile(filepath.Join(dir, logName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if lf != nil {
		defer lf.Close()
	}
	a.audit(t.user, t.ip, "terminal_open", strconv.FormatInt(t.device, 10), map[string]string{"log": logName})
	var logged int64
	var mu sync.Mutex
	last := time.Now()
	done := make(chan struct{})
	go func() { // backend -> browser
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, err := be.Read(buf)
			if n > 0 {
				if lf != nil && logged < termMaxLog {
					lf.Write(buf[:n])
					logged += int64(n)
				}
				if websocket.Message.Send(ws, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				websocket.Message.Send(ws, []byte("\r\n\x1b[33m[会话已结束]\x1b[0m\r\n"))
				ws.Close() // ends the receive loop below
				return
			}
		}
	}()
	go func() { // idle watchdog
		tk := time.NewTicker(time.Minute)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				mu.Lock()
				idle := time.Since(last) > termIdle
				mu.Unlock()
				if idle {
					websocket.Message.Send(ws, []byte("\r\n\x1b[33m[30 分钟无操作，已断开]\x1b[0m\r\n"))
					be.Close()
					ws.Close()
					return
				}
			}
		}
	}()
loop:
	for { // browser -> backend
		var raw string
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			break
		}
		var m termMsg
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		switch m.T {
		case "i":
			mu.Lock()
			last = time.Now()
			mu.Unlock()
			if _, err := be.Write([]byte(m.D)); err != nil {
				break loop
			}
		case "r":
			if m.C >= 20 && m.C <= 500 && m.R >= 5 && m.R <= 200 {
				be.Resize(m.C, m.R)
			}
		}
	}
	be.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	a.audit(t.user, t.ip, "terminal_close", strconv.FormatInt(t.device, 10), map[string]any{"seconds": int(time.Since(started).Seconds()), "log": logName})
}

// helperShell replaces the helper with a root login shell (used by the local terminal).
func helperShell() error {
	sh := "/bin/bash"
	if _, err := os.Stat(sh); err != nil {
		sh = "/bin/sh"
	}
	env := []string{"TERM=xterm-256color", "HOME=/root", "USER=root", "LOGNAME=root", "SHELL=" + sh, "LANG=C.UTF-8",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	os.Chdir("/root")
	return syscall.Exec(sh, []string{"-" + filepath.Base(sh)}, env)
}

// ---------- terminal logs ----------

func (a *App) hTermLogs(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(a.cfg.DataDir, "terminal")
	ents, _ := os.ReadDir(dir)
	out := []map[string]any{}
	for i := len(ents) - 1; i >= 0 && len(out) < 200; i-- {
		if fi, err := ents[i].Info(); err == nil && !ents[i].IsDir() {
			out = append(out, map[string]any{"name": ents[i].Name(), "size": fi.Size(), "time": fi.ModTime().Unix()})
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hTermLog(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("name"))
	if !strings.HasSuffix(name, ".log") {
		writeErr(w, 400, "文件名错误")
		return
	}
	f, err := os.Open(filepath.Join(a.cfg.DataDir, "terminal", name))
	if err != nil {
		writeErr(w, 404, "不存在")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	io.Copy(w, f)
}

// pruneTermLogs keeps 90 days of terminal transcripts.
func (a *App) pruneTermLogs(ctx context.Context) {
	dir := filepath.Join(a.cfg.DataDir, "terminal")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 90*24*time.Hour {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
