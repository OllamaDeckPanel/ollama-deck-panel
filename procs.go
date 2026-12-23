// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// supervised runs a command, restarts it when it exits and keeps its recent output.
type supervised struct {
	name    string
	mu      sync.Mutex
	cancel  context.CancelFunc
	running bool
	pid     int
	started time.Time
	logs    []string
	onLine  func(string)
}

func (s *supervised) addLog(l string) {
	s.mu.Lock()
	s.logs = append(s.logs, l)
	if len(s.logs) > 400 {
		s.logs = s.logs[len(s.logs)-400:]
	}
	cb := s.onLine
	s.mu.Unlock()
	if cb != nil {
		cb(l)
	}
}

func (s *supervised) tail(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	from := len(s.logs) - n
	if from < 0 {
		from = 0
	}
	return append([]string{}, s.logs[from:]...)
}

func (s *supervised) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *supervised) start(mk func(ctx context.Context) *exec.Cmd) {
	s.stop()
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.running = true
	s.started = time.Now()
	s.mu.Unlock()
	go func() {
		backoff := 2 * time.Second
		for ctx.Err() == nil {
			cmd := mk(ctx)
			pr, pw := io.Pipe()
			cmd.Stdout, cmd.Stderr = pw, pw
			t0 := time.Now()
			if err := cmd.Start(); err != nil {
				s.addLog(fmt.Sprintf("启动 %s 失败: %v", s.name, err))
			} else {
				s.mu.Lock()
				s.pid = cmd.Process.Pid
				s.mu.Unlock()
				go func() {
					sc := bufio.NewScanner(pr)
					sc.Buffer(make([]byte, 64*1024), 1<<20)
					for sc.Scan() {
						s.addLog(sc.Text())
					}
				}()
				err := cmd.Wait()
				pw.Close()
				if ctx.Err() != nil {
					break
				}
				s.addLog(fmt.Sprintf("%s 退出: %v，%s 后重启", s.name, err, backoff))
			}
			if time.Since(t0) > time.Minute {
				backoff = 2 * time.Second
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
		}
		s.mu.Lock()
		s.running = false
		s.pid = 0
		s.mu.Unlock()
	}()
}

func (s *supervised) stop() {
	s.mu.Lock()
	c := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if c == nil {
		return
	}
	c()
	for i := 0; i < 80 && s.isRunning(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
}

// ---------- Ollama run by the panel (containers without systemd, e.g. Vast.ai) ----------

type OllamaProcess struct {
	app *App
	sup supervised
}

func findOllamaBin() string {
	for _, p := range []string{"/usr/local/bin/ollama", "/usr/bin/ollama"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("ollama"); err == nil {
		return p
	}
	return ""
}

func portInUse(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (o *OllamaProcess) startIfInstalled() {
	if findOllamaBin() == "" {
		return
	}
	if err := o.start(); err != nil {
		o.sup.addLog(err.Error())
	}
}

func (o *OllamaProcess) start() error {
	bin := findOllamaBin()
	if bin == "" {
		return errors.New("未安装 Ollama，请先在「Ollama 服务」页安装")
	}
	o.sup.name = "ollama"
	if !o.sup.isRunning() && portInUse("127.0.0.1:11434") {
		return errors.New("11434 端口已经被另一个 Ollama 占用（可能是镜像自带或手动启动的）。面板会直接使用它；如需由面板管理，请先结束那个进程")
	}
	env := map[string]string{}
	o.app.getSettingJSON("ollama_env", &env)
	o.sup.start(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin, "serve")
		e := os.Environ()
		for k, v := range env {
			e = append(e, k+"="+v)
		}
		e = append(e, "OLLAMA_HOST=127.0.0.1:11434")
		cmd.Env = e
		return cmd
	})
	return nil
}

func (o *OllamaProcess) stop() { o.sup.stop() }

func (o *OllamaProcess) restart() error {
	o.stop()
	time.Sleep(500 * time.Millisecond)
	return o.start()
}

// validateOllamaEnv checks the panel-editable variables (same rules as the root helper).
func validateOllamaEnv(vars map[string]string) (map[string]string, error) {
	clean := map[string]string{}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := strings.TrimSpace(vars[k])
		if v == "" {
			continue
		}
		if !allowedOllamaEnv[k] {
			return nil, errors.New("不允许设置的变量: " + k)
		}
		if !reEnvVal.MatchString(v) {
			return nil, errors.New("变量值包含非法字符: " + k)
		}
		clean[k] = v
	}
	if d := clean["OLLAMA_MODELS"]; d != "" {
		if !filepath.IsAbs(d) || strings.Contains(d, "..") {
			return nil, errors.New("OLLAMA_MODELS 必须是绝对路径")
		}
		clean["OLLAMA_MODELS"] = filepath.Clean(d)
	}
	return clean, nil
}

// ---------- Cloudflare quick tunnels (temporary *.trycloudflare.com URLs, no account) ----------

type quickTunnel struct {
	sup supervised
	url string
}

type QuickTunnels struct {
	app     *App
	mu      sync.Mutex
	tunnels map[string]*quickTunnel // "panel" | "api"
}

var reTryCF = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

func (q *QuickTunnels) target(kind string) string {
	if kind == "api" {
		return "http://" + q.app.cfg.TunnelAddr
	}
	return "http://" + localPanelAddr(q.app.cfg.PanelAddr)
}

func (q *QuickTunnels) cloudflaredBin() string {
	if _, err := os.Stat(q.app.cfg.Cloudflared); err == nil {
		return q.app.cfg.Cloudflared
	}
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p
	}
	return ""
}

func (q *QuickTunnels) startConfigured() {
	var enabled map[string]bool
	if !q.app.getSettingJSON("quick_tunnels", &enabled) {
		enabled = map[string]bool{}
		if q.app.cfg.QuickTunnel { // first start after install: open the panel
			enabled["panel"] = true
		}
		q.app.setSettingJSON("quick_tunnels", enabled)
	}
	for _, k := range []string{"panel", "api"} {
		if enabled[k] {
			if err := q.start(k); err != nil {
				fmt.Fprintln(os.Stderr, "quick tunnel:", err)
			}
		}
	}
}

func (q *QuickTunnels) setEnabled(kind string, on bool) error {
	var enabled map[string]bool
	q.app.getSettingJSON("quick_tunnels", &enabled)
	if enabled == nil {
		enabled = map[string]bool{}
	}
	enabled[kind] = on
	q.app.setSettingJSON("quick_tunnels", enabled)
	if on {
		return q.start(kind)
	}
	q.stop(kind)
	return nil
}

func (q *QuickTunnels) start(kind string) error {
	bin := q.cloudflaredBin()
	if bin == "" {
		return errors.New("未找到 cloudflared")
	}
	q.stop(kind)
	t := &quickTunnel{}
	t.sup.name = "cloudflared quick tunnel (" + kind + ")"
	urlFile := filepath.Join(q.app.cfg.DataDir, "quick-tunnel-"+kind)
	os.Remove(urlFile)
	t.sup.onLine = func(l string) {
		if u := reTryCF.FindString(l); u != "" && u != "https://api.trycloudflare.com" {
			q.mu.Lock()
			t.url = u
			q.mu.Unlock()
			os.WriteFile(urlFile, []byte(u+"\n"), 0o644)
		}
	}
	q.mu.Lock()
	q.tunnels[kind] = t
	q.mu.Unlock()
	target := q.target(kind)
	t.sup.start(func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, bin, "tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "--url", target)
	})
	return nil
}

func (q *QuickTunnels) stop(kind string) {
	q.mu.Lock()
	t := q.tunnels[kind]
	delete(q.tunnels, kind)
	q.mu.Unlock()
	if t != nil {
		t.sup.stop()
	}
	os.Remove(filepath.Join(q.app.cfg.DataDir, "quick-tunnel-"+kind))
}

func (q *QuickTunnels) stopAll() {
	for _, k := range []string{"panel", "api"} {
		q.mu.Lock()
		t := q.tunnels[k]
		q.mu.Unlock()
		if t != nil {
			t.sup.stop()
		}
	}
}

type QuickStatus struct {
	Enabled bool     `json:"enabled"`
	Running bool     `json:"running"`
	URL     string   `json:"url"`
	Target  string   `json:"target"`
	Logs    []string `json:"logs"`
}

// panelURL is the current temporary address of the panel, "" when there is none.
func (q *QuickTunnels) panelURL() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t := q.tunnels["panel"]; t != nil {
		return t.url
	}
	return ""
}

func (q *QuickTunnels) status() map[string]QuickStatus {
	var enabled map[string]bool
	q.app.getSettingJSON("quick_tunnels", &enabled)
	out := map[string]QuickStatus{}
	for _, k := range []string{"panel", "api"} {
		st := QuickStatus{Enabled: enabled[k], Target: q.target(k), Logs: []string{}}
		q.mu.Lock()
		t := q.tunnels[k]
		if t != nil {
			st.URL = t.url
		}
		q.mu.Unlock()
		if t != nil {
			st.Running = t.sup.isRunning()
			st.Logs = t.sup.tail(30)
		}
		out[k] = st
	}
	return out
}
