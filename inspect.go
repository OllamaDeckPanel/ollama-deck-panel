// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Security inspection (安全巡检): collects facts from a device as root (sysop "sec.inspect"),
// compares them with a stored baseline and turns differences and known-bad signs into findings:
// extra UID-0 accounts, new users / SSH keys / SUID files / listening ports / cron jobs / services,
// modified system binaries (dpkg --verify), /etc/ld.so.preload, changed critical files, risky sshd
// settings and SSH logins from new addresses. An optional local model writes a short analysis.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type InspectFacts struct {
	Hostname   string            `json:"hostname"`
	Kernel     string            `json:"kernel"`
	Users      []string          `json:"users"` // name:uid:shell (login-capable or uid 0)
	UID0       []string          `json:"uid0"`
	AuthKeys   []string          `json:"auth_keys"` // user:sha256(key)[:16] comment
	SUID       []string          `json:"suid"`
	Listen     []string          `json:"listen"` // proto:port process
	Cron       map[string]string `json:"cron"`   // path -> sha256
	CronBad    []string          `json:"cron_bad"`
	Units      map[string]string `json:"units"`  // unit file -> sha256
	Hashes     map[string]string `json:"hashes"` // critical file -> sha256 ("" = missing)
	Preload    string            `json:"preload"`
	DpkgBad    []string          `json:"dpkg_bad"`
	LoginIPs   []string          `json:"login_ips"`
	LoginLines []string          `json:"login_lines"`
	SSHD       map[string]string `json:"sshd"`
	Errors     []string          `json:"errors,omitempty"`
}

var inspectFiles = []string{
	"/etc/passwd", "/etc/shadow", "/etc/group", "/etc/sudoers", "/etc/ssh/sshd_config", "/etc/ld.so.preload",
	"/etc/hosts", "/etc/profile", "/etc/bash.bashrc", "/etc/rc.local", "/root/.bashrc", "/root/.profile",
	"/etc/ollamadeck/ollamadeck.env", "/usr/local/bin/ollamadeck", "/usr/local/lib/ollamadeck/ollamadeck-edge",
	"/usr/local/bin/ollama", "/usr/local/bin/cloudflared",
	"/usr/sbin/sshd", "/usr/bin/ssh", "/usr/bin/sudo", "/bin/login", "/usr/bin/login", "/bin/ps", "/usr/bin/ps",
	"/bin/ls", "/usr/bin/ls", "/usr/bin/top", "/bin/ss", "/usr/bin/ss", "/usr/bin/netstat", "/usr/bin/passwd", "/bin/su", "/usr/bin/su",
}

var reCronBad = regexp.MustCompile(`(?i)((curl|wget)[^|;]*\|\s*(ba)?sh|base64\s+-d|/dev/tcp/|\bnc\s+-e|python[0-9.]*\s+-c\s+.*socket|/tmp/\.|/dev/shm/|chattr\s+\+i|xmrig|stratum\+)`)

func fileSHA(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func runQuiet(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, name, args...).Output()
	return string(out)
}

// sysopInspect runs on the device as root.
func sysopInspect() (any, error) {
	f := InspectFacts{Cron: map[string]string{}, Units: map[string]string{}, Hashes: map[string]string{}, SSHD: map[string]string{}}
	f.Hostname, _ = os.Hostname()
	f.Kernel = strings.TrimSpace(runQuiet(5*time.Second, "uname", "-r"))
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			p := strings.Split(l, ":")
			if len(p) < 7 {
				continue
			}
			uid, _ := strconv.Atoi(p[2])
			login := !strings.HasSuffix(p[6], "nologin") && !strings.HasSuffix(p[6], "/false") && p[6] != "/bin/sync"
			if uid == 0 {
				f.UID0 = append(f.UID0, p[0])
			}
			if uid == 0 || (login && (uid >= 1000 || uid < 100)) {
				f.Users = append(f.Users, p[0]+":"+p[2]+":"+p[6])
			}
			if login {
				for _, ak := range []string{filepath.Join(p[5], ".ssh/authorized_keys"), filepath.Join(p[5], ".ssh/authorized_keys2")} {
					if kb, err := os.ReadFile(ak); err == nil {
						for _, k := range strings.Split(string(kb), "\n") {
							k = strings.TrimSpace(k)
							if k == "" || strings.HasPrefix(k, "#") {
								continue
							}
							fs := strings.Fields(k)
							body, comment := k, ""
							for i, x := range fs {
								if strings.HasPrefix(x, "ssh-") || strings.HasPrefix(x, "ecdsa-") || strings.HasPrefix(x, "sk-") {
									if i+1 < len(fs) {
										body = fs[i+1]
									}
									if i+2 < len(fs) {
										comment = strings.Join(fs[i+2:], " ")
									}
									break
								}
							}
							s := sha256.Sum256([]byte(body))
							f.AuthKeys = append(f.AuthKeys, p[0]+":"+hex.EncodeToString(s[:8])+" "+comment)
						}
					}
				}
			}
		}
	}
	// SUID files in the usual places (same filesystem only)
	out := runQuiet(60*time.Second, "find", "/usr", "/bin", "/sbin", "/opt", "/tmp", "/var/tmp", "/dev/shm", "/home", "/root", "-xdev", "-perm", "-4000", "-type", "f")
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			f.SUID = append(f.SUID, l)
		}
	}
	// listening sockets
	ss := runQuiet(10*time.Second, "ss", "-Hlntup")
	seen := map[string]bool{}
	reProc := regexp.MustCompile(`users:\(\("([^"]+)"`)
	for _, l := range strings.Split(ss, "\n") {
		fs := strings.Fields(l)
		if len(fs) < 5 {
			continue
		}
		addr := fs[4]
		port := addr[strings.LastIndex(addr, ":")+1:]
		if pn, _ := strconv.Atoi(port); pn >= 32768 && (strings.HasPrefix(addr, "127.") || strings.HasPrefix(addr, "[::1]")) {
			continue // loopback ephemeral ports (e.g. Ollama model runners) change every start
		}
		proc := ""
		if m := reProc.FindStringSubmatch(l); m != nil {
			proc = m[1]
		}
		k := fs[0] + ":" + port + " " + proc
		if !seen[k] {
			seen[k] = true
			f.Listen = append(f.Listen, k)
		}
	}
	if len(f.Listen) == 0 { // no ss (minimal containers): read the kernel tables
		for _, tf := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
			b, _ := os.ReadFile(tf)
			for _, l := range strings.Split(string(b), "\n")[1:] {
				fs := strings.Fields(l)
				if len(fs) < 4 || fs[3] != "0A" {
					continue
				}
				if i := strings.LastIndex(fs[1], ":"); i >= 0 {
					port, err := strconv.ParseUint(fs[1][i+1:], 16, 16)
					loop := strings.HasPrefix(fs[1], "0100007F") || strings.HasPrefix(fs[1], "00000000000000000000000001000000")
					if err == nil && !(loop && port >= 32768) {
						k := "tcp:" + strconv.FormatUint(port, 10) + " "
						if !seen[k] {
							seen[k] = true
							f.Listen = append(f.Listen, k)
						}
					}
				}
			}
		}
	}
	// cron
	cronFiles := []string{"/etc/crontab"}
	for _, g := range []string{"/etc/cron.d/*", "/var/spool/cron/crontabs/*", "/var/spool/cron/*", "/etc/cron.hourly/*", "/etc/cron.daily/*"} {
		m, _ := filepath.Glob(g)
		cronFiles = append(cronFiles, m...)
	}
	for _, p := range cronFiles {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			continue
		}
		f.Cron[p] = fileSHA(p)
		if b, err := os.ReadFile(p); err == nil {
			sc := bufio.NewScanner(strings.NewReader(string(b)))
			for sc.Scan() {
				l := strings.TrimSpace(sc.Text())
				if l != "" && !strings.HasPrefix(l, "#") && reCronBad.MatchString(l) {
					if len(l) > 200 {
						l = l[:200]
					}
					f.CronBad = append(f.CronBad, p+": "+l)
				}
			}
		}
	}
	// systemd units added by hand / by installers
	for _, g := range []string{"/etc/systemd/system/*.service", "/etc/systemd/system/*.timer", "/lib/systemd/system/*.service"} {
		m, _ := filepath.Glob(g)
		for _, p := range m {
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
				if strings.HasPrefix(p, "/lib/") {
					f.Units[p] = "present" // too many to hash; track additions only
				} else {
					f.Units[p] = fileSHA(p)
				}
			}
		}
	}
	for _, p := range inspectFiles {
		f.Hashes[p] = fileSHA(p)
	}
	if b, err := os.ReadFile("/etc/ld.so.preload"); err == nil {
		f.Preload = strings.TrimSpace(string(b))
	}
	// package integrity for the binaries attackers like to replace
	if _, err := exec.LookPath("dpkg"); err == nil {
		v := runQuiet(90*time.Second, "dpkg", "--verify", "openssh-server", "openssh-client", "coreutils", "procps", "sudo", "login", "passwd", "util-linux", "iproute2", "net-tools", "bash", "libc-bin", "cron")
		for _, l := range strings.Split(v, "\n") {
			fs := strings.Fields(l)
			if len(fs) >= 2 && len(fs[0]) >= 3 && fs[0][2] == '5' && !(len(fs) >= 3 && fs[1] == "c") {
				f.DpkgBad = append(f.DpkgBad, fs[len(fs)-1])
			}
		}
	} else if _, err := exec.LookPath("rpm"); err == nil {
		v := runQuiet(90*time.Second, "rpm", "-V", "openssh-server", "coreutils", "procps-ng", "sudo", "util-linux", "iproute", "bash", "shadow-utils")
		for _, l := range strings.Split(v, "\n") {
			fs := strings.Fields(l)
			if len(fs) >= 2 && len(fs[0]) >= 3 && fs[0][2] == '5' && fs[1] != "c" {
				f.DpkgBad = append(f.DpkgBad, fs[len(fs)-1])
			}
		}
	}
	// successful logins
	ips := map[string]bool{}
	for _, file := range []string{"/var/log/auth.log", "/var/log/secure"} {
		if b, err := tailFile(file, 4<<20); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if m := reSSHOK.FindStringSubmatch(l); m != nil {
					f.LoginLines = append(f.LoginLines, strings.TrimSpace(l))
					if ip := reIPAny.FindString(l); ip != "" {
						ips[ip] = true
					}
				}
			}
		}
	}
	if len(f.LoginLines) == 0 {
		for _, l := range strings.Split(runQuiet(10*time.Second, "last", "-i", "-n", "50"), "\n") {
			fs := strings.Fields(l)
			if len(fs) >= 3 && fs[0] != "reboot" && fs[0] != "wtmp" && reIPAny.MatchString(fs[2]) && fs[2] != "0.0.0.0" {
				f.LoginLines = append(f.LoginLines, l)
				ips[fs[2]] = true
			}
		}
	}
	if len(f.LoginLines) > 30 {
		f.LoginLines = f.LoginLines[len(f.LoginLines)-30:]
	}
	for ip := range ips {
		f.LoginIPs = append(f.LoginIPs, ip)
	}
	sort.Strings(f.LoginIPs)
	// effective sshd settings
	for _, l := range strings.Split(runQuiet(10*time.Second, "sshd", "-T"), "\n") {
		fs := strings.Fields(l)
		if len(fs) >= 2 {
			switch fs[0] {
			case "port", "passwordauthentication", "permitrootlogin", "pubkeyauthentication", "kbdinteractiveauthentication", "maxauthtries":
				if _, ok := f.SSHD[fs[0]]; !ok || fs[0] != "port" {
					f.SSHD[fs[0]] = fs[1]
				}
			}
		}
	}
	return f, nil
}

var reIPAny = regexp.MustCompile(`\b(\d{1,3}\.){3}\d{1,3}\b|\b[0-9a-f]{1,4}(:[0-9a-f]{0,4}){2,7}\b`)

// ---------- manager side ----------

type InspectReport struct {
	ID        int64         `json:"id"`
	DeviceID  int64         `json:"device_id"`
	CreatedAt int64         `json:"created_at"`
	Level     string        `json:"level"` // ok | info | medium | high
	Summary   string        `json:"summary"`
	Findings  []Finding     `json:"findings"`
	Facts     *InspectFacts `json:"facts,omitempty"`
	AI        string        `json:"ai,omitempty"`
}

func diffSet(old, cur []string) (added []string) {
	o := map[string]bool{}
	for _, x := range old {
		o[x] = true
	}
	for _, x := range cur {
		if !o[x] {
			added = append(added, x)
		}
	}
	return
}

func shortList(xs []string, n int) string {
	if len(xs) > n {
		return strings.Join(xs[:n], "；") + fmt.Sprintf(" 等 %d 项", len(xs))
	}
	return strings.Join(xs, "；")
}

var binPaths = map[string]bool{}

func init() {
	for _, p := range inspectFiles {
		if strings.Contains(p, "/bin/") || strings.Contains(p, "/sbin/") || strings.Contains(p, "/lib/") {
			binPaths[p] = true
		}
	}
}

// analyze compares facts with the baseline (nil = first run).
func analyze(f *InspectFacts, base *InspectFacts) []Finding {
	var out []Finding
	add := func(level, kind, title, detail string) {
		out = append(out, Finding{Level: level, Kind: kind, Title: title, Detail: detail, Key: "insp:" + kind + ":" + detail})
	}
	for _, u := range f.UID0 {
		if u != "root" {
			add("high", "uid0", "存在额外的 root 权限账号", u+"（UID 为 0，常见于入侵后留的后门账号）")
		}
	}
	if f.Preload != "" {
		add("high", "preload", "/etc/ld.so.preload 不为空", f.Preload+"（常被 rootkit 用来隐藏进程和文件）")
	}
	if len(f.DpkgBad) > 0 {
		add("high", "pkg_modified", "系统程序被改动", shortList(f.DpkgBad, 8)+"（和软件包记录的校验值不同，可能被替换成木马）")
	}
	for _, c := range f.CronBad {
		add("high", "cron_bad", "可疑的定时任务", c)
	}
	for _, s := range f.SUID {
		if strings.HasPrefix(s, "/tmp/") || strings.HasPrefix(s, "/var/tmp/") || strings.HasPrefix(s, "/dev/shm/") || strings.HasPrefix(s, "/home/") {
			add("high", "suid_tmp", "临时目录 / 用户目录里有 SUID 程序", s)
		}
	}
	if v := f.SSHD["passwordauthentication"]; v == "yes" {
		add("medium", "ssh_password", "SSH 允许密码登录", "建议在「设备」里用“SSH 加固”改成密钥登录并关闭密码")
	}
	if v := f.SSHD["permitrootlogin"]; v == "yes" {
		add("medium", "ssh_root_password", "SSH 允许 root 用密码登录", "建议设为 prohibit-password（只允许 root 用密钥登录）")
	}
	if base == nil {
		return out
	}
	if a := diffSet(base.Users, f.Users); len(a) > 0 {
		add("high", "new_user", "新增了可登录账号", shortList(a, 8))
	}
	if a := diffSet(base.AuthKeys, f.AuthKeys); len(a) > 0 {
		add("high", "new_ssh_key", "新增了 SSH 登录公钥", shortList(a, 8)+"（如果不是你自己加的，说明有人留了后门）")
	}
	if a := diffSet(base.SUID, f.SUID); len(a) > 0 {
		add("high", "new_suid", "新增了 SUID 程序", shortList(a, 8))
	}
	if a := diffSet(base.Listen, f.Listen); len(a) > 0 {
		add("medium", "new_listen", "新增了监听端口", shortList(a, 10))
	}
	var cronNew, cronChanged []string
	for p, h := range f.Cron {
		if old, ok := base.Cron[p]; !ok {
			cronNew = append(cronNew, p)
		} else if old != h {
			cronChanged = append(cronChanged, p)
		}
	}
	if len(cronNew)+len(cronChanged) > 0 {
		add("medium", "cron_changed", "定时任务有变化", shortList(append(cronNew, cronChanged...), 8))
	}
	var unitNew []string
	for p, h := range f.Units {
		if old, ok := base.Units[p]; !ok || (old != h && h != "present") {
			unitNew = append(unitNew, p)
		}
	}
	sort.Strings(unitNew)
	if len(unitNew) > 0 {
		add("medium", "unit_changed", "新增或修改了系统服务", shortList(unitNew, 8))
	}
	pkgChanged := map[string]bool{}
	for _, p := range f.DpkgBad {
		pkgChanged[p] = true
	}
	var binChanged, cfgChanged []string
	for p, h := range f.Hashes {
		old, ok := base.Hashes[p]
		if !ok || old == h {
			continue
		}
		switch {
		case h == "" && old != "":
			cfgChanged = append(cfgChanged, p+" 被删除")
		case binPaths[p] && strings.Contains(p, "ollamadeck"):
			binChanged = append(binChanged, p+"（升级 OllamaDeck 后属于正常）")
		case binPaths[p]:
			if pkgChanged[p] {
				binChanged = append(binChanged, p)
			} else {
				cfgChanged = append(cfgChanged, p+"（软件包校验正常，可能是系统更新）")
			}
		default:
			cfgChanged = append(cfgChanged, p)
		}
	}
	sort.Strings(binChanged)
	sort.Strings(cfgChanged)
	if len(binChanged) > 0 {
		add("high", "bin_changed", "关键程序文件被修改", shortList(binChanged, 8))
	}
	if len(cfgChanged) > 0 {
		add("medium", "file_changed", "关键配置文件有变化", shortList(cfgChanged, 10)+"（改过密码、加过用户或升级系统时属于正常，确认后点“接受为新基线”）")
	}
	if a := diffSet(base.LoginIPs, f.LoginIPs); len(a) > 0 {
		add("medium", "new_login_ip", "有新的 IP 成功登录过 SSH", shortList(a, 10))
	}
	return out
}

func levelOf(fs []Finding) string {
	lv := "ok"
	for _, f := range fs {
		switch {
		case f.Level == "high":
			return "high"
		case f.Level == "medium":
			lv = "medium"
		case f.Level == "info" && lv == "ok":
			lv = "info"
		}
	}
	return lv
}

func (a *App) loadBaseline(dev int64) *InspectFacts {
	var s string
	if a.db.QueryRow(`SELECT data FROM sec_baselines WHERE device_id=? AND kind='inspect'`, dev).Scan(&s) != nil {
		return nil
	}
	var f InspectFacts
	if json.Unmarshal([]byte(s), &f) != nil {
		return nil
	}
	return &f
}

func (a *App) saveBaseline(dev int64, f *InspectFacts) {
	b, _ := json.Marshal(f)
	now := time.Now().Unix()
	if res, err := a.db.Exec(`UPDATE sec_baselines SET data=?, updated_at=? WHERE device_id=? AND kind='inspect'`, string(b), now, dev); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			return
		}
	}
	a.db.Exec(`INSERT INTO sec_baselines(device_id,kind,data,updated_at) VALUES(?,?,?,?)`, dev, "inspect", string(b), now)
}

func (a *App) inspectFacts(ctx context.Context, dev int64) (*InspectFacts, error) {
	var f InspectFacts
	if err := a.sysopJSON(ctx, dev, "sec.inspect", fsArgs{}, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// runInspect collects, compares, stores a report and alerts on new high/medium findings.
func (a *App) runInspect(ctx context.Context, dev int64, withAI bool) (*InspectReport, error) {
	f, err := a.inspectFacts(ctx, dev)
	if err != nil {
		return nil, err
	}
	base := a.loadBaseline(dev)
	fs := analyze(f, base)
	if base == nil {
		a.saveBaseline(dev, f)
		fs = append(fs, Finding{Level: "info", Kind: "baseline", Title: "已建立基线", Detail: "第一次巡检：记录了当前的账号、公钥、端口、定时任务、服务和关键文件指纹，以后的巡检会和它对比"})
	}
	rep := &InspectReport{DeviceID: dev, CreatedAt: time.Now().Unix(), Level: levelOf(fs), Findings: fs, Facts: f}
	counts := map[string]int{}
	for _, x := range fs {
		counts[x.Level]++
	}
	switch rep.Level {
	case "high":
		rep.Summary = fmt.Sprintf("发现 %d 个高危、%d 个需关注的问题", counts["high"], counts["medium"])
	case "medium":
		rep.Summary = fmt.Sprintf("没有高危问题，%d 个需关注", counts["medium"])
	default:
		rep.Summary = "没有发现异常"
	}
	if withAI {
		rep.AI = a.inspectAI(ctx, rep)
	}
	fb, _ := json.Marshal(fs)
	if res, err := a.db.Exec(`INSERT INTO inspections(device_id,created_at,level,summary,findings) VALUES(?,?,?,?,?)`, dev, rep.CreatedAt, rep.Level, rep.Summary+map[bool]string{true: aiSep + rep.AI}[rep.AI != ""], string(fb)); err == nil {
		rep.ID, _ = res.LastInsertId()
	}
	a.db.Exec(`DELETE FROM inspections WHERE created_at<?`, time.Now().AddDate(0, 0, -180).Unix())
	for _, x := range fs {
		if x.Level == "high" || x.Level == "medium" { // listed in 安全中心 → 事件
			x.Title = "巡检：" + x.Title
			a.secEventPush(dev, x, false) // the report itself is pushed as one message
		}
	}
	return rep, nil
}

var inspectRunning atomic.Bool

const aiSep = "\n\n--AI--\n"

// inspectAI asks a local model for a short Chinese analysis of the findings.
func (a *App) inspectAI(ctx context.Context, rep *InspectReport) string {
	model := a.getSetting("inspect_ai_model")
	if model == "" || len(rep.Findings) == 0 {
		return ""
	}
	var b strings.Builder
	for _, f := range rep.Findings {
		fmt.Fprintf(&b, "- [%s] %s：%s\n", f.Level, f.Title, f.Detail)
	}
	if rep.Facts != nil && len(rep.Facts.LoginLines) > 0 {
		b.WriteString("\n最近的 SSH 登录：\n" + strings.Join(rep.Facts.LoginLines[max(0, len(rep.Facts.LoginLines)-10):], "\n"))
	}
	prompt := "你是 Linux 服务器安全工程师。下面是一台服务器的自动巡检结果。请用简体中文给出：1) 是否有被入侵的迹象及可信度；2) 最需要优先处理的 3 件事，每件给出具体命令。简洁，不超过 300 字。\n\n" + b.String()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var out struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := a.ollama.doLong(cctx, "POST", "/api/chat", map[string]any{
		"model": model, "stream": false, "messages": []map[string]string{{"role": "user", "content": prompt}},
		"options": map[string]any{"temperature": 0.2, "num_ctx": 8192},
	}, &out); err != nil {
		return "（AI 分析失败：" + err.Error() + "）"
	}
	s := strings.TrimSpace(out.Message.Content)
	if i := strings.Index(s, "</think>"); i >= 0 {
		s = strings.TrimSpace(s[i+8:])
	}
	return s
}

// ---------- HTTP ----------

func (a *App) hInspectRun(w http.ResponseWriter, r *http.Request) {
	dev := qDevice(r)
	if dev == 0 {
		dev = a.devices.localID()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	rep, err := a.runInspect(ctx, dev, r.URL.Query().Get("ai") != "0")
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "inspect", strconv.FormatInt(dev, 10), map[string]string{"level": rep.Level})
	writeJSON(w, 200, rep)
}

func (a *App) hInspectList(w http.ResponseWriter, r *http.Request) {
	dev := qDevice(r)
	if dev == 0 {
		dev = a.devices.localID()
	}
	rows, err := a.db.Query(`SELECT id,device_id,created_at,level,summary,findings FROM inspections WHERE device_id=? ORDER BY id DESC LIMIT 30`, dev)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []InspectReport{}
	for rows.Next() {
		var rep InspectReport
		var fs string
		rows.Scan(&rep.ID, &rep.DeviceID, &rep.CreatedAt, &rep.Level, &rep.Summary, &fs)
		json.Unmarshal([]byte(fs), &rep.Findings)
		if i := strings.Index(rep.Summary, aiSep); i >= 0 {
			rep.AI = rep.Summary[i+len(aiSep):]
			rep.Summary = rep.Summary[:i]
		}
		out = append(out, rep)
	}
	var baseAt int64
	a.db.QueryRow(`SELECT updated_at FROM sec_baselines WHERE device_id=? AND kind='inspect'`, dev).Scan(&baseAt)
	writeJSON(w, 200, map[string]any{"reports": out, "baseline_at": baseAt, "ai_model": a.getSetting("inspect_ai_model"),
		"interval_h": a.inspectInterval(), "chain": a.verifyAuditChain()})
}

// hInspectAccept stores the device's current state as the new baseline.
func (a *App) hInspectAccept(w http.ResponseWriter, r *http.Request) {
	dev := qDevice(r)
	if dev == 0 {
		dev = a.devices.localID()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	f, err := a.inspectFacts(ctx, dev)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	a.saveBaseline(dev, f)
	a.audit(currentUser(r), panelIP(r), "inspect_baseline", strconv.FormatInt(dev, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hInspectSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model     string `json:"ai_model"`
		IntervalH int    `json:"interval_h"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.setSetting("inspect_ai_model", strings.TrimSpace(in.Model))
	if in.IntervalH < 0 {
		in.IntervalH = 0
	}
	a.setSetting("inspect_interval_h", strconv.Itoa(in.IntervalH))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) inspectInterval() int {
	s := a.getSetting("inspect_interval_h")
	if s == "" {
		return 24
	}
	n, _ := strconv.Atoi(s)
	return n
}

// inspectDue runs scheduled inspections from guardLoop.
func (a *App) inspectDue(ctx context.Context, devs []*Device) {
	h := a.inspectInterval()
	if h <= 0 {
		return
	}
	for _, d := range devs {
		if !d.Enabled {
			continue
		}
		if st := a.devices.getStatus(d.ID); d.Kind == "ssh" && (st == nil || !st.Online) {
			continue
		}
		var last int64
		a.db.QueryRow(`SELECT COALESCE(MAX(created_at),0) FROM inspections WHERE device_id=?`, d.ID).Scan(&last)
		if time.Since(time.Unix(last, 0)) < time.Duration(h)*time.Hour {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 6*time.Minute)
		rep, err := a.runInspect(c, d.ID, true)
		cancel()
		if err != nil {
			a.secEvent(d.ID, Finding{Level: "medium", Kind: "inspect_fail", Title: "自动巡检失败", Detail: err.Error(), Key: "inspfail:" + time.Now().Format("2006-01-02")})
			continue
		}
		if rep.Level == "high" || rep.Level == "medium" {
			msg := fmt.Sprintf("🛡 [%s] 每日巡检：%s", d.Name, rep.Summary)
			if rep.AI != "" {
				msg += "\n\n" + rep.AI
			}
			a.auditMu.Lock()
			if a.auditLast != "" {
				msg += "\n\n审计链指纹 " + a.auditLast[:16]
			}
			a.auditMu.Unlock()
			a.alert(msg)
		}
	}
}

// ---------- tamper-evident audit log ----------

// auditHash chains each audit row to the previous one (SHA-256), so editing or deleting a row in
// the middle breaks the chain. Someone with database access could rebuild the whole chain, so the
// latest hash is also copied into each backup and Telegram report as an outside anchor.
func auditHash(prev string, ts, uid int64, user, ip, action, target, detail string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s", prev, ts, uid, user, ip, action, target, detail)
	return hex.EncodeToString(h.Sum(nil))
}

type ChainCheck struct {
	OK       bool   `json:"ok"`
	Checked  int    `json:"checked"`
	BrokenID int64  `json:"broken_id,omitempty"`
	Message  string `json:"message"`
}

func (a *App) verifyAuditChain() ChainCheck {
	rows, err := a.db.Query(`SELECT id,ts,COALESCE(user_id,0),COALESCE(username,''),COALESCE(ip,''),action,COALESCE(target,''),COALESCE(detail,''),prev_hash,hash FROM audit_logs WHERE hash<>'' ORDER BY id`)
	if err != nil {
		return ChainCheck{Message: err.Error()}
	}
	defer rows.Close()
	c := ChainCheck{OK: true}
	prev := ""
	first := true
	for rows.Next() {
		var id, ts, uid int64
		var user, ip, action, target, detail, ph, h string
		rows.Scan(&id, &ts, &uid, &user, &ip, &action, &target, &detail, &ph, &h)
		c.Checked++
		if !first && ph != prev { // the oldest rows are pruned after 180 days, so the first prev_hash is not checked
			c.OK, c.BrokenID = false, id
			c.Message = fmt.Sprintf("第 %d 条之前的审计记录被删除或改动过", id)
			return c
		}
		if auditHash(ph, ts, uid, user, ip, action, target, detail) != h {
			c.OK, c.BrokenID = false, id
			c.Message = fmt.Sprintf("第 %d 条审计记录内容被改动过", id)
			return c
		}
		prev, first = h, false
	}
	c.Message = fmt.Sprintf("审计日志完整（校验了 %d 条）", c.Checked)
	return c
}
