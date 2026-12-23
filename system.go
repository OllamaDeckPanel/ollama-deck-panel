// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type GPUInfo struct {
	Mode    string   `json:"mode"` // nvidia | amd | cpu
	Devices []string `json:"devices"`
	Driver  string   `json:"driver"`
	VRAMMB  int64    `json:"vram_mb"`
	Notes   []string `json:"notes"`
}

type DiskInfo struct {
	Path    string  `json:"path"`
	TotalGB float64 `json:"total_gb"`
	FreeGB  float64 `json:"free_gb"`
}

type SystemInfo struct {
	Hostname string     `json:"hostname"`
	OS       string     `json:"os"`
	Kernel   string     `json:"kernel"`
	Arch     string     `json:"arch"`
	CPUModel string     `json:"cpu_model"`
	CPUCores int        `json:"cpu_cores"`
	CPUFlags []string   `json:"cpu_flags"` // avx/avx2/avx512f presence
	MemTotal float64    `json:"mem_total_gb"`
	MemAvail float64    `json:"mem_avail_gb"`
	Load     string     `json:"load"`
	Uptime   string     `json:"uptime"`
	Disks    []DiskInfo `json:"disks"`
	GPU      GPUInfo    `json:"gpu"`
	LANIPs   []string   `json:"lan_ips"`
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func osPretty() string {
	for _, l := range strings.Split(readFile("/etc/os-release"), "\n") {
		if strings.HasPrefix(l, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(l, "PRETTY_NAME="), `"`)
		}
	}
	return runtime.GOOS
}

func diskInfo(p string) *DiskInfo {
	var st syscall.Statfs_t
	for q := p; q != "/" && q != "."; q = filepath.Dir(q) {
		if syscall.Statfs(q, &st) == nil {
			return &DiskInfo{Path: p, TotalGB: float64(st.Blocks) * float64(st.Bsize) / 1e9, FreeGB: float64(st.Bavail) * float64(st.Bsize) / 1e9}
		}
	}
	if syscall.Statfs("/", &st) == nil {
		return &DiskInfo{Path: p, TotalGB: float64(st.Blocks) * float64(st.Bsize) / 1e9, FreeGB: float64(st.Bavail) * float64(st.Bsize) / 1e9}
	}
	return nil
}

func lanIPs() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "veth") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				out = append(out, ipn.IP.String())
			}
		}
	}
	return out
}

func (a *App) systemInfo() SystemInfo {
	si := SystemInfo{OS: osPretty(), Arch: runtime.GOARCH, CPUCores: runtime.NumCPU()}
	si.Hostname, _ = os.Hostname()
	si.Kernel = strings.TrimSpace(readFile("/proc/sys/kernel/osrelease"))
	flags := map[string]bool{}
	for _, l := range strings.Split(readFile("/proc/cpuinfo"), "\n") {
		if si.CPUModel == "" && (strings.HasPrefix(l, "model name") || strings.HasPrefix(l, "Model")) {
			if i := strings.Index(l, ":"); i > 0 {
				si.CPUModel = strings.TrimSpace(l[i+1:])
			}
		}
		if strings.HasPrefix(l, "flags") && len(flags) == 0 {
			for _, f := range strings.Fields(l) {
				flags[f] = true
			}
		}
	}
	for _, f := range []string{"avx", "avx2", "avx512f", "avx_vnni"} {
		if flags[f] {
			si.CPUFlags = append(si.CPUFlags, f)
		}
	}
	mem := map[string]float64{}
	for _, l := range strings.Split(readFile("/proc/meminfo"), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 {
			v, _ := strconv.ParseFloat(f[1], 64)
			mem[strings.TrimSuffix(f[0], ":")] = v / 1024 / 1024
		}
	}
	si.MemTotal, si.MemAvail = mem["MemTotal"], mem["MemAvailable"]
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) >= 3 {
		si.Load = strings.Join(f[:3], " ")
	}
	if f := strings.Fields(readFile("/proc/uptime")); len(f) > 0 {
		s, _ := strconv.ParseFloat(f[0], 64)
		d := time.Duration(s) * time.Second
		si.Uptime = fmt.Sprintf("%d 天 %d 小时", int(d.Hours())/24, int(d.Hours())%24)
	}
	seen := map[string]bool{}
	for _, p := range []string{a.cfg.DataDir, a.modelsDir()} {
		if d := diskInfo(p); d != nil && !seen[fmt.Sprintf("%.1f/%.1f", d.TotalGB, d.FreeGB)] {
			seen[fmt.Sprintf("%.1f/%.1f", d.TotalGB, d.FreeGB)] = true
			si.Disks = append(si.Disks, *d)
		}
	}
	si.GPU = detectGPU()
	si.LANIPs = lanIPs()
	return si
}

func (a *App) modelsDir() string {
	var env map[string]string
	if a.getSettingJSON("ollama_env", &env) && env["OLLAMA_MODELS"] != "" {
		return env["OLLAMA_MODELS"]
	}
	if a.cfg.ManageOllama { // ollama serve runs as the panel's user (root in containers)
		if v := os.Getenv("OLLAMA_MODELS"); v != "" {
			return v
		}
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, ".ollama", "models")
		}
	}
	return "/usr/share/ollama/.ollama/models"
}

// detectGPU is best-effort and never fails: no GPU simply means CPU mode.
func detectGPU() GPUInfo {
	g := GPUInfo{Mode: "cpu", Devices: []string{}, Notes: []string{}}
	hasNV, hasAMD := false, false
	devs, _ := filepath.Glob("/sys/bus/pci/devices/*")
	for _, d := range devs {
		class := strings.TrimSpace(readFile(d + "/class"))
		if !strings.HasPrefix(class, "0x03") {
			continue
		}
		vendor := strings.TrimSpace(readFile(d + "/vendor"))
		switch vendor {
		case "0x10de":
			hasNV = true
		case "0x1002":
			hasAMD = true
		}
	}
	if p, err := exec.LookPath("nvidia-smi"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, p, "--query-gpu=name,memory.total,driver_version", "--format=csv,noheader,nounits").Output()
		if err == nil {
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				f := strings.Split(l, ",")
				if len(f) >= 3 {
					g.Devices = append(g.Devices, strings.TrimSpace(f[0]))
					mb, _ := strconv.ParseInt(strings.TrimSpace(f[1]), 10, 64)
					g.VRAMMB += mb
					g.Driver = "NVIDIA " + strings.TrimSpace(f[2])
				}
			}
			if len(g.Devices) > 0 {
				g.Mode = "nvidia"
			}
		} else if hasNV {
			g.Notes = append(g.Notes, "nvidia-smi 执行失败，驱动可能未正确加载")
		}
	}
	if g.Mode == "cpu" && hasNV {
		g.Devices = append(g.Devices, "NVIDIA 显卡（未检测到驱动）")
		g.Notes = append(g.Notes, "检测到 NVIDIA 显卡但没有可用驱动，Ollama 会以 CPU 模式运行。安装驱动：Ubuntu 用 `sudo ubuntu-drivers install`，Debian 参考 wiki.debian.org/NvidiaGraphicsDrivers，然后重启。")
	}
	if g.Mode == "cpu" && hasAMD {
		if _, err := os.Stat("/dev/kfd"); err == nil {
			g.Mode = "amd"
			g.Devices = append(g.Devices, "AMD 显卡（ROCm）")
			g.Driver = "ROCm (/dev/kfd)"
		} else {
			g.Devices = append(g.Devices, "AMD 显卡（未检测到 ROCm）")
			g.Notes = append(g.Notes, "检测到 AMD 显卡但没有 /dev/kfd，Ollama 会以 CPU 模式运行。")
		}
	}
	if g.Mode == "cpu" && !hasNV && !hasAMD {
		g.Notes = append(g.Notes, "未检测到独立显卡，Ollama 将以纯 CPU 模式运行。建议选择 4B 及以下的小模型，推理速度主要取决于 CPU 核数与内存带宽。")
	}
	return g
}

type OllamaStatus struct {
	Installed     bool     `json:"installed"`
	BinPath       string   `json:"bin_path"`
	ServiceActive string   `json:"service_active"`
	Managed       bool     `json:"managed"` // container mode: the panel runs ollama serve itself
	Reachable     bool     `json:"reachable"`
	Version       string   `json:"version"`
	ExposedAddrs  []string `json:"exposed_addrs"` // non-loopback listeners on 11434
	Error         string   `json:"error,omitempty"`
}

func (a *App) ollamaStatus(ctx context.Context) OllamaStatus {
	st := OllamaStatus{Managed: a.cfg.ManageOllama}
	for _, p := range []string{"/usr/local/bin/ollama", "/usr/bin/ollama"} {
		if _, err := os.Stat(p); err == nil {
			st.Installed, st.BinPath = true, p
			break
		}
	}
	if !st.Installed {
		if p, err := exec.LookPath("ollama"); err == nil {
			st.Installed, st.BinPath = true, p
		}
	}
	if a.cfg.ManageOllama {
		if a.ollamaProc.sup.isRunning() {
			st.ServiceActive = "active"
		} else if portInUse("127.0.0.1:11434") {
			st.ServiceActive = "external"
		} else {
			st.ServiceActive = "inactive"
		}
	} else if out, err := exec.Command("systemctl", "is-active", "ollama").Output(); err == nil || len(out) > 0 {
		st.ServiceActive = strings.TrimSpace(string(out))
	}
	v, err := a.ollama.version(ctx)
	if err == nil {
		st.Reachable, st.Version = true, v
	} else {
		st.Error = err.Error()
	}
	st.ExposedAddrs = exposedListeners(11434)
	return st
}

// exposedListeners lists non-loopback LISTEN sockets on the given port from /proc/net/tcp{,6}.
func exposedListeners(port int) []string {
	out := []string{}
	hexPort := fmt.Sprintf("%04X", port)
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		sc := bufio.NewScanner(strings.NewReader(readFile(f)))
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 4 || fs[3] != "0A" { // 0A = LISTEN
				continue
			}
			parts := strings.Split(fs[1], ":")
			if len(parts) != 2 || parts[1] != hexPort {
				continue
			}
			addr := parts[0]
			loop := addr == "0100007F" || addr == "00000000000000000000000001000000"
			if !loop {
				if addr == "00000000" || addr == "00000000000000000000000000000000" {
					out = append(out, "0.0.0.0（所有网卡）")
				} else {
					out = append(out, addr)
				}
			}
		}
	}
	return out
}

// ---------- privileged actions via sudo helper ----------

// sudoHelper runs "sudo -n <self> helper <args...>", streaming output lines to onLine.
func (a *App) sudoHelper(ctx context.Context, stdin string, onLine func(string), args ...string) error {
	full := append([]string{"-n", a.cfg.SelfBin, "helper"}, args...)
	cmd := exec.CommandContext(ctx, "sudo", full...)
	if os.Geteuid() == 0 {
		cmd = exec.CommandContext(ctx, a.cfg.SelfBin, append([]string{"helper"}, args...)...)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("无法执行辅助命令（检查 sudoers 配置）: %w", err)
	}
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			if onLine != nil {
				onLine(sc.Text())
			}
		}
		close(done)
	}()
	err := cmd.Wait()
	pw.Close()
	<-done
	if err != nil {
		return fmt.Errorf("辅助命令失败: %w", err)
	}
	return nil
}

func (a *App) sudoHelperOutput(ctx context.Context, stdin string, args ...string) (string, error) {
	var sb strings.Builder
	err := a.sudoHelper(ctx, stdin, func(l string) { sb.WriteString(l + "\n") }, args...)
	return sb.String(), err
}

// ---------- the root helper itself ----------

var (
	reVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?$`)
	reEnvVal  = regexp.MustCompile(`^[A-Za-z0-9_./:,=@+\-]*$`)
)

// Ollama env vars editable from the panel. OLLAMA_HOST is always forced to loopback.
var allowedOllamaEnv = map[string]bool{
	"OLLAMA_MODELS": true, "OLLAMA_KEEP_ALIVE": true, "OLLAMA_NUM_PARALLEL": true, "OLLAMA_MAX_LOADED_MODELS": true,
	"OLLAMA_MAX_QUEUE": true, "OLLAMA_CONTEXT_LENGTH": true, "OLLAMA_FLASH_ATTENTION": true, "OLLAMA_KV_CACHE_TYPE": true,
	"OLLAMA_NO_CLOUD": true, "HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "OLLAMA_LLM_LIBRARY": true,
	"CUDA_VISIBLE_DEVICES": true,
}

const overridePath = "/etc/systemd/system/ollama.service.d/ollamadeck.conf"

func runHelper(args []string) int {
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "helper 需要 root 权限")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "缺少动作")
		return 1
	}
	var err error
	switch args[0] {
	case "install-ollama":
		err = helperInstallOllama(args[1:])
	case "ollama-env":
		err = helperWriteEnv(os.Stdin)
	case "ollama-service":
		if len(args) != 2 || (args[1] != "start" && args[1] != "stop" && args[1] != "restart") {
			err = errors.New("用法: ollama-service start|stop|restart")
		} else {
			err = run("systemctl", args[1], "ollama")
		}
	case "ollama-pubkey":
		b, e := os.ReadFile("/usr/share/ollama/.ollama/id_ed25519.pub")
		if e != nil {
			err = errors.New("找不到 Ollama 服务的公钥（/usr/share/ollama/.ollama/id_ed25519.pub），请先启动一次 Ollama 服务")
		} else {
			fmt.Println(strings.TrimSpace(string(b)))
		}
	case "scan-models":
		err = helperScanModels()
	case "import-models":
		if len(args) != 2 {
			err = errors.New("用法: import-models <目录>")
		} else {
			err = helperImportModels(args[1])
		}
	case "sysop":
		err = runSysop(args[1:])
	case "shell":
		err = helperShell()
	case "update-start":
		err = helperUpdateStart(os.Stdin)
	case "update-run":
		err = helperUpdateRun()
	case "ollama-logs":
		err = run("journalctl", "-u", "ollama", "-n", "300", "--no-pager", "-o", "short-iso")
	default:
		err = errors.New("未知动作: " + args[0])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		return 1
	}
	return 0
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func helperInstallOllama(args []string) error {
	env := os.Environ()
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--version":
			if i+1 >= len(args) || !reVersion.MatchString(args[i+1]) {
				return errors.New("版本号格式错误")
			}
			env = append(env, "OLLAMA_VERSION="+args[i+1])
			i++
		case "--proxy":
			if i+1 >= len(args) {
				return errors.New("缺少代理地址")
			}
			u, err := url.Parse(args[i+1])
			if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") || u.Host == "" {
				return errors.New("代理地址格式错误")
			}
			env = append(env, "https_proxy="+args[i+1], "http_proxy="+args[i+1], "HTTPS_PROXY="+args[i+1], "HTTP_PROXY="+args[i+1])
			i++
		default:
			return errors.New("未知参数: " + args[i])
		}
	}
	// make sure tools the official script needs exist on Debian/Ubuntu
	if _, err := exec.LookPath("apt-get"); err == nil {
		need := []string{}
		for bin, pkg := range map[string]string{"curl": "curl", "zstd": "zstd", "lspci": "pciutils"} {
			if _, err := exec.LookPath(bin); err != nil {
				need = append(need, pkg)
			}
		}
		if len(need) > 0 {
			sort.Strings(need)
			fmt.Println(">>> 安装依赖:", strings.Join(need, " "))
			c := exec.Command("apt-get", append([]string{"install", "-y", "-q"}, need...)...)
			c.Env = append(env, "DEBIAN_FRONTEND=noninteractive")
			c.Stdout, c.Stderr = os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				fmt.Println("依赖安装失败，继续尝试:", err)
			}
		}
	}
	fmt.Println(">>> 运行 Ollama 官方安装脚本 https://ollama.com/install.sh")
	cmd := exec.Command("sh", "-c", "curl -fsSL https://ollama.com/install.sh | sh")
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("官方安装脚本失败: %w", err)
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		fmt.Println(">>> 当前环境没有 systemd（Docker / Vast.ai 等容器），Ollama 将由 OllamaDeck 面板直接启动和管理")
		return nil
	}
	fmt.Println(">>> 写入 systemd 覆盖配置，Ollama 只监听 127.0.0.1:11434")
	if _, err := os.Stat(overridePath); err != nil {
		if err := writeOverride(map[string]string{}); err != nil {
			return err
		}
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := run("systemctl", "enable", "ollama"); err != nil {
		return err
	}
	if err := run("systemctl", "restart", "ollama"); err != nil {
		return err
	}
	for i := 0; i < 30; i++ {
		if out, err := exec.Command("curl", "-fsS", "http://127.0.0.1:11434/api/version").Output(); err == nil {
			fmt.Println(">>> Ollama 已启动:", strings.TrimSpace(string(out)))
			return nil
		}
		time.Sleep(time.Second)
	}
	return errors.New("Ollama 启动超时，请查看日志")
}

func writeOverride(vars map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(overridePath), 0o755); err != nil {
		return err
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteString("# 由 OllamaDeck 生成，请在面板中修改\n[Service]\n")
	sb.WriteString("Environment=\"OLLAMA_HOST=127.0.0.1:11434\"\n")
	for _, k := range keys {
		sb.WriteString(fmt.Sprintf("Environment=\"%s=%s\"\n", k, vars[k]))
	}
	return os.WriteFile(overridePath, []byte(sb.String()), 0o644)
}

func helperWriteEnv(r io.Reader) error {
	var vars map[string]string
	if err := json.NewDecoder(io.LimitReader(r, 64*1024)).Decode(&vars); err != nil {
		return errors.New("输入格式错误")
	}
	clean := map[string]string{}
	for k, v := range vars {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !allowedOllamaEnv[k] {
			return errors.New("不允许设置的变量: " + k)
		}
		if !reEnvVal.MatchString(v) {
			return errors.New("变量值包含非法字符: " + k)
		}
		clean[k] = v
	}
	if dir := clean["OLLAMA_MODELS"]; dir != "" {
		if !filepath.IsAbs(dir) || strings.Contains(dir, "..") {
			return errors.New("OLLAMA_MODELS 必须是绝对路径")
		}
		dir = filepath.Clean(dir)
		if strings.Count(dir, "/") < 2 {
			return errors.New("OLLAMA_MODELS 至少要两级目录，例如 /data/ollama-models")
		}
		for _, bad := range []string{"/etc", "/proc", "/sys", "/dev", "/boot", "/root", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/run", "/var/lib/ollamadeck"} {
			if (dir == bad || strings.HasPrefix(dir, bad+"/")) && !strings.HasPrefix(dir, "/usr/share/ollama") {
				return errors.New("OLLAMA_MODELS 不能放在系统目录 " + bad)
			}
		}
		if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
			_, e1 := os.Stat(filepath.Join(dir, "blobs"))
			_, e2 := os.Stat(filepath.Join(dir, "manifests"))
			if e1 != nil && e2 != nil {
				return errors.New("目录非空且不像 Ollama 模型目录，为安全起见拒绝修改属主；请指定一个空目录或新目录")
			}
		}
		clean["OLLAMA_MODELS"] = dir
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := run("chown", "-R", "ollama:ollama", dir); err != nil {
			return fmt.Errorf("修改目录属主失败: %w", err)
		}
	}
	if err := writeOverride(clean); err != nil {
		return err
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	return run("systemctl", "restart", "ollama")
}
