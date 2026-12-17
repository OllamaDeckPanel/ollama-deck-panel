package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Live resource monitoring: a sampler reads /proc (and cgroup limits inside containers
// such as Vast.ai, where /proc shows the whole host) every few seconds and keeps the
// last 30 minutes in memory for the charts.

const (
	metricsEvery = 3 * time.Second
	metricsKeep  = 600 // 30 min
)

type GPUSample struct {
	Name    string  `json:"name"`
	Util    float64 `json:"util"`
	MemUsed float64 `json:"mem_used_mb"`
	MemTot  float64 `json:"mem_total_mb"`
	Temp    float64 `json:"temp"`
}

type MetricSample struct {
	TS       int64       `json:"ts"`
	CPU      float64     `json:"cpu"` // percent of the CPUs this machine/container may use
	CPUs     float64     `json:"cpus"`
	MemUsed  float64     `json:"mem_used"` // bytes
	MemTotal float64     `json:"mem_total"`
	SwapUsed float64     `json:"swap_used"`
	SwapTot  float64     `json:"swap_total"`
	NetRx    float64     `json:"net_rx"` // bytes/s
	NetTx    float64     `json:"net_tx"`
	DiskR    float64     `json:"disk_read"` // bytes/s
	DiskW    float64     `json:"disk_write"`
	Load1    float64     `json:"load1"`
	GPUs     []GPUSample `json:"gpus,omitempty"`
}

type DiskUsage struct {
	Path  string  `json:"path"`
	Label string  `json:"label"`
	Total float64 `json:"total"`
	Used  float64 `json:"used"`
	Free  float64 `json:"free"`
}

type Metrics struct {
	mu      sync.Mutex
	samples []MetricSample
	cgroup  bool // limits came from cgroup (container)

	prevCPUTotal, prevCPUIdle float64
	prevCgUsage               float64
	prevNetRx, prevNetTx      float64
	prevDiskR, prevDiskW      float64
	prevAt                    time.Time
	nvidia                    string
	gpuTick                   int
	lastGPU                   []GPUSample
}

func (m *Metrics) run(ctx context.Context) {
	m.nvidia, _ = exec.LookPath("nvidia-smi")
	t := time.NewTicker(metricsEvery)
	defer t.Stop()
	for {
		m.sample()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func atof(s string) float64 { v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64); return v }

func readKV(path string) map[string]float64 {
	out := map[string]float64{}
	for _, l := range strings.Split(readFile(path), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 {
			out[strings.TrimSuffix(f[0], ":")] = atof(f[1])
		}
	}
	return out
}

// cgroupCPUs returns the CPU quota in cores (cgroup v2 cpu.max), or 0 if unlimited.
func cgroupCPUs() float64 {
	f := strings.Fields(readFile("/sys/fs/cgroup/cpu.max"))
	if len(f) == 2 && f[0] != "max" {
		q, p := atof(f[0]), atof(f[1])
		if q > 0 && p > 0 {
			return q / p
		}
	}
	// cgroup v1
	q, p := atof(readFile("/sys/fs/cgroup/cpu/cpu.cfs_quota_us")), atof(readFile("/sys/fs/cgroup/cpu/cpu.cfs_period_us"))
	if q > 0 && p > 0 {
		return q / p
	}
	return 0
}

func cgroupCPUUsageSec() (float64, bool) {
	if st := readKV("/sys/fs/cgroup/cpu.stat"); st["usage_usec"] > 0 {
		return st["usage_usec"] / 1e6, true
	}
	if s := readFile("/sys/fs/cgroup/cpuacct/cpuacct.usage"); strings.TrimSpace(s) != "" {
		return atof(s) / 1e9, true
	}
	return 0, false
}

// cgroupMem returns (used, limit) bytes when a memory limit smaller than the host is set.
func cgroupMem(hostTotal float64) (float64, float64, bool) {
	limS := strings.TrimSpace(readFile("/sys/fs/cgroup/memory.max"))
	cur := atof(readFile("/sys/fs/cgroup/memory.current"))
	inactive := readKV("/sys/fs/cgroup/memory.stat")["inactive_file"]
	if limS == "" { // cgroup v1
		limS = strings.TrimSpace(readFile("/sys/fs/cgroup/memory/memory.limit_in_bytes"))
		cur = atof(readFile("/sys/fs/cgroup/memory/memory.usage_in_bytes"))
		inactive = readKV("/sys/fs/cgroup/memory/memory.stat")["total_inactive_file"]
	}
	lim := atof(limS)
	if limS == "max" || lim <= 0 || lim >= hostTotal {
		return 0, 0, false
	}
	used := cur - inactive
	if used < 0 {
		used = cur
	}
	return used, lim, true
}

func isWholeDisk(name string) bool {
	switch {
	case strings.HasPrefix(name, "loop"), strings.HasPrefix(name, "ram"), strings.HasPrefix(name, "dm-"), strings.HasPrefix(name, "zram"):
		return false
	case strings.HasPrefix(name, "nvme"), strings.HasPrefix(name, "mmcblk"):
		return !strings.Contains(name[4:], "p")
	case strings.HasPrefix(name, "sd"), strings.HasPrefix(name, "vd"), strings.HasPrefix(name, "xvd"), strings.HasPrefix(name, "hd"):
		last := name[len(name)-1]
		return last < '0' || last > '9'
	}
	return false
}

func (m *Metrics) sample() {
	now := time.Now()
	s := MetricSample{TS: now.Unix()}
	dt := now.Sub(m.prevAt).Seconds()
	first := m.prevAt.IsZero()

	// CPU
	host := float64(0)
	var total, idle float64
	for _, l := range strings.Split(readFile("/proc/stat"), "\n") {
		if strings.HasPrefix(l, "cpu ") {
			f := strings.Fields(l)[1:]
			for i, v := range f {
				x := atof(v)
				if i < 8 { // guest time is already included in user
					total += x
				}
				if i == 3 || i == 4 {
					idle += x
				}
			}
		} else if strings.HasPrefix(l, "cpu") {
			host++
		}
	}
	s.CPUs = host
	quota := cgroupCPUs()
	cgUsage, hasCg := cgroupCPUUsageSec()
	if quota > 0 && hasCg {
		s.CPUs = quota
		if !first && dt > 0 {
			s.CPU = (cgUsage - m.prevCgUsage) / dt / quota * 100
		}
		m.cgroup = true
	} else if !first && total > m.prevCPUTotal {
		s.CPU = (1 - (idle-m.prevCPUIdle)/(total-m.prevCPUTotal)) * 100
	}
	m.prevCPUTotal, m.prevCPUIdle, m.prevCgUsage = total, idle, cgUsage
	if s.CPU < 0 {
		s.CPU = 0
	} else if s.CPU > 100 {
		s.CPU = 100
	}

	// memory
	mi := readKV("/proc/meminfo")
	s.MemTotal = mi["MemTotal"] * 1024
	s.MemUsed = (mi["MemTotal"] - mi["MemAvailable"]) * 1024
	s.SwapTot = mi["SwapTotal"] * 1024
	s.SwapUsed = (mi["SwapTotal"] - mi["SwapFree"]) * 1024
	if used, lim, ok := cgroupMem(s.MemTotal); ok {
		s.MemUsed, s.MemTotal = used, lim
		m.cgroup = true
	}

	// network (all non-loopback interfaces of this namespace)
	var rx, tx float64
	for _, l := range strings.Split(readFile("/proc/net/dev"), "\n") {
		i := strings.Index(l, ":")
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(l[:i])
		f := strings.Fields(l[i+1:])
		if name == "lo" || len(f) < 9 {
			continue
		}
		rx += atof(f[0])
		tx += atof(f[8])
	}
	// disk IO (whole devices only)
	var dr, dw float64
	for _, l := range strings.Split(readFile("/proc/diskstats"), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 || !isWholeDisk(f[2]) {
			continue
		}
		dr += atof(f[5]) * 512
		dw += atof(f[9]) * 512
	}
	if !first && dt > 0 {
		s.NetRx, s.NetTx = nonNeg((rx-m.prevNetRx)/dt), nonNeg((tx-m.prevNetTx)/dt)
		s.DiskR, s.DiskW = nonNeg((dr-m.prevDiskR)/dt), nonNeg((dw-m.prevDiskW)/dt)
	}
	m.prevNetRx, m.prevNetTx, m.prevDiskR, m.prevDiskW = rx, tx, dr, dw
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) > 0 {
		s.Load1 = atof(f[0])
	}

	// GPU (NVIDIA only, every other sample to keep nvidia-smi cheap)
	if m.nvidia != "" {
		if m.gpuTick%2 == 0 {
			m.lastGPU = queryNvidia(m.nvidia)
		}
		m.gpuTick++
		s.GPUs = m.lastGPU
	}
	m.prevAt = now
	if first {
		return
	}
	m.mu.Lock()
	m.samples = append(m.samples, s)
	if len(m.samples) > metricsKeep {
		m.samples = append([]MetricSample(nil), m.samples[len(m.samples)-metricsKeep:]...)
	}
	m.mu.Unlock()
}

func nonNeg(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

func queryNvidia(bin string) []GPUSample {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil
	}
	var gs []GPUSample
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, ",")
		if len(f) < 5 {
			continue
		}
		gs = append(gs, GPUSample{Name: strings.TrimSpace(f[0]), Util: atof(f[1]), MemUsed: atof(f[2]), MemTot: atof(f[3]), Temp: atof(f[4])})
	}
	return gs
}

func (a *App) diskUsages() []DiskUsage {
	out := []DiskUsage{}
	seen := map[string]bool{}
	for _, p := range []struct{ path, label string }{{a.modelsDir(), "模型目录"}, {a.cfg.DataDir, "面板数据"}, {"/", "系统盘"}} {
		d := diskInfo(p.path)
		if d == nil {
			continue
		}
		k := strconv.FormatFloat(d.TotalGB, 'f', 2, 64) + "/" + strconv.FormatFloat(d.FreeGB, 'f', 2, 64)
		if seen[k] {
			continue
		}
		seen[k] = true
		tot, free := d.TotalGB*1e9, d.FreeGB*1e9
		out = append(out, DiskUsage{Path: p.path, Label: p.label, Total: tot, Free: free, Used: tot - free})
	}
	return out
}

func (a *App) hMetrics(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	a.metrics.mu.Lock()
	list := []MetricSample{}
	for _, s := range a.metrics.samples {
		if s.TS > since {
			list = append(list, s)
		}
	}
	cg := a.metrics.cgroup
	a.metrics.mu.Unlock()
	host, _ := os.Hostname()
	writeJSON(w, 200, map[string]any{
		"samples":  list,
		"interval": int(metricsEvery / time.Second),
		"disks":    a.diskUsages(),
		"cgroup":   cg,
		"hostname": host,
	})
}
