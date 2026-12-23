// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Update monitor and one-click update of OllamaDeck itself.
//
// Panel side: every 6 h read the GitHub Releases of this machine's channel (main: vX.Y.Z,
// commercial: vX.Y.Z-commercial), remember the result, push a new version once to the admins'
// Telegram. "Update" starts `helper update-start`.
//
// Root side: update-start validates the request and launches `helper update-run` outside the
// panel's own process tree (systemd-run, or a new session in a container), because the update has
// to survive the panel being restarted. update-run downloads the binary, checks its SHA-256 and
// version, swaps it in, restarts the panel and waits until it answers; if it does not, the previous
// binary is put back. Database migrations only ever add tables and columns, so the previous
// version keeps working on a database the new one has already opened.
//
// Only a newer release of the same channel is accepted. Service files, sudoers and the config stay
// as they are; those are still install.sh's job.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	updateService  = "ollamadeck"
	updateStart    = "/usr/local/bin/ollamadeck-start" // container mode, written by install.sh
	updateEvery    = 6 * time.Hour
	updateMaxBytes = 500 << 20
)

// how long a restarted panel may take to answer (it migrates the database first)
var updateHealthWait = 2 * time.Minute

var reRelease = regexp.MustCompile(`^v([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})(-commercial)?$`)

func updateRepo() string { return env("OLLAMADECK_REPO", "OllamaDeckPanel/ollama-deck-panel") }

// The two bases can be pointed at a mock in tests.
func updateAPI() string { return env("OLLAMADECK_UPDATE_API", "https://api.github.com") }
func updateDL() string  { return env("OLLAMADECK_UPDATE_DL", "https://github.com") }

// updateDir belongs to root; the panel only reads status.json from it.
func updateDir() string { return env("OLLAMADECK_UPDATE_DIR", "/var/lib/ollamadeck-update") }

func channelOf(version string) string {
	if strings.HasSuffix(version, "-commercial") {
		return "commercial"
	}
	return "main"
}

func parseRelease(tag string) (v [3]int, channel string, ok bool) {
	m := reRelease.FindStringSubmatch(tag)
	if m == nil {
		return v, "", false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, channelOf(tag), true
}

// isUpdate reports whether tag is a newer release than current in the same channel.
func isUpdate(tag, current string) bool {
	n, nc, ok1 := parseRelease(tag)
	c, cc, ok2 := parseRelease("v" + strings.TrimPrefix(current, "v"))
	if !ok1 || !ok2 || nc != cc {
		return false
	}
	for i := range n {
		if n[i] != c[i] {
			return n[i] > c[i]
		}
	}
	return false
}

func updateClient(proxy string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		if u, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: tr}
}

// ---------- status shared between the root side and the panel ----------

type UpdateStatus struct {
	State      string   `json:"state"` // running | success | failed | rolled_back
	Step       string   `json:"step"`
	Progress   float64  `json:"progress"` // download, 0..1; -1 = not downloading
	From       string   `json:"from"`
	To         string   `json:"to"`
	Error      string   `json:"error,omitempty"`
	Log        []string `json:"log"`
	PID        int      `json:"pid"`
	StartedAt  int64    `json:"started_at"`
	FinishedAt int64    `json:"finished_at,omitempty"`
}

func (s *UpdateStatus) save() error {
	b, _ := json.Marshal(s)
	p := filepath.Join(updateDir(), "status.json")
	if err := os.WriteFile(p+".new", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

// readUpdateStatus returns nil if no update ever ran. A "running" status whose process is gone
// (machine rebooted, process killed) is resolved by looking at the version that runs now.
func readUpdateStatus() *UpdateStatus {
	b, err := os.ReadFile(filepath.Join(updateDir(), "status.json"))
	if err != nil {
		return nil
	}
	var s UpdateStatus
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	if s.State == "running" {
		alive := false
		if s.PID > 0 {
			cl, _ := os.ReadFile("/proc/" + strconv.Itoa(s.PID) + "/cmdline")
			alive = bytes.Contains(cl, []byte("update-run"))
		} else {
			alive = time.Since(time.Unix(s.StartedAt, 0)) < 30*time.Second
		}
		if !alive {
			s.FinishedAt = s.StartedAt
			if Version == s.To {
				s.State = "success"
			} else {
				s.State, s.Error = "failed", "更新过程被中断（可能是服务器重启），当前仍在运行 "+Version
			}
		}
	}
	return &s
}

// ---------- root side ----------

type updateRequest struct {
	Tag   string `json:"tag"`
	Proxy string `json:"proxy,omitempty"`
}

func (r updateRequest) check() error {
	if _, _, ok := parseRelease(r.Tag); !ok {
		return errors.New("版本号格式错误")
	}
	if !isUpdate(r.Tag, Version) {
		return fmt.Errorf("%s 不是当前版本 %s 同一版本线的更新版本", r.Tag, Version)
	}
	if r.Proxy != "" {
		u, err := url.Parse(r.Proxy)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.Host == "" {
			return errors.New("代理地址格式错误")
		}
	}
	return nil
}

type updater struct {
	bin       string
	panelAddr string
	dataDir   string
	systemd   bool
	st        *UpdateStatus
}

func newUpdater(cfg *Config) (*updater, error) {
	bin, err := filepath.EvalSymlinks(cfg.SelfBin)
	if err != nil {
		return nil, err
	}
	u := &updater{bin: bin, panelAddr: cfg.PanelAddr, dataDir: cfg.DataDir}
	if fi, err := os.Stat("/run/systemd/system"); err == nil && fi.IsDir() &&
		exec.Command("systemctl", "is-active", "--quiet", updateService).Run() == nil {
		u.systemd = true
		return u, nil
	}
	if _, err := os.Stat(updateStart); err != nil {
		return nil, errors.New("这个面板不是用 install.sh 安装的，无法一键更新。请重新运行安装命令更新")
	}
	for _, pid := range u.panelPIDs() {
		if pid == 1 {
			return nil, errors.New("面板是这个容器的主进程，重启面板会让容器停止，无法一键更新。请重新运行安装命令或更新镜像")
		}
	}
	return u, nil
}

// panelPIDs finds "<bin> serve" processes (same rule as install.sh). Zombies have no cmdline.
func (u *updater) panelPIDs() []int {
	var out []int
	for _, pid := range listPIDs() {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil {
			continue
		}
		f := strings.Split(string(b), "\x00")
		if len(f) >= 2 && f[0] == u.bin && f[1] == "serve" {
			out = append(out, pid)
		}
	}
	return out
}

func lockUpdate() (*os.File, error) {
	if err := os.MkdirAll(updateDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(updateDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("已经有一个更新在进行")
	}
	return f, nil
}

// helperUpdateStart: JSON request on stdin. Returns once the detached worker is running.
func helperUpdateStart(r io.Reader) error {
	var req updateRequest
	if err := json.NewDecoder(io.LimitReader(r, 1<<16)).Decode(&req); err != nil {
		return err
	}
	if err := req.check(); err != nil {
		return err
	}
	u, err := newUpdater(loadConfig())
	if err != nil {
		return err
	}
	lock, err := lockUpdate()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(req)
	// root only: a proxy URL may contain a password
	if err := os.WriteFile(filepath.Join(updateDir(), "request.json"), b, 0o600); err != nil {
		lock.Close()
		return err
	}
	st := &UpdateStatus{State: "running", Step: "准备更新", Progress: -1, From: Version, To: strings.TrimPrefix(req.Tag, "v"), Log: []string{}, StartedAt: time.Now().Unix()}
	err = st.save()
	lock.Close() // the worker takes it over
	if err != nil {
		return err
	}
	if u.systemd {
		// a transient unit: "systemctl restart ollamadeck" kills everything in the panel's own cgroup
		var out []byte
		out, err = exec.Command("systemd-run", "--quiet", "--collect", "--unit=ollamadeck-update", u.bin, "helper", "update-run").CombinedOutput()
		if err != nil {
			err = fmt.Errorf("无法启动更新进程: %v %s", err, strings.TrimSpace(string(out)))
		}
	} else {
		cmd := exec.Command(u.bin, "helper", "update-run")
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = cmd.Start(); err == nil {
			cmd.Process.Release()
		}
	}
	if err != nil {
		st.State, st.Error, st.FinishedAt = "failed", err.Error(), time.Now().Unix()
		st.save()
	}
	return err
}

// helperUpdateRun is the detached worker.
func helperUpdateRun() error {
	lock, err := lockUpdate()
	if err != nil {
		return err
	}
	defer lock.Close()
	b, err := os.ReadFile(filepath.Join(updateDir(), "request.json"))
	if err != nil {
		return err
	}
	os.Remove(filepath.Join(updateDir(), "request.json"))
	var req updateRequest
	if err := json.Unmarshal(b, &req); err != nil {
		return err
	}
	st := &UpdateStatus{State: "running", Progress: -1, From: Version, To: strings.TrimPrefix(req.Tag, "v"), Log: []string{}, PID: os.Getpid(), StartedAt: time.Now().Unix()}
	if old := readUpdateStatus(); old != nil && old.State == "running" {
		st.StartedAt = old.StartedAt
	}
	finish := func(state string, err error) error {
		st.State, st.Progress, st.FinishedAt = state, -1, time.Now().Unix()
		if err != nil {
			st.Error = err.Error()
		}
		st.save()
		return err
	}
	if err := req.check(); err != nil {
		return finish("failed", err)
	}
	u, err := newUpdater(loadConfig())
	if err != nil {
		return finish("failed", err)
	}
	u.st = st
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	next := u.bin + ".update"
	defer os.Remove(next)
	if err := u.fetch(ctx, req, next); err != nil {
		return finish("failed", err)
	}
	u.step("替换程序，重启面板")
	prev := u.bin + ".prev"
	if err := copyBinary(u.bin, prev); err != nil {
		return finish("failed", fmt.Errorf("备份当前程序失败: %w", err))
	}
	if err := os.Rename(next, u.bin); err != nil {
		return finish("failed", err)
	}
	err = u.restart()
	if err == nil {
		u.step("等待新版本启动")
		err = u.waitHealthy(updateHealthWait)
	}
	if err == nil {
		u.step("✓ 更新完成，正在运行 " + st.To)
		return finish("success", nil)
	}
	u.step("新版本没有正常启动，恢复 " + st.From)
	rerr := copyBinary(prev, next)
	if rerr == nil {
		rerr = os.Rename(next, u.bin)
	}
	if rerr == nil {
		rerr = u.restart()
	}
	if rerr == nil {
		rerr = u.waitHealthy(updateHealthWait)
	}
	if rerr != nil {
		return finish("failed", fmt.Errorf("新版本启动失败（%v），恢复旧版本也没有成功: %w。旧程序保存在 %s，请在服务器上重新运行安装命令", err, rerr, prev))
	}
	st.Log = append(st.Log, "已恢复到 "+st.From)
	return finish("rolled_back", fmt.Errorf("新版本没有正常启动，已自动恢复到 %s: %w", st.From, err))
}

func (u *updater) step(s string) {
	u.st.Step, u.st.Progress = s, -1
	u.st.Log = append(u.st.Log, s)
	u.st.save()
}

// fetch downloads the release binary to dst and verifies checksum and version.
func (u *updater) fetch(ctx context.Context, req updateRequest, dst string) error {
	name := "ollamadeck-linux-" + runtime.GOARCH
	base := updateDL() + "/" + updateRepo() + "/releases/download/" + req.Tag + "/"
	hc := updateClient(req.Proxy)
	open := func(file string) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, "GET", base+file, nil)
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(r)
		if err != nil {
			return nil, fmt.Errorf("下载 %s 失败: %w", file, err)
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, fmt.Errorf("下载 %s 失败: HTTP %d", file, resp.StatusCode)
		}
		return resp, nil
	}
	u.step("下载 " + req.Tag)
	resp, err := open("SHA256SUMS")
	if err != nil {
		return err
	}
	sums, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if err != nil {
		return err
	}
	want := ""
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			want = strings.ToLower(f[0])
		}
	}
	if len(want) != 64 {
		return errors.New("SHA256SUMS 里没有 " + name)
	}
	resp, err = open(name)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var n int64
	last := time.Now()
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			if n += int64(k); n > updateMaxBytes {
				return errors.New("安装包大小异常")
			}
			h.Write(buf[:k])
			if _, err := f.Write(buf[:k]); err != nil {
				return fmt.Errorf("写入失败（磁盘满了？）: %w", err)
			}
			if resp.ContentLength > 0 && time.Since(last) > 500*time.Millisecond {
				last = time.Now()
				u.st.Progress = float64(n) / float64(resp.ContentLength)
				u.st.save()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("下载中断: %w", rerr)
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("SHA-256 校验失败，文件可能损坏，没有更新")
	}
	os.Chmod(dst, 0o755)
	u.step("校验通过（SHA-256）")
	out, err := exec.CommandContext(ctx, dst, "version").Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != u.st.To {
		return fmt.Errorf("新程序的版本不对（得到 %q，应为 %s），没有更新", got, u.st.To)
	}
	return nil
}

// copyBinary writes a copy next to dst and renames it, so dst is always a complete file.
func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func (u *updater) restart() error {
	if u.systemd {
		exec.Command("systemctl", "reset-failed", updateService).Run()
		if out, err := exec.Command("systemctl", "restart", updateService).CombinedOutput(); err != nil {
			return fmt.Errorf("重启服务失败: %v %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	pids := u.panelPIDs()
	for _, p := range pids {
		syscall.Kill(p, syscall.SIGTERM)
	}
	for i := 0; i < 100 && len(u.panelPIDs()) > 0; i++ { // stopping Ollama and cloudflared takes a moment
		time.Sleep(300 * time.Millisecond)
	}
	for _, p := range u.panelPIDs() {
		syscall.Kill(p, syscall.SIGKILL)
		time.Sleep(300 * time.Millisecond)
	}
	os.Remove(filepath.Join(u.dataDir, "ollamadeck.pid"))
	cmd := exec.Command(updateStart)
	cmd.Dir = "/"
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s 执行失败: %w", updateStart, err)
	}
	return nil
}

// mainPID returns the panel's process, 0 if there is none right now; dead = it will not come back.
func (u *updater) mainPID() (pid int, dead bool) {
	if !u.systemd {
		if p := u.panelPIDs(); len(p) > 0 {
			return p[0], false
		}
		return 0, true
	}
	out, _ := exec.Command("systemctl", "show", updateService, "-p", "MainPID", "-p", "ActiveState", "-p", "NRestarts").Output()
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		switch k {
		case "MainPID":
			pid, _ = strconv.Atoi(v)
		case "ActiveState":
			dead = dead || v == "failed" || v == "inactive"
		case "NRestarts": // crash loop
			n, _ := strconv.Atoi(v)
			dead = dead || n >= 3
		}
	}
	return pid, dead
}

// waitHealthy: the panel answers HTTP and the same process stays up for 5 seconds.
// Any answer counts; the panel only listens after the database has been opened and migrated.
func (u *updater) waitHealthy(limit time.Duration) error {
	hc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	target := "http://" + localPanelAddr(u.panelAddr) + "/"
	deadline := time.Now().Add(limit)
	okPID, okN, deadN := 0, 0, 0
	for time.Now().Before(deadline) {
		time.Sleep(time.Second)
		pid, dead := u.mainPID()
		if dead {
			if deadN++; deadN >= 3 {
				return errors.New("面板进程启动后退出了" + u.lastLog())
			}
			continue
		}
		deadN = 0
		if pid == 0 {
			okN = 0
			continue
		}
		resp, err := hc.Get(target)
		if err != nil {
			okN = 0
			continue
		}
		resp.Body.Close()
		if pid != okPID {
			okPID, okN = pid, 0
		}
		if okN++; okN >= 5 {
			return nil
		}
	}
	return fmt.Errorf("面板在 %d 秒内没有响应%s", int(limit.Seconds()), u.lastLog())
}

func (u *updater) lastLog() string {
	var out []byte
	if u.systemd {
		out, _ = exec.Command("journalctl", "-u", updateService, "-n", "5", "--no-pager", "-o", "cat").Output()
	} else {
		out, _ = exec.Command("tail", "-n", "5", "/var/log/ollamadeck.log").Output()
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		return "。最后的日志:\n" + s
	}
	return ""
}

// ---------- panel side ----------

type UpdateSettings struct {
	AutoCheck bool `json:"auto_check"`
	Notify    bool `json:"notify"`
}

func (a *App) updateSettings() UpdateSettings {
	s := UpdateSettings{AutoCheck: true, Notify: true}
	a.getSettingJSON("update_settings", &s)
	return s
}

type ReleaseInfo struct {
	Tag       string `json:"tag"`
	Published string `json:"published_at"`
	URL       string `json:"url"`
	Notes     string `json:"notes"`
	Ready     bool   `json:"ready"` // installable files are attached (they are built after publishing)
}

type updateCheck struct {
	CheckedAt int64         `json:"checked_at"`
	Error     string        `json:"error"`
	Newer     []ReleaseInfo `json:"newer"` // newest first
}

var updateCheckMu sync.Mutex

// fetchReleases lists the releases newer than current in its channel, newest first.
func fetchReleases(ctx context.Context, hc *http.Client, current string) ([]ReleaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", updateAPI()+"/repos/"+updateRepo()+"/releases?per_page=50", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 GitHub 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return nil, errors.New("这台服务器的 IP 访问 GitHub 过于频繁，被临时限制，一小时内会恢复")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub 返回 HTTP %d", resp.StatusCode)
	}
	var rels []struct {
		Tag       string `json:"tag_name"`
		Draft     bool   `json:"draft"`
		Published string `json:"published_at"`
		Body      string `json:"body"`
		Assets    []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&rels); err != nil {
		return nil, fmt.Errorf("读取版本列表失败: %w", err)
	}
	out := []ReleaseInfo{}
	for _, r := range rels {
		if r.Draft || !isUpdate(r.Tag, current) {
			continue
		}
		have := map[string]bool{}
		for _, as := range r.Assets {
			have[as.Name] = as.State == "uploaded"
		}
		notes := []rune(r.Body)
		if len(notes) > 8000 {
			notes = append(notes[:8000], '…')
		}
		ri := ReleaseInfo{Tag: r.Tag, Published: r.Published, Notes: string(notes),
			URL:   "https://github.com/" + updateRepo() + "/releases/tag/" + r.Tag,
			Ready: have["SHA256SUMS"] && have["ollamadeck-linux-"+runtime.GOARCH]}
		// GitHub's order follows creation time, which is not always the version order
		i := 0
		for i < len(out) && isUpdate(out[i].Tag, r.Tag) {
			i++
		}
		out = append(out[:i], append([]ReleaseInfo{ri}, out[i:]...)...)
	}
	if len(out) > 10 {
		out = out[:10]
	}
	return out, nil
}

func (a *App) lastUpdateCheck() updateCheck {
	c := updateCheck{}
	a.getSettingJSON("update_check", &c)
	kept := []ReleaseInfo{} // saved by the version before an update
	for _, r := range c.Newer {
		if isUpdate(r.Tag, Version) {
			kept = append(kept, r)
		}
	}
	c.Newer = kept
	return c
}

func (a *App) checkUpdate(ctx context.Context) updateCheck {
	updateCheckMu.Lock()
	defer updateCheckMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := a.lastUpdateCheck()
	c.CheckedAt, c.Error = time.Now().Unix(), ""
	if rels, err := fetchReleases(ctx, updateClient(a.getSetting("http_proxy")), Version); err != nil {
		c.Error = err.Error() // keep what was known before
	} else {
		c.Newer = rels
	}
	a.setSettingJSON("update_check", c)
	if len(c.Newer) > 0 && c.Newer[0].Ready && a.updateSettings().Notify && a.getSetting("update_notified") != c.Newer[0].Tag {
		a.setSetting("update_notified", c.Newer[0].Tag)
		a.tgAdmins("⬆️ OllamaDeck 有新版本 " + c.Newer[0].Tag + "（当前 v" + Version + "）\n在后台「系统更新」里可以一键更新。\n" + c.Newer[0].URL)
	}
	return c
}

func (a *App) updateLoop(ctx context.Context) {
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	// this process may be the one an update has just started: report how it ended
	for i := 0; i < 60; i++ {
		if s := readUpdateStatus(); s == nil || s.State != "running" {
			break
		}
		if !sleep(5 * time.Second) {
			return
		}
	}
	a.reportUpdate()
	if !sleep(time.Minute) {
		return
	}
	for {
		if a.updateSettings().AutoCheck && time.Since(time.Unix(a.lastUpdateCheck().CheckedAt, 0)) >= updateEvery {
			if c := a.checkUpdate(ctx); c.Error != "" {
				log.Printf("update check: %s", c.Error)
			}
		}
		if !sleep(10 * time.Minute) {
			return
		}
	}
}

// reportUpdate writes the result of a finished update to the audit log and Telegram, once.
func (a *App) reportUpdate() {
	s := readUpdateStatus()
	if s == nil || s.State == "running" || time.Since(time.Unix(s.StartedAt, 0)) > 2*time.Hour {
		return
	}
	id := strconv.FormatInt(s.StartedAt, 10)
	if a.getSetting("update_reported") == id {
		return
	}
	a.setSetting("update_reported", id)
	a.audit(nil, "", "panel_update_"+s.State, s.To, map[string]any{"from": s.From, "error": s.Error})
	if !a.updateSettings().Notify {
		return
	}
	if s.State != "success" {
		a.tgAdmins("⚠️ OllamaDeck 更新到 v" + s.To + " 没有成功\n" + s.Error)
		return
	}
	msg := "✅ OllamaDeck 已更新到 v" + s.To
	// the temporary address changes with every restart; without it an admin could lose the way in
	if q := a.quick.status()["panel"]; q.Enabled {
		for i := 0; i < 12 && q.URL == ""; i++ {
			time.Sleep(5 * time.Second)
			q = a.quick.status()["panel"]
		}
		if q.URL != "" {
			msg += "\n面板新的临时地址: " + q.URL
		}
	}
	a.tgAdmins(msg)
}

func (a *App) updateInfo() map[string]any {
	c := a.lastUpdateCheck()
	running := 0
	for _, t := range a.tasks.list() {
		if t.Status == "running" {
			running++
		}
	}
	return map[string]any{
		"version": Version, "channel": channelOf(Version), "container": a.cfg.ManageOllama,
		"check": c, "settings": a.updateSettings(), "status": readUpdateStatus(),
		"running_tasks": running, "quick_panel": a.quick.status()["panel"].Enabled,
	}
}

func (a *App) hUpdateGet(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, a.updateInfo()) }

func (a *App) hUpdateCheck(w http.ResponseWriter, r *http.Request) {
	a.checkUpdate(r.Context())
	writeJSON(w, 200, a.updateInfo())
}

func (a *App) hUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var s UpdateSettings
	if err := readJSON(r, &s); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	a.setSettingJSON("update_settings", s)
	a.audit(currentUser(r), panelIP(r), "panel_update_settings", "", s)
	writeJSON(w, 200, a.updateInfo())
}

func (a *App) hUpdateApply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tag string `json:"tag"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	// only what the check found; the root helper validates version and channel again
	found := false
	for _, rel := range a.lastUpdateCheck().Newer {
		if rel.Tag == in.Tag {
			found = true
			if !rel.Ready {
				writeErr(w, 409, "这个版本的安装包还没有编译好，请几分钟后重新检查")
				return
			}
		}
	}
	if !found {
		writeErr(w, 400, "没有找到这个更新，请先检查更新")
		return
	}
	req, _ := json.Marshal(updateRequest{Tag: in.Tag, Proxy: a.getSetting("http_proxy")})
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if out, err := a.sudoHelperOutput(ctx, string(req), "update-start"); err != nil {
		msg := strings.TrimPrefix(strings.TrimSpace(out), "错误: ")
		if msg == "" {
			msg = err.Error()
		}
		writeErr(w, 500, msg)
		return
	}
	a.audit(currentUser(r), panelIP(r), "panel_update", in.Tag, map[string]string{"from": Version})
	writeJSON(w, 200, a.updateInfo())
}

func (a *App) updateRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/update", "admin", a.hUpdateGet)
	api("POST /panel/api/update/check", "admin", a.hUpdateCheck)
	api("PUT /panel/api/update", "admin", a.hUpdateSettings)
	api("POST /panel/api/update/apply", "admin", a.hUpdateApply)
}
