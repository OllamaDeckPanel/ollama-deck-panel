// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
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
	"time"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"
)

type App struct {
	cfg        *Config
	db         *sql.DB
	masterKey  []byte
	ollama     *OllamaClient
	tasks      *TaskManager
	tunnel     *TunnelManager
	quick      *QuickTunnels
	ollamaProc *OllamaProcess
	metrics    *Metrics
	limiter    *Limiter
	acl        *ACLCache
	loginFail  sync.Map // ip -> *failInfo
}

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;
CREATE TABLE IF NOT EXISTS users(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'user',
  disabled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  last_login_at INTEGER
);
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  ip TEXT,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_keys(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL DEFAULT '["inference","embed"]',
  allowed_models TEXT NOT NULL DEFAULT '[]',
  rpm_limit INTEGER NOT NULL DEFAULT 0,
  max_concurrency INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER,
  revoked_at INTEGER,
  last_used_at INTEGER,
  last_used_ip TEXT,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS ip_rules(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  scope TEXT NOT NULL,              -- global | key
  api_key_id INTEGER REFERENCES api_keys(id) ON DELETE CASCADE,
  cidr TEXT NOT NULL,
  action TEXT NOT NULL,             -- allow | deny
  entry TEXT NOT NULL DEFAULT 'all',-- tunnel | lan | all
  note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS request_logs(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  api_key_id INTEGER,
  key_name TEXT,
  client_ip TEXT,
  entry TEXT,
  method TEXT,
  path TEXT,
  model TEXT,
  status INTEGER,
  latency_ms INTEGER,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  error TEXT
);
CREATE INDEX IF NOT EXISTS idx_reqlog_ts ON request_logs(ts);
CREATE TABLE IF NOT EXISTS usage_daily(
  date TEXT NOT NULL,
  api_key_id INTEGER NOT NULL,
  model TEXT NOT NULL,
  requests INTEGER NOT NULL DEFAULT 0,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(date, api_key_id, model)
);
CREATE TABLE IF NOT EXISTS audit_logs(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  user_id INTEGER,
  username TEXT,
  ip TEXT,
  action TEXT NOT NULL,
  target TEXT,
  detail TEXT
);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_logs(ts);
CREATE TABLE IF NOT EXISTS settings(
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`

func NewApp(cfg *Config) (*App, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(cfg.DataDir, "data.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	// v0.3 columns (ALTER fails harmlessly when the column already exists)
	for _, q := range []string{
		`ALTER TABLE users ADD COLUMN system_prompt TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE users ADD COLUMN allowed_models TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE api_keys ADD COLUMN system_prompt TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, fmt.Errorf("migrate: %w", err)
		}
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
	app.quick = &QuickTunnels{app: app, tunnels: map[string]*quickTunnel{}}
	app.ollamaProc = &OllamaProcess{app: app}
	app.metrics = &Metrics{}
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
	h := argon2.IDKey([]byte(pw), salt, 2, 64*1024, 2, 32)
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
	got := argon2.IDKey([]byte(pw), salt, 2, 64*1024, 2, 32)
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
	_, err := a.db.Exec(`INSERT INTO audit_logs(ts,user_id,username,ip,action,target,detail) VALUES(?,?,?,?,?,?,?)`,
		time.Now().Unix(), uid, uname, ip, action, target, d)
	if err != nil {
		log.Printf("audit: %v", err)
	}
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
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
