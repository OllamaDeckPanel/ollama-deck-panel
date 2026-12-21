// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// SSH hardening wizard: switch a device to key-only SSH login (optionally on a new port)
// without locking anyone out.
//
//  1. prepare: generate an ed25519 key pair; the admin downloads the private key.
//  2. stage 1 on the device: add the public key, open the new port in ufw/firewalld, write a managed
//     block at the top of sshd_config that listens on BOTH the old and the new port, `sshd -t`,
//     reload, and start a timer that restores the old config after 3 minutes unless confirmed.
//  3. the panel logs in with the new key on the new port; only then it confirms stage 1.
//  4. stage 2: password login off, root only by key, old port closed; again with a rollback timer
//     that the panel cancels after a second successful key login.
//  5. the device record switches to the new key and port.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	sshdConfig     = "/etc/ssh/sshd_config"
	odkBlockBegin  = "# BEGIN OllamaDeck (managed, see 设备 → SSH 加固)"
	odkBlockEnd    = "# END OllamaDeck"
	odkPortComment = "#odk# "
	rollbackSec    = 180
)

type hardenArgs struct {
	Stage       int    `json:"stage"` // 1 | 2 | 0 (confirm) | -1 (rollback now)
	Token       string `json:"token"`
	User        string `json:"user"`
	PubKey      string `json:"pubkey"`
	OldPort     int    `json:"old_port"`
	NewPort     int    `json:"new_port"`
	NoPassword  bool   `json:"no_password"`
	RootKeyOnly bool   `json:"root_key_only"`
}

var reToken = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)

func confirmPath(tok string) string { return "/run/ollamadeck-ssh-" + tok + ".ok" }
func backupPath(tok string) string  { return sshdConfig + ".ollamadeck-" + tok }

// ---------- device side (root) ----------

func sysopSSHHarden(raw json.RawMessage) (any, error) {
	var h hardenArgs
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, err
	}
	if !reToken.MatchString(h.Token) {
		return nil, errors.New("token 错误")
	}
	switch h.Stage {
	case 0:
		return map[string]any{"ok": true}, os.WriteFile(confirmPath(h.Token), []byte("ok"), 0o600)
	case -1:
		return map[string]any{"ok": true}, restoreSSHD(h.Token)
	case 1, 2:
	default:
		return nil, errors.New("stage 错误")
	}
	if h.NewPort < 1 || h.NewPort > 65535 || h.OldPort < 1 || h.OldPort > 65535 {
		return nil, errors.New("端口错误")
	}
	log := []string{}
	if h.Stage == 1 {
		if err := addAuthorizedKey(h.User, h.PubKey); err != nil {
			return nil, err
		}
		log = append(log, "已把新公钥加入 "+h.User+" 的 authorized_keys")
		if h.NewPort != h.OldPort {
			log = append(log, openFirewall(h.NewPort)...)
		}
	}
	orig, err := os.ReadFile(sshdConfig)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(backupPath(h.Token), orig, 0o600); err != nil {
		return nil, err
	}
	block := []string{odkBlockBegin}
	if h.Stage == 1 {
		block = append(block, "Port "+strconv.Itoa(h.OldPort))
		if h.NewPort != h.OldPort {
			block = append(block, "Port "+strconv.Itoa(h.NewPort))
		}
		block = append(block, "PubkeyAuthentication yes")
	} else {
		block = append(block, "Port "+strconv.Itoa(h.NewPort), "PubkeyAuthentication yes")
		if h.NoPassword {
			block = append(block, "PasswordAuthentication no", "KbdInteractiveAuthentication no")
		}
		if h.RootKeyOnly {
			block = append(block, "PermitRootLogin prohibit-password")
		}
	}
	block = append(block, odkBlockEnd)
	if err := os.WriteFile(sshdConfig, []byte(rewriteSSHD(string(orig), block)), 0o600); err != nil {
		return nil, err
	}
	if out, err := exec.Command(sshdBin(), "-t").CombinedOutput(); err != nil {
		os.WriteFile(sshdConfig, orig, 0o600)
		return nil, fmt.Errorf("sshd 配置检查失败，已还原: %s", strings.TrimSpace(string(out)))
	}
	if err := reloadSSHD(); err != nil {
		os.WriteFile(sshdConfig, orig, 0o600)
		reloadSSHD()
		return nil, fmt.Errorf("重载 sshd 失败，已还原: %w", err)
	}
	log = append(log, "sshd 配置已生效")
	// rollback timer, detached from this process
	os.Remove(confirmPath(h.Token))
	script := fmt.Sprintf(`sleep %d; if [ ! -f %s ]; then cp -f %s %s && (%s); echo rolled back > %s.rolledback; fi`,
		rollbackSec, confirmPath(h.Token), backupPath(h.Token), sshdConfig, reloadShell(), confirmPath(h.Token))
	cmd := exec.Command("setsid", "sh", "-c", script)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法启动自动回滚计时器: %w", err)
	}
	cmd.Process.Release()
	log = append(log, fmt.Sprintf("已启动 %d 秒自动回滚保护", rollbackSec))
	return map[string]any{"ok": true, "log": log}, nil
}

// rewriteSSHD puts the managed block first (sshd uses the first value it sees) and comments out
// other Port lines so only the managed ports are listened on.
func rewriteSSHD(orig string, block []string) string {
	var keep []string
	in := false
	for _, l := range strings.Split(orig, "\n") {
		t := strings.TrimSpace(l)
		if t == odkBlockBegin || strings.HasPrefix(t, "# BEGIN OllamaDeck") {
			in = true
			continue
		}
		if in {
			if t == odkBlockEnd {
				in = false
			}
			continue
		}
		f := strings.Fields(t)
		if len(f) > 0 && strings.EqualFold(f[0], "port") {
			l = odkPortComment + l
		}
		keep = append(keep, l)
	}
	return strings.Join(block, "\n") + "\n" + strings.Join(keep, "\n")
}

func restoreSSHD(tok string) error {
	b, err := os.ReadFile(backupPath(tok))
	if err != nil {
		return err
	}
	if err := os.WriteFile(sshdConfig, b, 0o600); err != nil {
		return err
	}
	os.WriteFile(confirmPath(tok), []byte("rolled back"), 0o600)
	return reloadSSHD()
}

func sshdBin() string {
	for _, p := range []string{"/usr/sbin/sshd", "/usr/local/sbin/sshd"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "sshd"
}

// reloadShell covers systemd (Ubuntu 24.04 socket activation, ssh or sshd service) and containers without systemd.
func reloadShell() string {
	return `if systemctl is-active --quiet ssh.socket 2>/dev/null; then systemctl daemon-reload; systemctl restart ssh.socket; systemctl restart ssh 2>/dev/null; ` +
		`elif systemctl is-active --quiet ssh 2>/dev/null; then systemctl reload ssh; ` +
		`elif systemctl is-active --quiet sshd 2>/dev/null; then systemctl reload sshd; ` +
		`elif [ -f /run/sshd.pid ]; then kill -HUP "$(cat /run/sshd.pid)"; ` +
		`else pkill -HUP -x sshd || service ssh reload; fi`
}

func reloadSSHD() error {
	out, err := exec.Command("sh", "-c", reloadShell()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	time.Sleep(time.Second)
	return nil
}

func addAuthorizedKey(username, pub string) error {
	pub = strings.TrimSpace(pub)
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub)); err != nil {
		return errors.New("公钥格式错误")
	}
	u, err := user.Lookup(username)
	if err != nil {
		return fmt.Errorf("用户 %s 不存在", username)
	}
	dir := filepath.Join(u.HomeDir, ".ssh")
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	os.MkdirAll(dir, 0o700)
	os.Chown(dir, uid, gid)
	p := filepath.Join(dir, "authorized_keys")
	cur, _ := os.ReadFile(p)
	if bytes.Contains(cur, []byte(strings.Fields(pub)[1])) {
		return nil
	}
	if len(cur) > 0 && !bytes.HasSuffix(cur, []byte("\n")) {
		cur = append(cur, '\n')
	}
	if err := os.WriteFile(p, append(cur, []byte(pub+"\n")...), 0o600); err != nil {
		return err
	}
	return os.Chown(p, uid, gid)
}

func openFirewall(port int) []string {
	var log []string
	ps := strconv.Itoa(port)
	if out, err := exec.Command("ufw", "status").Output(); err == nil && strings.Contains(string(out), "Status: active") {
		if exec.Command("ufw", "allow", ps+"/tcp").Run() == nil {
			log = append(log, "ufw 已放行 "+ps+"/tcp")
		}
	}
	if exec.Command("firewall-cmd", "--state").Run() == nil {
		exec.Command("firewall-cmd", "--permanent", "--add-port="+ps+"/tcp").Run()
		exec.Command("firewall-cmd", "--reload").Run()
		log = append(log, "firewalld 已放行 "+ps+"/tcp")
	}
	if _, err := exec.LookPath("semanage"); err == nil {
		exec.Command("semanage", "port", "-a", "-t", "ssh_port_t", "-p", "tcp", ps).Run()
	}
	log = append(log, "如果服务器在云厂商安全组后面，还要在控制台放行 TCP "+ps)
	return log
}

// ---------- manager side ----------

type hardenJob struct {
	dev     int64
	priv    ed25519.PrivateKey
	privPEM string
	pub     string
	exp     time.Time
}

var hardenJobs = struct {
	sync.Mutex
	m map[string]*hardenJob
}{m: map[string]*hardenJob{}}

func (a *App) hSSHHardenPrepare(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sp, _ := ssh.NewPublicKey(pub)
	comment := "ollamadeck-" + strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9-]`).ReplaceAllString(d.Name, "-")) + "-" + time.Now().Format("20060102")
	blk, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tok := randString(20)
	j := &hardenJob{dev: id, priv: priv, privPEM: string(pem.EncodeToMemory(blk)),
		pub: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment, exp: time.Now().Add(30 * time.Minute)}
	hardenJobs.Lock()
	for k, v := range hardenJobs.m {
		if time.Now().After(v.exp) {
			delete(hardenJobs.m, k)
		}
	}
	hardenJobs.m[tok] = j
	hardenJobs.Unlock()
	host := d.Host
	if d.Kind == "local" {
		host = ""
	}
	cur := a.sshdState(r.Context(), id)
	a.audit(currentUser(r), panelIP(r), "ssh_harden_prepare", d.Name, nil)
	writeJSON(w, 200, map[string]any{"token": tok, "private_key": j.privPEM, "public_key": j.pub, "file_name": comment,
		"host": host, "user": d.Username, "port": d.Port, "kind": d.Kind, "vast": d.VastID > 0, "sshd": cur})
}

// sshdState reads the effective sshd settings through the inspection sysop.
func (a *App) sshdState(ctx context.Context, dev int64) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if f, err := a.inspectFacts(ctx, dev); err == nil {
		return f.SSHD
	}
	return nil
}

func sshTry(host string, port int, user string, key ed25519.PrivateKey, hostKey string) error {
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return err
	}
	cfg := &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout: 10 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if hostKey != "" && strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) != hostKey {
				return errors.New("主机指纹和之前记录的不一致")
			}
			return nil
		}}
	c, err := ssh.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	out, err := s.Output("echo odk-ok")
	if err != nil || !strings.Contains(string(out), "odk-ok") {
		return fmt.Errorf("登录成功但执行命令失败: %v", err)
	}
	return nil
}

// hSSHHardenApply runs the whole flow and streams nothing: it returns the step log.
func (a *App) hSSHHardenApply(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Token      string `json:"token"`
		User       string `json:"user"`
		NewPort    int    `json:"new_port"`
		NoPassword bool   `json:"no_password"`
		RootKey    bool   `json:"root_key_only"`
		Downloaded bool   `json:"downloaded"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	hardenJobs.Lock()
	j := hardenJobs.m[in.Token]
	hardenJobs.Unlock()
	if j == nil || j.dev != id || time.Now().After(j.exp) {
		writeErr(w, 400, "密钥已过期，请重新开始")
		return
	}
	if !in.Downloaded {
		writeErr(w, 400, "请先下载并保存私钥")
		return
	}
	d, err := a.devices.get(id)
	if err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	if in.User == "" {
		in.User = d.Username
	}
	if !regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`).MatchString(in.User) {
		writeErr(w, 400, "用户名格式错误")
		return
	}
	oldPort := d.Port
	if d.Kind == "local" {
		oldPort = 22
		if st := a.sshdState(r.Context(), id); st != nil {
			if p, err := strconv.Atoi(st["port"]); err == nil {
				oldPort = p
			}
		}
	}
	if in.NewPort == 0 {
		in.NewPort = oldPort
	}
	if in.NewPort != oldPort && d.VastID > 0 {
		writeErr(w, 400, "Vast.ai 实例的 SSH 端口由平台映射，不能修改端口（可以只开启密钥登录）")
		return
	}
	if in.NewPort != oldPort && (in.NewPort < 1024 || in.NewPort > 65535) && in.NewPort != 22 {
		writeErr(w, 400, "新端口请用 1024–65535 之间的数字")
		return
	}
	host := d.Host
	if d.Kind == "local" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Minute)
	defer cancel()
	var steps []string
	fail := func(msg string) {
		a.audit(currentUser(r), panelIP(r), "ssh_harden_fail", d.Name, append(steps, msg))
		writeJSON(w, 200, map[string]any{"ok": false, "steps": steps, "error": msg})
	}
	tok := in.Token
	call := func(stage int) error {
		args := hardenArgs{Stage: stage, Token: tok, User: in.User, PubKey: j.pub, OldPort: oldPort, NewPort: in.NewPort, NoPassword: in.NoPassword, RootKeyOnly: in.RootKey}
		raw, _ := json.Marshal(args)
		var res struct {
			Log []string `json:"log"`
		}
		if err := a.sysopJSON(ctx, id, "ssh.harden", fsArgs{Data: raw}, &res); err != nil {
			return err
		}
		steps = append(steps, res.Log...)
		return nil
	}
	if err := call(1); err != nil {
		fail("第一步失败（没有做任何改动或已自动还原）: " + err.Error())
		return
	}
	// verify with the new key on the new port (retry a few times: reloads take a moment)
	var verr error
	for i := 0; i < 5; i++ {
		if verr = sshTry(host, in.NewPort, in.User, j.priv, d.HostKey); verr == nil {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if verr != nil {
		a.devices.reset(id)
		rb := call(-1)
		msg := "用新密钥登录新端口失败: " + verr.Error()
		if rb == nil {
			msg += "。已立即还原 SSH 配置（新公钥留在 authorized_keys 里，不影响原来的登录方式）"
		} else {
			msg += fmt.Sprintf("。立即还原失败（%v），%d 秒后会自动还原", rb, rollbackSec)
		}
		if in.NewPort != oldPort {
			msg += "。最常见的原因是云厂商安全组没有放行新端口"
		}
		fail(msg)
		return
	}
	steps = append(steps, fmt.Sprintf("✓ 已用新密钥登录 %s@%s:%d", in.User, host, in.NewPort))
	if err := call(0); err != nil {
		fail("确认第一步失败（3 分钟后会自动还原）: " + err.Error())
		return
	}
	// switch the device record to the new key and port before stage 2 closes the old way in
	if d.Kind == "ssh" {
		enc, _ := a.encrypt(j.privPEM)
		a.db.Exec(`UPDATE devices SET port=?, username=?, auth='private_key', secret_enc=? WHERE id=?`, in.NewPort, in.User, enc, id)
		a.devices.reset(id)
		steps = append(steps, "设备连接已切换为新密钥和新端口")
	}
	if in.NoPassword || in.RootKey || in.NewPort != oldPort {
		tok = randString(20) // a separate backup / confirm file for stage 2
		if err := call(2); err != nil {
			fail("第二步（关闭密码登录 / 旧端口）失败，已还原到第一步的状态: " + err.Error())
			return
		}
		verr = nil
		for i := 0; i < 5; i++ {
			if verr = sshTry(host, in.NewPort, in.User, j.priv, d.HostKey); verr == nil {
				break
			}
			time.Sleep(3 * time.Second)
		}
		if verr != nil {
			call(-1)
			fail("第二步后用新密钥登录失败，已还原: " + verr.Error())
			return
		}
		call(0)
		steps = append(steps, "✓ 第二步生效后再次登录成功")
	}
	a.db.Exec(`UPDATE devices SET ssh_hardened=1 WHERE id=?`, id)
	hardenJobs.Lock()
	delete(hardenJobs.m, in.Token)
	hardenJobs.Unlock()
	a.audit(currentUser(r), panelIP(r), "ssh_harden", d.Name, map[string]any{"port": in.NewPort, "no_password": in.NoPassword, "user": in.User})
	writeJSON(w, 200, map[string]any{"ok": true, "steps": steps, "port": in.NewPort, "user": in.User})
}
