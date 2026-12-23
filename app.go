// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/argon2"
)

type App struct {
	cfg        *Config
	db         *DB
	masterKey  []byte
	ollama     *OllamaClient
	tasks      *TaskManager
	tunnel     *TunnelManager
	quick      *QuickTunnels
	ollamaProc *OllamaProcess
	metrics    *Metrics
	devices    *DeviceManager
	edge       edgeState
	tgate      tunnelGate
	aliases    aliasSet
	cool       coolMap
	direct     *DirectServer
	limiter    *Limiter
	acl        *ACLCache
	loginFail  sync.Map // failKey -> *failInfo
	failSeen   atomic.Int64
	auditMu    sync.Mutex
	auditLast  string

	siteCache siteCache
}

func NewApp(cfg *Config) (*App, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, err
	}
	db, err := openDB(cfg.DatabaseURL, filepath.Join(cfg.DataDir, "data.db"))
	if err != nil {
		return nil, err
	}
	if err := db.migrate(); err != nil {
		return nil, err
	}
	mk, err := loadOrCreateKey(filepath.Join(cfg.DataDir, "master.key"))
	if err != nil {
		return nil, err
	}
	app := &App{cfg: cfg, db: db, masterKey: mk}
	app.ollama = &OllamaClient{base: cfg.OllamaURL}
	app.tasks = NewTaskManager()
	app.limiter = NewLimiter()
	app.acl = &ACLCache{app: app}
	app.tunnel = &TunnelManager{app: app}
	app.direct = &DirectServer{app: app}
	app.quick = &QuickTunnels{app: app, tunnels: map[string]*quickTunnel{}}
	app.ollamaProc = &OllamaProcess{app: app}
	app.metrics = &Metrics{}
	app.devices = newDeviceManager(app)
	app.edge = edgeState{pushed: map[int64]string{}, pushedAt: map[int64]time.Time{}, binOK: map[int64]string{}}
	if err := app.devices.loadKey(); err != nil {
		return nil, fmt.Errorf("SSH 密钥: %w", err)
	}
	app.devices.localID()
	return app, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		k, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err == nil && len(k) == 32 {
			return k, nil
		}
		return nil, errors.New("master.key 格式错误")
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(k)), 0o600); err != nil {
		return nil, err
	}
	return k, nil
}

// ---------- crypto helpers ----------

func (a *App) encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, _ := aes.NewCipher(a.masterKey)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	out := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(out), nil
}

func (a *App) decrypt(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	block, _ := aes.NewCipher(a.masterKey)
	gcm, _ := cipher.NewGCM(block)
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("密文太短")
	}
	p, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	return string(p), err
}

func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func randString(n int) string {
	var sb strings.Builder
	max := big.NewInt(int64(len(base62)))
	for i := 0; i < n; i++ {
		v, _ := rand.Int(rand.Reader, max)
		sb.WriteByte(base62[v.Int64()])
	}
	return sb.String()
}

func hashPassword(pw string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	pwSlots <- struct{}{}
	h := argon2.IDKey([]byte(pw), salt, 2, 64*1024, 2, 32)
	<-pwSlots
	return fmt.Sprintf("argon2id$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(h))
}

func checkPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[1])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return false
	}
	pwSlots <- struct{}{}
	got := argon2.IDKey([]byte(pw), salt, 2, 64*1024, 2, 32)
	<-pwSlots
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ---------- settings ----------

func (a *App) getSetting(key string) string {
	var v string
	_ = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v
}

func (a *App) setSetting(key, value string) error {
	_, err := a.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	a.invalidateSites()
	return err
}

func (a *App) getSettingJSON(key string, v any) bool {
	s := a.getSetting(key)
	if s == "" {
		return false
	}
	return json.Unmarshal([]byte(s), v) == nil
}

func (a *App) setSettingJSON(key string, v any) error {
	b, _ := json.Marshal(v)
	return a.setSetting(key, string(b))
}

// ---------- setup / users ----------

func (a *App) userCount() int {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n
}

func (a *App) setupCodePath() string { return filepath.Join(a.cfg.DataDir, "setup-code") }

func (a *App) ensureSetupCode() error {
	if a.userCount() > 0 {
		os.Remove(a.setupCodePath())
		return nil
	}
	if b, err := os.ReadFile(a.setupCodePath()); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		log.Printf("首次初始化码: %s", strings.TrimSpace(string(b)))
		return nil
	}
	code := randString(10)
	if err := os.WriteFile(a.setupCodePath(), []byte(code+"\n"), 0o600); err != nil {
		return err
	}
	log.Printf("首次初始化码: %s", code)
	return nil
}

func (a *App) checkSetupCode(code string) bool {
	b, err := os.ReadFile(a.setupCodePath())
	if err != nil {
		return false
	}
	want := strings.TrimSpace(string(b))
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(strings.TrimSpace(code))) == 1
}

func (a *App) setPassword(username, pw string) error {
	if len(pw) < 8 {
		return errors.New("密码至少 8 位")
	}
	res, err := a.db.Exec(`UPDATE users SET password_hash=? WHERE username=?`, hashPassword(pw), username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("用户不存在")
	}
	var id int64
	a.db.QueryRow(`SELECT id FROM users WHERE username=?`, username).Scan(&id)
	a.db.Exec(`DELETE FROM sessions WHERE user_id=?`, id)
	return nil
}

func (a *App) resetGlobalRules() (int64, error) {
	res, err := a.db.Exec(`DELETE FROM ip_rules WHERE scope='global'`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (a *App) audit(u *User, ip, action, target string, detail any) {
	var uid any
	var uname string
	if u != nil {
		uid, uname = u.ID, u.Username
	}
	d := ""
	if detail != nil {
		b, _ := json.Marshal(detail)
		d = string(b)
	}
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	if a.auditLast == "" {
		a.db.QueryRow(`SELECT hash FROM audit_logs WHERE hash<>'' ORDER BY id DESC LIMIT 1`).Scan(&a.auditLast)
	}
	ts := time.Now().Unix()
	var uidN int64
	if u != nil {
		uidN = u.ID
	}
	h := auditHash(a.auditLast, ts, uidN, uname, ip, action, target, d)
	_, err := a.db.Exec(`INSERT INTO audit_logs(ts,user_id,username,ip,action,target,detail,prev_hash,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		ts, uid, uname, ip, action, target, d, a.auditLast, h)
	if err != nil {
		log.Printf("audit: %v", err)
		return
	}
	a.auditLast = h
}

// backgroundLoop prunes old logs and expired sessions.
func (a *App) backgroundLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		days := 30
		var d int
		if _, err := fmt.Sscan(a.getSetting("log_retention_days"), &d); err == nil && d > 0 {
			days = d
		}
		cut := time.Now().AddDate(0, 0, -days).Unix()
		a.db.Exec(`DELETE FROM request_logs WHERE ts<?`, cut)
		a.db.Exec(`DELETE FROM audit_logs WHERE ts<?`, time.Now().AddDate(0, 0, -180).Unix())
		a.db.Exec(`DELETE FROM sessions WHERE expires_at<?`, time.Now().Unix())
		a.pruneTermLogs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
