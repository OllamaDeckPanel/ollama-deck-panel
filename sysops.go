// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// System operations for the file manager, process monitor and security pages.
// They run as root through `ollamadeck helper sysop <op> <json>`: locally via sudo, on
// remote devices over SSH using the same binary (uploaded on demand, see remoteBin).
// Every op prints one JSON value on stdout (fs.read streams the raw file instead).

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type FileEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // dir | file | link | other
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	Owner   string `json:"owner"`
	ModTime int64  `json:"mtime"`
	Target  string `json:"target,omitempty"`
}

var reDigest = regexp.MustCompile(`^sha256[:-][0-9a-f]{64}$`)

// paths that must never be deleted / renamed themselves
var protectedPaths = map[string]bool{"/": true, "/bin": true, "/boot": true, "/dev": true, "/etc": true, "/home": true, "/lib": true, "/lib64": true,
	"/proc": true, "/root": true, "/run": true, "/sbin": true, "/sys": true, "/usr": true, "/var": true, "/var/lib": true, "/var/log": true, "/opt": true, "/srv": true, "/tmp": true, "/mnt": true, "/media": true}

func checkWritable(p string) error {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return errors.New("必须是绝对路径")
	}
	if protectedPaths[p] {
		return errors.New("系统目录不允许直接删除或改名: " + p)
	}
	for _, pre := range []string{"/proc/", "/sys/", "/dev/"} {
		if strings.HasPrefix(p+"/", pre) {
			return errors.New("不允许修改 " + pre)
		}
	}
	return nil
}

func ownerName(fi fs.FileInfo) string {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if u, err := user.LookupId(strconv.Itoa(int(st.Uid))); err == nil {
			return u.Username
		}
		return strconv.Itoa(int(st.Uid))
	}
	return ""
}

func sysopFsList(p string) (any, error) {
	p = filepath.Clean(p)
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := []FileEntry{}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		fe := FileEntry{Name: e.Name(), Size: fi.Size(), Mode: fi.Mode().String(), Owner: ownerName(fi), ModTime: fi.ModTime().Unix()}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			fe.Type = "link"
			fe.Target, _ = os.Readlink(filepath.Join(p, e.Name()))
			if st, err := os.Stat(filepath.Join(p, e.Name())); err == nil && st.IsDir() {
				fe.Type = "dirlink"
			}
		case fi.IsDir():
			fe.Type = "dir"
		case fi.Mode().IsRegular():
			fe.Type = "file"
		default:
			fe.Type = "other"
		}
		out = append(out, fe)
	}
	var st syscall.Statfs_t
	disk := map[string]any{}
	if syscall.Statfs(p, &st) == nil {
		disk["total"] = float64(st.Blocks) * float64(st.Bsize)
		disk["free"] = float64(st.Bavail) * float64(st.Bsize)
	}
	return map[string]any{"path": p, "entries": out, "disk": disk}, nil
}

// sysopFsDu sums the size of each child of p (stays on one filesystem, gives up after 20 s).
func sysopFsDu(p string) (any, error) {
	p = filepath.Clean(p)
	var root syscall.Stat_t
	if err := syscall.Stat(p, &root); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	sizes := map[string]int64{}
	partial := false
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		child := filepath.Join(p, e.Name())
		var total int64
		filepath.WalkDir(child, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if time.Now().After(deadline) {
				partial = true
				return filepath.SkipAll
			}
			if d.IsDir() && path != child {
				var st syscall.Stat_t
				if syscall.Lstat(path, &st) == nil && st.Dev != root.Dev {
					return filepath.SkipDir // other mount (proc, docker overlays…)
				}
			}
			if d.Type().IsRegular() {
				if fi, err := d.Info(); err == nil {
					if st, ok := fi.Sys().(*syscall.Stat_t); ok {
						total += st.Blocks * 512
					} else {
						total += fi.Size()
					}
				}
			}
			return nil
		})
		sizes[e.Name()] = total
	}
	return map[string]any{"path": p, "sizes": sizes, "partial": partial}, nil
}

type fsArgs struct {
	Path   string          `json:"path"`
	Paths  []string        `json:"paths"`
	To     string          `json:"to"`
	Offset int64           `json:"offset"`
	Limit  int64           `json:"limit"`
	PID    int             `json:"pid"`
	Signal string          `json:"signal"`
	Dir    string          `json:"dir"`
	Data   json.RawMessage `json:"data,omitempty"`
}

func sysopFsDelete(paths []string) (any, error) {
	deleted := 0
	for _, p := range paths {
		p, err := writablePath(p)
		if err != nil {
			return nil, err
		}
		if err := os.RemoveAll(p); err != nil {
			return nil, err
		}
		deleted++
	}
	return map[string]any{"deleted": deleted}, nil
}

func sysopFsWrite(a fsArgs, r io.Reader) (any, error) {
	path, err := writableTarget(a.Path)
	if err != nil {
		return nil, err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if a.Offset == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if a.Offset > 0 {
		st, _ := f.Stat()
		if st.Size() != a.Offset {
			return nil, fmt.Errorf("分片顺序不对（文件现有 %d 字节）", st.Size())
		}
		f.Seek(a.Offset, 0)
	}
	n, err := io.Copy(f, r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"size": a.Offset + n}, nil
}

// ---------- processes ----------

type ProcInfo struct {
	PID     int     `json:"pid"`
	PPID    int     `json:"ppid"`
	User    string  `json:"user"`
	Name    string  `json:"name"`
	Cmd     string  `json:"cmd"`
	Exe     string  `json:"exe"`
	CPU     float64 `json:"cpu"` // % of one core
	RSS     int64   `json:"rss"`
	MemPct  float64 `json:"mem"`
	Start   int64   `json:"start"`
	Deleted bool    `json:"deleted_exe,omitempty"`
	Threads int     `json:"threads"`
}

func clkTck() float64 { return 100 }

func readProcStat(pid int) (utime, stime uint64, ppid int, start uint64, threads int, name string, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return
	}
	s := string(b)
	i, j := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if i < 0 || j < i {
		return
	}
	name = s[i+1 : j]
	f := strings.Fields(s[j+2:])
	if len(f) < 20 {
		return
	}
	ppid, _ = strconv.Atoi(f[1])
	utime, _ = strconv.ParseUint(f[11], 10, 64)
	stime, _ = strconv.ParseUint(f[12], 10, 64)
	threads, _ = strconv.Atoi(f[17])
	start, _ = strconv.ParseUint(f[19], 10, 64)
	ok = true
	return
}

func listPIDs() []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func bootTime() int64 {
	b, _ := os.ReadFile("/proc/stat")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "btime ") {
			n, _ := strconv.ParseInt(strings.TrimSpace(l[6:]), 10, 64)
			return n
		}
	}
	return 0
}

func memTotalBytes() float64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "MemTotal:") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				n, _ := strconv.ParseFloat(f[1], 64)
				return n * 1024
			}
		}
	}
	return 0
}

func uidName(uid string, cache map[string]string) string {
	if n, ok := cache[uid]; ok {
		return n
	}
	n := uid
	if u, err := user.LookupId(uid); err == nil {
		n = u.Username
	}
	cache[uid] = n
	return n
}

func sysopPs() (any, error) {
	first := map[int]uint64{}
	for _, pid := range listPIDs() {
		if u, s, _, _, _, _, ok := readProcStat(pid); ok {
			first[pid] = u + s
		}
	}
	t0 := time.Now()
	time.Sleep(700 * time.Millisecond)
	el := time.Since(t0).Seconds()
	bt := bootTime()
	memTot := memTotalBytes()
	page := int64(os.Getpagesize())
	users := map[string]string{}
	out := []ProcInfo{}
	for _, pid := range listPIDs() {
		if pid == os.Getpid() {
			continue // this helper itself
		}
		u, s, ppid, start, threads, name, ok := readProcStat(pid)
		if !ok {
			continue
		}
		p := ProcInfo{PID: pid, PPID: ppid, Name: name, Threads: threads}
		if prev, ok := first[pid]; ok && u+s >= prev {
			p.CPU = float64(u+s-prev) / clkTck() / el * 100
		}
		p.Start = bt + int64(float64(start)/clkTck())
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm"); err == nil {
			f := strings.Fields(string(b))
			if len(f) > 1 {
				n, _ := strconv.ParseInt(f[1], 10, 64)
				p.RSS = n * page
			}
		}
		if memTot > 0 {
			p.MemPct = float64(p.RSS) / memTot * 100
		}
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
			p.Cmd = strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
			if len(p.Cmd) > 400 {
				p.Cmd = p.Cmd[:400] + "…"
			}
		}
		if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
			p.Exe = exe
			p.Deleted = strings.HasSuffix(exe, " (deleted)")
		}
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(l, "Uid:") {
					f := strings.Fields(l)
					if len(f) > 1 {
						p.User = uidName(f[1], users)
					}
				}
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CPU != out[j].CPU {
			return out[i].CPU > out[j].CPU
		}
		return out[i].RSS > out[j].RSS
	})
	ncpu := 0
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		ncpu = strings.Count(string(b), "processor\t:")
	}
	return map[string]any{"procs": out, "cpus": ncpu, "mem_total": memTot, "self": os.Getppid()}, nil
}

func sysopKill(pid int, sig string) (any, error) {
	if pid <= 1 {
		return nil, errors.New("不能结束 PID 1（系统初始化进程）")
	}
	if pid == os.Getpid() || pid == os.Getppid() {
		return nil, errors.New("不能结束自己")
	}
	s := syscall.SIGTERM
	if sig == "KILL" {
		s = syscall.SIGKILL
	}
	if err := syscall.Kill(pid, s); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// ---------- network connections ----------

type Conn struct {
	Proto  string `json:"proto"`
	Local  string `json:"local"`
	Remote string `json:"remote"`
	State  string `json:"state"`
	PID    int    `json:"pid"`
	Proc   string `json:"proc"`
}

var tcpStates = map[string]string{"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1", "05": "FIN_WAIT2", "06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT", "09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING"}

func parseHexAddr(s string) string {
	h, p, ok := strings.Cut(s, ":")
	if !ok {
		return s
	}
	b, _ := hex.DecodeString(h)
	port, _ := strconv.ParseUint(p, 16, 16)
	var ip net.IP
	if len(b) == 4 {
		ip = net.IPv4(b[3], b[2], b[1], b[0])
	} else if len(b) == 16 {
		ip = make(net.IP, 16)
		for i := 0; i < 4; i++ {
			for j := 0; j < 4; j++ {
				ip[i*4+j] = b[i*4+3-j]
			}
		}
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
}

func socketOwners() map[string]int {
	m := map[string]int{}
	for _, pid := range listPIDs() {
		dir := "/proc/" + strconv.Itoa(pid) + "/fd"
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			l, err := os.Readlink(dir + "/" + e.Name())
			if err == nil && strings.HasPrefix(l, "socket:[") {
				m[l[8:len(l)-1]] = pid
			}
		}
	}
	return m
}

func connections() []Conn {
	owners := socketOwners()
	names := map[int]string{}
	var out []Conn
	for _, f := range []struct{ file, proto string }{{"/proc/net/tcp", "tcp"}, {"/proc/net/tcp6", "tcp6"}} {
		b, err := os.ReadFile(f.file)
		if err != nil {
			continue
		}
		for i, l := range strings.Split(string(b), "\n") {
			x := strings.Fields(l)
			if i == 0 || len(x) < 10 {
				continue
			}
			c := Conn{Proto: f.proto, Local: parseHexAddr(x[1]), Remote: parseHexAddr(x[2]), State: tcpStates[x[3]]}
			if pid, ok := owners[x[9]]; ok {
				c.PID = pid
				if _, ok := names[pid]; !ok {
					_, _, _, _, _, n, _ := readProcStat(pid)
					names[pid] = n
				}
				c.Proc = names[pid]
			}
			out = append(out, c)
		}
	}
	return out
}

func sysopNet() (any, error) { return map[string]any{"conns": connections()}, nil }

// ---------- security scan (heuristics) ----------

type Finding struct {
	Level  string `json:"level"` // high | medium | info
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Key    string `json:"key"` // stable id used to avoid repeating alerts
}

var (
	reMinerName = regexp.MustCompile(`(?i)(xmrig|xmr-stak|minerd|cpuminer|kdevtmpfsi|kinsing|t-rex|nbminer|lolminer|phoenixminer|ethminer|nanominer|srbminer|teamredminer|gminer|bminer|ccminer|cgminer|bfgminer|xmrstak|sysrv|watchbog|pnscan|masscan|zgrab)`)
	reMinerArgs = regexp.MustCompile(`(?i)(stratum\+tcp|stratum\+ssl|stratum2\+|--donate-level|-o\s+\S+:\d{4,5}\s+-u\s|cryptonight|randomx|nicehash|moneroocean|supportxmr|nanopool|2miners|f2pool|ethermine|minexmr|hashvault|herominers|unmineable)`)
	rePoolPort  = map[string]bool{"3333": true, "4444": true, "5555": true, "7777": true, "8888": false, "9999": true, "14433": true, "14444": true, "45560": true, "45700": true, "20535": true, "10128": true}
	reCronEvil  = regexp.MustCompile(`(?i)(curl|wget)[^|;]*\|\s*(ba)?sh|base64\s+-d|/dev/tcp/|\.onion|pastebin\.com|raw\.githubusercontent\.com/[^ ]*\.sh|xmrig|python[23]?\s+-c\s+['"]import\s+socket`)
	reRevShell  = regexp.MustCompile(`(?i)(bash|sh)\s+-i\s+>&?\s*/dev/tcp/|nc(at)?\s+(-e|-c)\s|socat\s+.*exec:|python[23]?\s+-c\s+.*socket.*connect|perl\s+-e\s+.*socket`)
)

func sysopSecScan() (any, error) {
	selfExe, _ := os.Executable()
	var out []Finding
	add := func(level, kind, title, detail, key string) {
		out = append(out, Finding{level, kind, title, detail, key})
	}
	// 1. processes
	psAny, _ := sysopPs()
	procs := psAny.(map[string]any)["procs"].([]ProcInfo)
	for _, p := range procs {
		id := fmt.Sprintf("pid %d (%s, 用户 %s, CPU %.0f%%)：%s", p.PID, p.Name, p.User, p.CPU, p.Cmd)
		if reMinerName.MatchString(p.Name) || reMinerName.MatchString(p.Exe) || reMinerArgs.MatchString(p.Cmd) {
			add("high", "miner", "疑似挖矿/扫描程序", id, "miner:"+p.Exe+":"+p.Name)
			continue
		}
		if reRevShell.MatchString(p.Cmd) {
			add("high", "revshell", "疑似反弹 Shell", id, "revshell:"+p.Cmd)
			continue
		}
		if p.Deleted && p.Name != "ollama" && p.Name != "ollamadeck" && p.Name != "ollamadeck-edge" {
			add("medium", "deleted_exe", "进程的程序文件已被删除（常见于木马隐藏，也可能只是升级后未重启）", id, "deleted:"+p.Exe)
		}
		for _, pre := range []string{"/tmp/", "/dev/shm/", "/var/tmp/", "/run/user/"} {
			if strings.HasPrefix(p.Exe, pre) && p.Exe != selfExe {
				add("high", "tmp_exe", "从临时目录运行的程序", id, "tmpexe:"+p.Exe)
			}
		}
		if p.CPU > 300 && p.Name != "ollama" && !strings.Contains(p.Cmd, "ollama") && !strings.HasPrefix(p.Name, "llama") {
			add("info", "high_cpu", "非 Ollama 进程长时间占用大量 CPU", id, "")
		}
	}
	// 2. connections to typical mining pool ports
	for _, c := range connections() {
		if c.State != "ESTABLISHED" {
			continue
		}
		_, port, _ := net.SplitHostPort(c.Remote)
		if rePoolPort[port] {
			add("medium", "pool_port", "连接到常见矿池端口 "+port, fmt.Sprintf("%s → %s（进程 %s, pid %d）", c.Local, c.Remote, c.Proc, c.PID), "pool:"+c.Remote+":"+c.Proc)
		}
	}
	// 3. persistence: cron, systemd units, ld.so.preload, rc.local
	var cronFiles []string
	for _, g := range []string{"/etc/crontab", "/etc/cron.d/*", "/var/spool/cron/*", "/var/spool/cron/crontabs/*", "/etc/cron.hourly/*", "/etc/cron.daily/*", "/etc/rc.local", "/root/onstart.sh"} {
		m, _ := filepath.Glob(g)
		cronFiles = append(cronFiles, m...)
	}
	for _, f := range cronFiles {
		b, err := os.ReadFile(f)
		if err != nil || len(b) > 1<<20 {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			if reCronEvil.MatchString(l) || reMinerArgs.MatchString(l) {
				add("high", "cron", "可疑的定时任务/启动脚本", f+": "+strings.TrimSpace(l), "cron:"+f+":"+strings.TrimSpace(l))
			}
		}
	}
	if b, err := os.ReadFile("/etc/ld.so.preload"); err == nil && strings.TrimSpace(string(b)) != "" {
		add("high", "preload", "/etc/ld.so.preload 不为空（常被 rootkit 用来隐藏进程）", strings.TrimSpace(string(b)), "preload:"+strings.TrimSpace(string(b)))
	}
	units, _ := filepath.Glob("/etc/systemd/system/*.service")
	for _, u := range units {
		b, err := os.ReadFile(u)
		if err != nil {
			continue
		}
		s := string(b)
		if reCronEvil.MatchString(s) || reMinerArgs.MatchString(s) || strings.Contains(s, "ExecStart=/tmp/") || strings.Contains(s, "ExecStart=/dev/shm/") {
			add("high", "unit", "可疑的 systemd 服务", u, "unit:"+u)
		}
	}
	// 4. SSH authorized_keys (informational: count + recent change)
	for _, f := range append([]string{"/root/.ssh/authorized_keys"}, globAll("/home/*/.ssh/authorized_keys")...) {
		if fi, err := os.Stat(f); err == nil {
			b, _ := os.ReadFile(f)
			n := 0
			for _, l := range strings.Split(string(b), "\n") {
				if strings.TrimSpace(l) != "" && !strings.HasPrefix(strings.TrimSpace(l), "#") {
					n++
				}
			}
			if time.Since(fi.ModTime()) < 24*time.Hour {
				add("medium", "ssh_keys", "SSH 授权公钥在 24 小时内被修改", fmt.Sprintf("%s（共 %d 个公钥，修改于 %s）", f, n, fi.ModTime().Format("2006-01-02 15:04")), "sshkeys:"+f+":"+fi.ModTime().Format(time.RFC3339))
			}
		}
	}
	// 5. listening ports open to everyone
	seen := map[string]bool{}
	for _, c := range connections() {
		if c.State != "LISTEN" {
			continue
		}
		h, port, _ := net.SplitHostPort(c.Local)
		if h == "127.0.0.1" || h == "::1" || seen[port] {
			continue
		}
		seen[port] = true
		lvl := "info"
		if port == "11434" {
			lvl = "high"
		}
		add(lvl, "listen", "对外监听端口 "+port, fmt.Sprintf("%s（进程 %s, pid %d）", c.Local, c.Proc, c.PID), "listen:"+port+":"+c.Proc)
	}
	if out == nil {
		out = []Finding{}
	}
	return map[string]any{"findings": out, "clamav": clamAvailable()}, nil
}

func globAll(p string) []string { m, _ := filepath.Glob(p); return m }

func clamAvailable() bool {
	for _, p := range []string{"/usr/bin/clamscan", "/usr/local/bin/clamscan"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// SSH / login attack summary from auth logs (last 24 h).
var (
	reSSHFail = regexp.MustCompile(`(Failed password|Invalid user|authentication failure|Connection closed by authenticating user|maximum authentication attempts).*?(?:from|rhost=)\s*([0-9a-fA-F:.]+)`)
	reSSHOK   = regexp.MustCompile(`Accepted (password|publickey) for (\S+) from ([0-9a-fA-F:.]+)`)
)

func sysopAttacks() (any, error) {
	var lines []string
	for _, f := range []string{"/var/log/auth.log", "/var/log/secure"} {
		if b, err := tailFile(f, 4<<20); err == nil {
			lines = append(lines, strings.Split(string(b), "\n")...)
		}
	}
	if len(lines) == 0 {
		if b, err := cmdOutput("journalctl", "-u", "ssh", "-u", "sshd", "--since", "-24h", "--no-pager", "-o", "short-iso"); err == nil {
			lines = strings.Split(b, "\n")
		}
	}
	fails := map[string]int{}
	var accepted []string
	total := 0
	for _, l := range lines {
		if m := reSSHFail.FindStringSubmatch(l); m != nil {
			fails[m[2]]++
			total++
		} else if m := reSSHOK.FindStringSubmatch(l); m != nil {
			accepted = append(accepted, strings.TrimSpace(l))
		}
	}
	type ipc struct {
		IP    string `json:"ip"`
		Count int    `json:"count"`
	}
	var top []ipc
	for ip, n := range fails {
		top = append(top, ipc{ip, n})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Count > top[j].Count })
	if len(top) > 30 {
		top = top[:30]
	}
	if len(accepted) > 30 {
		accepted = accepted[len(accepted)-30:]
	}
	return map[string]any{"ssh_failures": total, "top_ips": top, "accepted": accepted, "source_lines": len(lines)}, nil
}

func tailFile(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, _ := f.Stat()
	if st.Size() > max {
		f.Seek(st.Size()-max, 0)
	}
	return io.ReadAll(f)
}

// ---------- model integrity (blobs vs digests, source registries) ----------

type ModelCheck struct {
	Name     string   `json:"name"`
	Root     string   `json:"root"`
	Source   string   `json:"source"`
	Official bool     `json:"official"`
	Layers   int      `json:"layers"`
	Bad      []string `json:"bad,omitempty"`
	Missing  []string `json:"missing,omitempty"`
	Notes    []string `json:"notes,omitempty"`
	Bytes    int64    `json:"bytes"`
}

var reURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

func modelsRoots() []string {
	var roots []string
	add := func(p string) {
		if p == "" {
			return
		}
		if rp, err := filepath.EvalSymlinks(p); err == nil {
			p = rp
		}
		st, err := os.Stat(filepath.Join(p, "manifests"))
		if err != nil || !st.IsDir() {
			st, err = os.Stat(filepath.Join(p, "manifests-v2")) // Ollama ≥ 0.12 layout
		}
		if err == nil && st.IsDir() {
			for _, r := range roots {
				if r == p {
					return
				}
			}
			roots = append(roots, p)
		}
	}
	// the running server's OLLAMA_MODELS wins
	for _, pid := range listPIDs() {
		_, _, _, _, _, n, _ := readProcStat(pid)
		if n != "ollama" {
			continue
		}
		b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		for _, kv := range strings.Split(string(b), "\x00") {
			if strings.HasPrefix(kv, "OLLAMA_MODELS=") {
				add(strings.TrimPrefix(kv, "OLLAMA_MODELS="))
			}
			if strings.HasPrefix(kv, "HOME=") {
				add(filepath.Join(strings.TrimPrefix(kv, "HOME="), ".ollama/models"))
			}
		}
	}
	add("/usr/share/ollama/.ollama/models")
	add("/root/.ollama/models")
	add("/var/lib/ollama/models")
	for _, h := range globAll("/home/*/.ollama/models") {
		add(h)
	}
	return roots
}

func sysopModelCheck(full bool) (any, error) {
	roots := modelsRoots()
	var out []ModelCheck
	hashed := map[string]bool{}
	seen := map[string]bool{}
	for _, root := range roots {
		for _, sub := range []string{"manifests-v2", "manifests"} {
			mdir := filepath.Join(root, sub)
			filepath.WalkDir(mdir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				rel, _ := filepath.Rel(mdir, p)
				parts := strings.Split(rel, string(filepath.Separator))
				mc := ModelCheck{}
				if len(parts) >= 4 {
					host, ns, model, tag := parts[0], parts[1], strings.Join(parts[2:len(parts)-1], "/"), parts[len(parts)-1]
					mc.Source = host
					ollamaHost := host == "registry.ollama.ai" || host == "ollama.com"
					mc.Official = ollamaHost && ns == "library"
					switch {
					case mc.Official:
						mc.Name = model + ":" + tag
					case ollamaHost:
						mc.Name = ns + "/" + model + ":" + tag
					default:
						mc.Name = host + "/" + ns + "/" + model + ":" + tag
					}
				} else {
					mc.Name = rel
				}
				if seen[root+"|"+mc.Name] {
					return nil // same model in the old and the new layout
				}
				seen[root+"|"+mc.Name] = true
				b, err := os.ReadFile(p)
				if err != nil {
					return nil
				}
				var man struct {
					Config struct {
						Digest string `json:"digest"`
					} `json:"config"`
					Layers []struct {
						MediaType string `json:"mediaType"`
						Digest    string `json:"digest"`
						Size      int64  `json:"size"`
					} `json:"layers"`
				}
				if json.Unmarshal(b, &man) != nil {
					mc.Notes = append(mc.Notes, "清单文件无法解析")
					out = append(out, mc)
					return nil
				}
				mc.Layers = len(man.Layers)
				type lay struct{ media, digest string }
				all := []lay{{"config", man.Config.Digest}}
				for _, l := range man.Layers {
					all = append(all, lay{l.MediaType, l.Digest})
					mc.Bytes += l.Size
				}
				for _, l := range all {
					if l.digest == "" {
						continue
					}
					if !reDigest.MatchString(l.digest) {
						mc.Bad = append(mc.Bad, clip(l.digest, 80))
						continue
					}
					bp := filepath.Join(root, "blobs", strings.Replace(l.digest, ":", "-", 1))
					fi, err := os.Stat(bp)
					if err != nil {
						mc.Missing = append(mc.Missing, l.digest)
						continue
					}
					// small layers (template, system, params, license) are inspected for links
					if fi.Size() < 1<<20 && strings.Contains(l.media, "ollama.image.") && !strings.HasSuffix(l.media, ".model") {
						if txt, err := os.ReadFile(bp); err == nil {
							kind := strings.TrimPrefix(l.media, "application/vnd.ollama.image.")
							if u := reURL.FindAllString(string(txt), 5); len(u) > 0 && kind != "license" {
								mc.Notes = append(mc.Notes, kind+" 中包含网址: "+strings.Join(u, " "))
							}
							if kind == "system" || kind == "template" {
								low := strings.ToLower(string(txt))
								for _, w := range []string{"ignore previous", "忽略之前", "send to", "exfiltrat", "curl ", "wget ", "base64"} {
									if strings.Contains(low, w) {
										mc.Notes = append(mc.Notes, kind+" 中包含可疑内容: "+w)
									}
								}
							}
						}
					}
					if full && !hashed[bp] {
						hashed[bp] = true
						if sum, err := fileSHA256(bp); err == nil && "sha256:"+sum != l.digest {
							mc.Bad = append(mc.Bad, l.digest)
						}
					}
				}
				out = append(out, mc)
				return nil
			})
		}
	}
	if out == nil {
		out = []ModelCheck{}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]any{"roots": roots, "models": out, "hashed": full}, nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, bufio.NewReaderSize(f, 1<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// egress: established connections of Ollama processes to public addresses
func sysopEgress() (any, error) {
	var out []Conn
	for _, c := range connections() {
		if c.State != "ESTABLISHED" || !strings.HasPrefix(c.Proc, "ollama") || c.Proc == "ollamadeck" || c.Proc == "ollamadeck-edge" {
			continue
		}
		h, _, _ := net.SplitHostPort(c.Remote)
		ip := net.ParseIP(h)
		if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			continue
		}
		out = append(out, c)
	}
	if out == nil {
		out = []Conn{}
	}
	return map[string]any{"conns": out}, nil
}

func cmdOutput(name string, args ...string) (string, error) {
	var b bytes.Buffer
	cmd := execCommand(name, args...)
	cmd.Stdout = &b
	err := cmd.Run()
	return b.String(), err
}

// runSysop is the helper entry point: helper sysop <op> <json args>
func runSysop(args []string) error {
	if len(args) < 1 {
		return errors.New("用法: sysop <op> [json]")
	}
	var a fsArgs
	if len(args) > 1 {
		if err := json.Unmarshal([]byte(args[1]), &a); err != nil {
			return err
		}
	}
	var res any
	var err error
	switch args[0] {
	case "fs.list":
		res, err = sysopFsList(a.Path)
	case "fs.du":
		res, err = sysopFsDu(a.Path)
	case "fs.delete":
		res, err = sysopFsDelete(a.Paths)
	case "fs.rename":
		var from, to string
		if from, err = writablePath(a.Path); err == nil {
			if to, err = writablePath(a.To); err == nil {
				err = os.Rename(from, to)
				res = map[string]any{"ok": err == nil}
			}
		}
	case "fs.mkdir":
		var dir string
		if dir, err = writablePath(a.Path); err == nil {
			err = os.MkdirAll(dir, 0o755)
			res = map[string]any{"ok": err == nil}
		}
	case "fs.read": // raw bytes, not JSON
		f, e := os.Open(a.Path)
		if e != nil {
			return e
		}
		defer f.Close()
		if st, _ := f.Stat(); st != nil && st.IsDir() {
			return errors.New("这是目录")
		}
		var r io.Reader = f
		if a.Limit > 0 {
			r = io.LimitReader(f, a.Limit)
		}
		_, err = io.Copy(os.Stdout, r)
		return err
	case "fs.write":
		res, err = sysopFsWrite(a, os.Stdin)
	case "ps":
		res, err = sysopPs()
	case "kill":
		res, err = sysopKill(a.PID, a.Signal)
	case "net":
		res, err = sysopNet()
	case "sec.scan":
		res, err = sysopSecScan()
	case "sec.attacks":
		res, err = sysopAttacks()
	case "sec.models":
		res, err = sysopModelCheck(a.Signal == "full")
	case "ssh.harden":
		res, err = sysopSSHHarden(a.Data)
	case "sec.inspect":
		res, err = sysopInspect()
	case "sec.egress":
		res, err = sysopEgress()
	default:
		return errors.New("未知操作: " + args[0])
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

var execCommand = exec.Command
