// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Devices: the machine the panel runs on ("local") plus remote machines reached over SSH
// (VPS, GPU servers, Vast.ai rentals). Remote Ollama stays bound to 127.0.0.1 on the remote
// host; the panel talks to it through an SSH port-forward, so no extra port is ever opened.

type Device struct {
	ID         int64         `json:"id"`
	Name       string        `json:"name"`
	Kind       string        `json:"kind"` // local | ssh
	Host       string        `json:"host"`
	Port       int           `json:"port"`
	Username   string        `json:"username"`
	Auth       string        `json:"auth"` // manager_key | password | private_key
	HasSecret  bool          `json:"has_secret"`
	HostKey    string        `json:"host_key"`
	GroupID    *int64        `json:"group_id"`
	GroupName  string        `json:"group_name"`
	OllamaPort int           `json:"ollama_port"`
	Enabled    bool          `json:"enabled"`
	Note       string        `json:"note"`
	CreatedAt  int64         `json:"created_at"`
	Status     *DeviceStatus `json:"status,omitempty"`
	// direct entry: the remote runs its own small gateway + Cloudflare tunnel (see edge.go)
	EdgeMode     string  `json:"edge_mode"` // "" | quick | token | api
	EdgeHostname string  `json:"edge_hostname"`
	EdgeURL      string  `json:"edge_url"`
	EdgeError    string  `json:"edge_error"`
	EdgeSyncedAt int64   `json:"edge_synced_at"`
	VastID       int64   `json:"vast_id"`
	VastDPH      float64 `json:"vast_dph"`
}

type DeviceStatus struct {
	Online    bool             `json:"online"`
	Error     string           `json:"error,omitempty"`
	Version   string           `json:"version"`
	Models    []string         `json:"models"`
	Tags      []map[string]any `json:"-"`
	Running   int              `json:"running"`
	Inflight  int64            `json:"inflight"`
	CheckedAt int64            `json:"checked_at"`
	Info      *RemoteInfo      `json:"info,omitempty"`
}

type RemoteInfo struct {
	CPUs     int         `json:"cpus"`
	Load1    float64     `json:"load1"`
	CPU      float64     `json:"cpu"`
	MemTotal float64     `json:"mem_total"`
	MemUsed  float64     `json:"mem_used"`
	DiskTot  float64     `json:"disk_total"`
	DiskUsed float64     `json:"disk_used"`
	GPUs     []GPUSample `json:"gpus,omitempty"`
	OS       string      `json:"os"`
	Systemd  bool        `json:"systemd"`
	Ollama   bool        `json:"ollama_installed"`
}

type DeviceGroup struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   int64  `json:"created_at"`
	Devices     int    `json:"devices"`
}

type sshConn struct {
	client *ssh.Client
	closed chan struct{}
}

type DeviceManager struct {
	app      *App
	mu       sync.Mutex
	conns    map[int64]*sshConn
	clients  map[int64]*OllamaClient
	status   map[int64]*DeviceStatus
	inflight map[int64]*int64
	signer   ssh.Signer
	pubKey   string
}

func newDeviceManager(a *App) *DeviceManager {
	return &DeviceManager{app: a, conns: map[int64]*sshConn{}, clients: map[int64]*OllamaClient{}, status: map[int64]*DeviceStatus{}, inflight: map[int64]*int64{}}
}

const deviceCols = `d.id,d.name,d.kind,d.host,d.port,d.username,d.auth,d.secret_enc,d.host_key,d.group_id,COALESCE(g.name,''),d.ollama_port,d.enabled,d.note,d.created_at,d.edge_mode,d.edge_hostname,d.edge_url,d.edge_error,d.edge_synced_at,d.vast_id,d.vast_dph`

func scanDevice(row interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	var secret string
	var gid *int64
	if err := row.Scan(&d.ID, &d.Name, &d.Kind, &d.Host, &d.Port, &d.Username, &d.Auth, &secret, &d.HostKey, &gid, &d.GroupName, &d.OllamaPort, &d.Enabled, &d.Note, &d.CreatedAt, &d.EdgeMode, &d.EdgeHostname, &d.EdgeURL, &d.EdgeError, &d.EdgeSyncedAt, &d.VastID, &d.VastDPH); err != nil {
		return nil, err
	}
	d.GroupID = gid
	d.HasSecret = secret != ""
	return &d, nil
}

func (dm *DeviceManager) list() ([]*Device, error) {
	rows, err := dm.app.db.Query(`SELECT ` + deviceCols + ` FROM devices d LEFT JOIN device_groups g ON g.id=d.group_id ORDER BY d.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (dm *DeviceManager) get(id int64) (*Device, error) {
	return scanDevice(dm.app.db.QueryRow(`SELECT `+deviceCols+` FROM devices d LEFT JOIN device_groups g ON g.id=d.group_id WHERE d.id=?`, id))
}

func (dm *DeviceManager) secret(id int64) string {
	var enc string
	dm.app.db.QueryRow(`SELECT secret_enc FROM devices WHERE id=?`, id).Scan(&enc)
	if enc == "" {
		return ""
	}
	s, _ := dm.app.decrypt(enc)
	return s
}

// localID returns the id of the "local" device, creating it on first start.
func (dm *DeviceManager) localID() int64 {
	var id int64
	if err := dm.app.db.QueryRow(`SELECT id FROM devices WHERE kind='local' ORDER BY id LIMIT 1`).Scan(&id); err == nil {
		return id
	}
	enabled := 1
	if dm.app.cfg.NoLocalOllama {
		enabled = 0
	}
	id, _ = dm.app.db.Insert(`INSERT INTO devices(name,kind,host,port,username,auth,enabled,created_at) VALUES('本机','local','',0,'','',?,?)`, enabled, time.Now().Unix())
	return id
}

// ---------- manager SSH key ----------

func (dm *DeviceManager) loadKey() error {
	path := filepath.Join(dm.app.cfg.DataDir, "ssh_ed25519")
	b, err := os.ReadFile(path)
	if err != nil {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		blk, err := ssh.MarshalPrivateKey(priv, "ollamadeck")
		if err != nil {
			return err
		}
		b = pem.EncodeToMemory(blk)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return err
		}
	}
	signer, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return err
	}
	dm.signer = signer
	host, _ := os.Hostname()
	dm.pubKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " ollamadeck@" + host
	return nil
}

// ---------- SSH connections ----------

func (dm *DeviceManager) dial(d *Device) (*ssh.Client, error) {
	var auths []ssh.AuthMethod
	switch d.Auth {
	case "password":
		pw := dm.secret(d.ID)
		auths = append(auths, ssh.Password(pw), ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
			ans := make([]string, len(qs))
			for i := range ans {
				ans[i] = pw
			}
			return ans, nil
		}))
	case "private_key":
		s, err := ssh.ParsePrivateKey([]byte(dm.secret(d.ID)))
		if err != nil {
			return nil, errors.New("私钥无法解析（只支持未加密的 OpenSSH/PEM 私钥）: " + err.Error())
		}
		auths = append(auths, ssh.PublicKeys(s))
	default:
		if dm.signer == nil {
			return nil, errors.New("管理端 SSH 密钥未初始化")
		}
		auths = append(auths, ssh.PublicKeys(dm.signer))
	}
	cfg := &ssh.ClientConfig{
		User:    d.Username,
		Auth:    auths,
		Timeout: 15 * time.Second,
		// trust on first use: remember the host key, refuse if it changes later
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
			if d.HostKey == "" {
				d.HostKey = got
				dm.app.db.Exec(`UPDATE devices SET host_key=? WHERE id=?`, got, d.ID)
				return nil
			}
			if d.HostKey != got {
				return fmt.Errorf("主机密钥和第一次连接时不一致（%s）。如果是重装/换了机器，请在设备设置里点“重置主机密钥”", ssh.FingerprintSHA256(key))
			}
			return nil
		},
	}
	addr := net.JoinHostPort(d.Host, strconv.Itoa(d.Port))
	c, err := ssh.Dial("tcp", addr, cfg)
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("SSH 登录失败（%s）：用户名、密码或密钥不对；用管理端公钥时，请确认已把公钥加入目标机的 ~/.ssh/authorized_keys", addr)
		}
		return nil, fmt.Errorf("SSH 连接 %s 失败: %w", addr, err)
	}
	return c, nil
}

func (dm *DeviceManager) sshClient(id int64) (*ssh.Client, error) {
	dm.mu.Lock()
	if c := dm.conns[id]; c != nil {
		dm.mu.Unlock()
		return c.client, nil
	}
	dm.mu.Unlock()
	d, err := dm.get(id)
	if err != nil {
		return nil, errors.New("设备不存在")
	}
	if d.Kind != "ssh" {
		return nil, errors.New("不是 SSH 设备")
	}
	c, err := dm.dial(d)
	if err != nil {
		return nil, err
	}
	sc := &sshConn{client: c, closed: make(chan struct{})}
	dm.mu.Lock()
	if old := dm.conns[id]; old != nil { // lost a race: keep the existing one
		dm.mu.Unlock()
		c.Close()
		return old.client, nil
	}
	dm.conns[id] = sc
	dm.mu.Unlock()
	go func() { // keepalive; drop the connection when it dies so the next call redials
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		done := make(chan struct{})
		go func() { c.Wait(); close(done) }()
		for {
			select {
			case <-done:
				dm.drop(id, sc)
				return
			case <-sc.closed:
				return
			case <-t.C:
				if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
					c.Close()
					dm.drop(id, sc)
					return
				}
			}
		}
	}()
	return c, nil
}

func (dm *DeviceManager) drop(id int64, sc *sshConn) {
	dm.mu.Lock()
	if dm.conns[id] == sc {
		delete(dm.conns, id)
	}
	dm.mu.Unlock()
}

// reset closes connections and cached clients after a device was edited or deleted.
func (dm *DeviceManager) reset(id int64) {
	dm.mu.Lock()
	sc := dm.conns[id]
	delete(dm.conns, id)
	delete(dm.clients, id)
	delete(dm.status, id)
	dm.mu.Unlock()
	if sc != nil {
		select {
		case <-sc.closed:
		default:
			close(sc.closed)
		}
		sc.client.Close()
	}
}

// client returns an Ollama API client for the device (local HTTP, or HTTP over the SSH tunnel).
func (dm *DeviceManager) client(id int64) (*OllamaClient, error) {
	dm.mu.Lock()
	if c := dm.clients[id]; c != nil {
		dm.mu.Unlock()
		return c, nil
	}
	dm.mu.Unlock()
	d, err := dm.get(id)
	if err != nil {
		return nil, errors.New("设备不存在")
	}
	var c *OllamaClient
	if d.Kind == "local" {
		c = dm.app.ollama
	} else {
		port := d.OllamaPort
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				sc, err := dm.sshClient(id)
				if err != nil {
					return nil, err
				}
				type res struct {
					c   net.Conn
					err error
				}
				ch := make(chan res, 1)
				go func() { cc, err := sc.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); ch <- res{cc, err} }()
				select {
				case r := <-ch:
					if r.err != nil {
						return nil, fmt.Errorf("远程 Ollama 未运行（127.0.0.1:%d）: %w", port, r.err)
					}
					return r.c, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     60 * time.Second,
		}
		c = &OllamaClient{base: "http://127.0.0.1:" + strconv.Itoa(port), tr: tr, label: d.Name}
	}
	dm.mu.Lock()
	dm.clients[id] = c
	dm.mu.Unlock()
	return c, nil
}

// exec runs a shell script on the device (root via sudo -n when the SSH user isn't root) and streams output lines.
func (dm *DeviceManager) exec(ctx context.Context, id int64, script string, onLine func(string)) error {
	d, err := dm.get(id)
	if err != nil {
		return errors.New("设备不存在")
	}
	if d.Kind == "local" {
		cmd := exec.CommandContext(ctx, "bash", "-s")
		cmd.Stdin = strings.NewReader(script)
		return streamCmd(cmd, onLine)
	}
	c, err := dm.sshClient(id)
	if err != nil {
		return err
	}
	s, err := c.NewSession()
	if err != nil {
		dm.reset(id)
		return err
	}
	defer s.Close()
	shell := "bash -s"
	if d.Username != "root" {
		shell = "sudo -n bash -s"
	}
	s.Stdin = strings.NewReader(script)
	pr, pw := io.Pipe()
	s.Stdout, s.Stderr = pw, pw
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
	go func() {
		<-ctx.Done()
		s.Signal(ssh.SIGTERM)
		s.Close()
	}()
	err = s.Run(shell)
	pw.Close()
	<-done
	if err != nil && d.Username != "root" && strings.Contains(err.Error(), "exit status 1") {
		return fmt.Errorf("%w（非 root 用户需要免密 sudo）", err)
	}
	return err
}

// upload writes r to path on the device (atomic rename, mode 755).
func (dm *DeviceManager) upload(ctx context.Context, id int64, path string, r io.Reader) error {
	d, err := dm.get(id)
	if err != nil {
		return err
	}
	c, err := dm.sshClient(id)
	if err != nil {
		return err
	}
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	go func() { <-ctx.Done(); s.Close() }()
	s.Stdin = r
	var out bytes.Buffer
	s.Stdout, s.Stderr = &out, &out
	q := shellQuote(path)
	cmd := "mkdir -p \"$(dirname " + q + ")\" && cat > " + q + ".new && chmod 755 " + q + ".new && mv -f " + q + ".new " + q
	if d.Username != "root" {
		cmd = "sudo -n sh -c " + shellQuote(cmd)
	}
	if err := s.Run(cmd); err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func streamCmd(cmd *exec.Cmd, onLine func(string)) error {
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(pr)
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
	return err
}

// ---------- status polling ----------

func (dm *DeviceManager) getStatus(id int64) *DeviceStatus {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	s := dm.status[id]
	if s == nil {
		return &DeviceStatus{Models: []string{}}
	}
	cp := *s
	if p := dm.inflight[id]; p != nil {
		cp.Inflight = atomic.LoadInt64(p)
	}
	return &cp
}

func (dm *DeviceManager) inflightPtr(id int64) *int64 {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	p := dm.inflight[id]
	if p == nil {
		p = new(int64)
		dm.inflight[id] = p
	}
	return p
}

func (dm *DeviceManager) refresh(ctx context.Context, d *Device, withInfo bool) *DeviceStatus {
	st := &DeviceStatus{Models: []string{}, CheckedAt: time.Now().Unix()}
	prev := dm.getStatus(d.ID)
	st.Info = prev.Info
	c, err := dm.client(d.ID)
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		st.Version, err = c.version(cctx)
		if err == nil {
			var tags struct {
				Models []map[string]any `json:"models"`
			}
			if err = c.do(cctx, "GET", "/api/tags", nil, &tags); err == nil {
				st.Online = true
				for _, m := range tags.Models {
					n, _ := m["name"].(string)
					st.Models = append(st.Models, n)
				}
				st.Tags = tags.Models
				sort.Strings(st.Models)
				var ps struct {
					Models []any `json:"models"`
				}
				c.do(cctx, "GET", "/api/ps", nil, &ps)
				st.Running = len(ps.Models)
			}
		}
		cancel()
	}
	if err != nil {
		st.Error = err.Error()
	}
	if withInfo {
		if info := dm.probe(ctx, d); info != nil {
			st.Info = info
		}
	}
	dm.mu.Lock()
	dm.status[d.ID] = st
	dm.mu.Unlock()
	return st
}

const probeScript = `
cpus=$(nproc 2>/dev/null || echo 1)
read l1 _ < /proc/loadavg
read _ u1 n1 s1 i1 w1 _ < /proc/stat; sleep 0.5; read _ u2 n2 s2 i2 w2 _ < /proc/stat
echo "cpus $cpus"; echo "load1 $l1"
echo "cpu $(( ( (u2+n2+s2)-(u1+n1+s1) ) * 1000 / ( (u2+n2+s2+i2+w2)-(u1+n1+s1+i1+w1) + 1 ) ))"
awk '/MemTotal/{t=$2}/MemAvailable/{a=$2}END{print "mem",t*1024,(t-a)*1024}' /proc/meminfo
df -PB1 / | awk 'NR==2{print "disk",$2,$3}'
. /etc/os-release 2>/dev/null; echo "os ${PRETTY_NAME:-linux}"
[ -d /run/systemd/system ] && echo "systemd 1" || echo "systemd 0"
command -v ollama >/dev/null 2>&1 && echo "ollama 1" || echo "ollama 0"
command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi --query-gpu=name,utilization.gpu,memory.used,memory.total,temperature.gpu --format=csv,noheader,nounits | sed 's/^/gpu /'
true
`

func (dm *DeviceManager) probe(ctx context.Context, d *Device) *RemoteInfo {
	if d.Kind == "local" {
		info := &RemoteInfo{Ollama: findOllamaBin() != "", OS: osPretty()}
		_, err := os.Stat("/run/systemd/system")
		info.Systemd = err == nil
		dm.app.metrics.mu.Lock()
		if n := len(dm.app.metrics.samples); n > 0 {
			s := dm.app.metrics.samples[n-1]
			info.CPUs, info.CPU, info.Load1, info.MemTotal, info.MemUsed, info.GPUs = int(s.CPUs), s.CPU, s.Load1, s.MemTotal, s.MemUsed, s.GPUs
		}
		dm.app.metrics.mu.Unlock()
		for _, du := range dm.app.diskUsages() {
			info.DiskTot, info.DiskUsed = du.Total, du.Used
			break
		}
		return info
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	info := &RemoteInfo{}
	err := dm.exec(cctx, d.ID, probeScript, func(l string) {
		f := strings.Fields(l)
		if len(f) < 2 {
			return
		}
		switch f[0] {
		case "cpus":
			info.CPUs, _ = strconv.Atoi(f[1])
		case "load1":
			info.Load1 = atof(f[1])
		case "cpu":
			info.CPU = atof(f[1]) / 10
		case "mem":
			if len(f) >= 3 {
				info.MemTotal, info.MemUsed = atof(f[1]), atof(f[2])
			}
		case "disk":
			if len(f) >= 3 {
				info.DiskTot, info.DiskUsed = atof(f[1]), atof(f[2])
			}
		case "os":
			info.OS = strings.TrimSpace(strings.TrimPrefix(l, "os "))
		case "systemd":
			info.Systemd = f[1] == "1"
		case "ollama":
			info.Ollama = f[1] == "1"
		case "gpu":
			p := strings.Split(strings.TrimPrefix(l, "gpu "), ",")
			if len(p) >= 5 {
				info.GPUs = append(info.GPUs, GPUSample{Name: strings.TrimSpace(p[0]), Util: atof(p[1]), MemUsed: atof(p[2]), MemTot: atof(p[3]), Temp: atof(p[4])})
			}
		}
	})
	if err != nil && info.CPUs == 0 {
		return nil
	}
	return info
}

func (dm *DeviceManager) loop(ctx context.Context) {
	tick := 0
	for {
		devs, _ := dm.list()
		var wg sync.WaitGroup
		for _, d := range devs {
			if !d.Enabled {
				continue
			}
			wg.Add(1)
			go func(d *Device) {
				defer wg.Done()
				dm.refresh(ctx, d, tick%4 == 0 || d.Kind == "local")
			}(d)
		}
		wg.Wait()
		tick++
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

// ---------- remote Ollama install / service ----------

func ollamaSetupScript(port int, action string) string {
	p := strconv.Itoa(port)
	start := `
if [ -d /run/systemd/system ] && systemctl cat ollama.service >/dev/null 2>&1; then
  systemctl daemon-reload; systemctl enable ollama >/dev/null 2>&1 || true
  if [ "` + p + `" != "11434" ]; then
    mkdir -p /etc/systemd/system/ollama.service.d
    printf '[Service]\nEnvironment="OLLAMA_HOST=127.0.0.1:` + p + `"\n' > /etc/systemd/system/ollama.service.d/ollamadeck-port.conf
    systemctl daemon-reload
  fi
  systemctl restart ollama && echo ">>> 已通过 systemd 启动 Ollama"
else
  pkill -f "ollama serve" 2>/dev/null || true; sleep 1
  OLLAMA_HOST=127.0.0.1:` + p + ` nohup ollama serve >> /var/log/ollama.log 2>&1 < /dev/null &
  echo ">>> 没有 systemd（容器 / Vast.ai），已用 nohup 启动 ollama serve，日志 /var/log/ollama.log"
  if [ -f /root/onstart.sh ] && ! grep -q "ollama serve" /root/onstart.sh; then
    echo "OLLAMA_HOST=127.0.0.1:` + p + ` nohup ollama serve >> /var/log/ollama.log 2>&1 &" >> /root/onstart.sh
    echo ">>> 已加入 /root/onstart.sh，实例重启后自动启动"
  fi
fi
for i in $(seq 1 30); do curl -fs http://127.0.0.1:` + p + `/api/version >/dev/null 2>&1 && { echo ">>> Ollama 已就绪: $(curl -fs http://127.0.0.1:` + p + `/api/version)"; exit 0; }; sleep 1; done
echo ">>> Ollama 30 秒内没有就绪，请查看日志"; exit 1
`
	switch action {
	case "install":
		return `set -e
export DEBIAN_FRONTEND=noninteractive
if ! command -v curl >/dev/null 2>&1 || ! command -v zstd >/dev/null 2>&1; then
  if command -v apt-get >/dev/null 2>&1; then apt-get update -q && apt-get install -y -q curl ca-certificates zstd; fi
fi
if command -v ollama >/dev/null 2>&1; then
  echo ">>> 已安装 Ollama $(ollama --version 2>&1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | tail -1)，跳过安装"
else
  echo ">>> 运行 Ollama 官方安装脚本"
  curl -fsSL https://ollama.com/install.sh | sh
fi
set +e` + start
	case "start", "restart":
		return start
	case "stop":
		return `if [ -d /run/systemd/system ] && systemctl cat ollama.service >/dev/null 2>&1; then systemctl stop ollama; else pkill -f "ollama serve"; fi; echo ">>> 已停止"`
	case "logs":
		return `if [ -d /run/systemd/system ] && systemctl cat ollama.service >/dev/null 2>&1; then journalctl -u ollama -n 200 --no-pager; else tail -n 200 /var/log/ollama.log 2>/dev/null || echo "没有日志"; fi`
	}
	return "echo unknown action; exit 1"
}

// ---------- routing ----------

func normModel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s != "" && !strings.Contains(s, ":") {
		s += ":latest"
	}
	return s
}

type routeCand struct {
	dev   *Device
	score float64
}

// route picks devices that have the model, honouring the user's device-group order,
// then fastest measured throughput (tokens/s) divided by current load.
func (a *App) route(model string, groupOrder []int64) ([]*Device, error) {
	devs, err := a.devices.list()
	if err != nil {
		return nil, err
	}
	want := normModel(model)
	stats := a.modelStats()
	rank := map[int64]int{}
	for i, g := range groupOrder {
		rank[g] = i
	}
	var cands []routeCand
	for _, d := range devs {
		if !d.Enabled {
			continue
		}
		if len(groupOrder) > 0 {
			if d.GroupID == nil {
				continue
			}
			if _, ok := rank[*d.GroupID]; !ok {
				continue
			}
		}
		st := a.devices.getStatus(d.ID)
		if !st.Online {
			continue
		}
		has := want == ""
		for _, m := range st.Models {
			if normModel(m) == want {
				has = true
				break
			}
		}
		if !has {
			continue
		}
		tps := stats[statKey(d.ID, want)].TPS
		if tps <= 0 {
			tps = 1 // untested: still usable, ranked after measured devices
		}
		cands = append(cands, routeCand{d, tps / float64(1+st.Inflight)})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if len(groupOrder) > 0 {
			gi, gj := rank[*cands[i].dev.GroupID], rank[*cands[j].dev.GroupID]
			if gi != gj {
				return gi < gj
			}
		}
		return cands[i].score > cands[j].score
	})
	out := make([]*Device, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.dev)
	}
	return out, nil
}

// allModels merges the model lists of every enabled online device.
type ModelEntry struct {
	Name         string   `json:"name"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description,omitempty"`
	Kinds        []string `json:"kinds"`
	Icon         string   `json:"icon,omitempty"`
	Route        bool     `json:"route,omitempty"` // a model route, not a real model
	Size         float64  `json:"size"`
	Family       string   `json:"family"`
	Params       string   `json:"parameter_size"`
	Quant        string   `json:"quantization_level"`
	Capabilities []string `json:"capabilities"`
	Devices      []struct {
		ID    int64   `json:"id"`
		Name  string  `json:"name"`
		Group string  `json:"group"`
		TPS   float64 `json:"tps"`
	} `json:"devices"`
	TPS       float64        `json:"tps"` // best measured on any device
	TTFT      int64          `json:"ttft_ms"`
	OKRate    float64        `json:"ok_rate"`
	Weight    float64        `json:"weight"`
	Score     float64        `json:"score"`
	Strengths string         `json:"strengths"`
	Raw       map[string]any `json:"-"`
}

func (a *App) allModels(groupFilter []int64) []*ModelEntry {
	devs, _ := a.devices.list()
	stats := a.modelStats()
	meta := a.modelMeta()
	allow := map[int64]bool{}
	for _, g := range groupFilter {
		allow[g] = true
	}
	by := map[string]*ModelEntry{}
	for _, d := range devs {
		if !d.Enabled {
			continue
		}
		if len(groupFilter) > 0 && (d.GroupID == nil || !allow[*d.GroupID]) {
			continue
		}
		st := a.devices.getStatus(d.ID)
		for _, t := range st.Tags {
			n, _ := t["name"].(string)
			k := normModel(n)
			e := by[k]
			if e == nil {
				e = &ModelEntry{Name: n, Capabilities: []string{}, Raw: t}
				e.Size, _ = t["size"].(float64)
				if det, ok := t["details"].(map[string]any); ok {
					e.Family, _ = det["family"].(string)
					e.Params, _ = det["parameter_size"].(string)
					e.Quant, _ = det["quantization_level"].(string)
				}
				if caps, ok := t["capabilities"].([]any); ok {
					for _, c := range caps {
						if s, ok := c.(string); ok {
							e.Capabilities = append(e.Capabilities, s)
						}
					}
				}
				by[k] = e
			}
			ms := stats[statKey(d.ID, k)]
			e.Devices = append(e.Devices, struct {
				ID    int64   `json:"id"`
				Name  string  `json:"name"`
				Group string  `json:"group"`
				TPS   float64 `json:"tps"`
			}{d.ID, d.Name, d.GroupName, ms.TPS})
			if ms.TPS > e.TPS {
				e.TPS, e.TTFT, e.OKRate = ms.TPS, ms.TTFT, ms.OKRate
			}
		}
	}
	out := make([]*ModelEntry, 0, len(by))
	for k, e := range by {
		m := meta[k]
		e.Kinds = detectKinds(e.Name, e.Capabilities)
		e.Weight = 1
		if m.Weight > 0 {
			e.Weight = m.Weight
		}
		e.Strengths = m.Strengths
		if e.Strengths == "" {
			e.Strengths = guessStrengths(e.Name, e.Capabilities)
		}
		e.Score = e.TPS * e.Weight
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func guessStrengths(name string, caps []string) string {
	n := strings.ToLower(name)
	var s []string
	has := func(c string) bool {
		for _, x := range caps {
			if x == c {
				return true
			}
		}
		return false
	}
	if has("embedding") || strings.Contains(n, "embed") || strings.Contains(n, "bge") {
		return "向量检索 / 语义搜索"
	}
	if strings.Contains(n, "coder") || strings.Contains(n, "code") || strings.Contains(n, "starcoder") || strings.Contains(n, "devstral") {
		s = append(s, "编程")
	}
	if has("vision") || strings.Contains(n, "vl") || strings.Contains(n, "llava") || strings.Contains(n, "vision") {
		s = append(s, "看图 / OCR")
	}
	if has("thinking") || strings.Contains(n, "r1") || strings.Contains(n, "qwq") || strings.Contains(n, "math") {
		s = append(s, "推理 / 数学")
	}
	if has("tools") {
		s = append(s, "工具调用")
	}
	if strings.Contains(n, "qwen") || strings.Contains(n, "deepseek") || strings.Contains(n, "glm") || strings.Contains(n, "yi") {
		s = append(s, "中文")
	}
	if len(s) == 0 {
		s = append(s, "通用对话")
	}
	return strings.Join(s, "、")
}
