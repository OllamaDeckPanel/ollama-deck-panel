// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// DB wraps database/sql so the same queries (written with ? placeholders) run on
// SQLite (single machine / containers) and PostgreSQL (manager installs).
type DB struct {
	*sql.DB
	pg bool
}

type Tx struct {
	*sql.Tx
	pg bool
}

// rebind turns ? placeholders into $1, $2 … for PostgreSQL (no ? appears inside our string literals).
func rebind(pg bool, q string) string {
	if !pg || !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (d *DB) Exec(q string, args ...any) (sql.Result, error) {
	return d.DB.Exec(rebind(d.pg, q), args...)
}
func (d *DB) Query(q string, args ...any) (*sql.Rows, error) {
	return d.DB.Query(rebind(d.pg, q), args...)
}
func (d *DB) QueryRow(q string, args ...any) *sql.Row {
	return d.DB.QueryRow(rebind(d.pg, q), args...)
}
func (d *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, rebind(d.pg, q), args...)
}
func (d *DB) Begin() (*Tx, error) {
	t, err := d.DB.Begin()
	if err != nil {
		return nil, err
	}
	return &Tx{t, d.pg}, nil
}

// Insert runs an INSERT and returns the new row id (RETURNING id on PostgreSQL).
func (d *DB) Insert(q string, args ...any) (int64, error) {
	if d.pg {
		var id int64
		err := d.DB.QueryRow(rebind(true, q)+" RETURNING id", args...).Scan(&id)
		return id, err
	}
	res, err := d.DB.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (t *Tx) Exec(q string, args ...any) (sql.Result, error) {
	return t.Tx.Exec(rebind(t.pg, q), args...)
}
func (t *Tx) QueryRow(q string, args ...any) *sql.Row {
	return t.Tx.QueryRow(rebind(t.pg, q), args...)
}
func (t *Tx) Insert(q string, args ...any) (int64, error) {
	if t.pg {
		var id int64
		err := t.Tx.QueryRow(rebind(true, q)+" RETURNING id", args...).Scan(&id)
		return id, err
	}
	res, err := t.Tx.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) Kind() string {
	if d.pg {
		return "PostgreSQL"
	}
	return "SQLite"
}

// openDB opens PostgreSQL when url is set (postgres://…), otherwise SQLite at path.
func openDB(url, sqlitePath string) (*DB, error) {
	if url != "" {
		db, err := sql.Open("pgx", url)
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(16)
		if err := db.Ping(); err != nil {
			return nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
		}
		return &DB{db, true}, nil
	}
	db, err := sql.Open("sqlite", "file:"+sqlitePath+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		return nil, err
	}
	return &DB{db, false}, nil
}

// schema uses {{ID}} {{INT}} {{REAL}} tokens filled in per dialect.
const schema = `
CREATE TABLE IF NOT EXISTS users(
  id {{ID}},
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'user',
  disabled {{INT}} NOT NULL DEFAULT 0,
  created_at {{INT}} NOT NULL,
  last_login_at {{INT}},
  system_prompt TEXT NOT NULL DEFAULT '',
  allowed_models TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY,
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  ip TEXT,
  expires_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS api_keys(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL DEFAULT '["inference","embed"]',
  allowed_models TEXT NOT NULL DEFAULT '[]',
  rpm_limit {{INT}} NOT NULL DEFAULT 0,
  max_concurrency {{INT}} NOT NULL DEFAULT 0,
  expires_at {{INT}},
  revoked_at {{INT}},
  last_used_at {{INT}},
  last_used_ip TEXT,
  created_at {{INT}} NOT NULL,
  system_prompt TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS ip_rules(
  id {{ID}},
  scope TEXT NOT NULL,
  api_key_id {{INT}} REFERENCES api_keys(id) ON DELETE CASCADE,
  cidr TEXT NOT NULL,
  action TEXT NOT NULL,
  entry TEXT NOT NULL DEFAULT 'all',
  note TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS request_logs(
  id {{ID}},
  ts {{INT}} NOT NULL,
  api_key_id {{INT}},
  key_name TEXT,
  client_ip TEXT,
  entry TEXT,
  method TEXT,
  path TEXT,
  model TEXT,
  status {{INT}},
  latency_ms {{INT}},
  prompt_tokens {{INT}} NOT NULL DEFAULT 0,
  completion_tokens {{INT}} NOT NULL DEFAULT 0,
  error TEXT
);
CREATE INDEX IF NOT EXISTS idx_reqlog_ts ON request_logs(ts);
CREATE TABLE IF NOT EXISTS usage_daily(
  date TEXT NOT NULL,
  api_key_id {{INT}} NOT NULL,
  model TEXT NOT NULL,
  requests {{INT}} NOT NULL DEFAULT 0,
  prompt_tokens {{INT}} NOT NULL DEFAULT 0,
  completion_tokens {{INT}} NOT NULL DEFAULT 0,
  PRIMARY KEY(date, api_key_id, model)
);
CREATE TABLE IF NOT EXISTS audit_logs(
  id {{ID}},
  ts {{INT}} NOT NULL,
  user_id {{INT}},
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
CREATE TABLE IF NOT EXISTS device_groups(
  id {{ID}},
  name TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS devices(
  id {{ID}},
  name TEXT NOT NULL,
  kind TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '',
  port {{INT}} NOT NULL DEFAULT 22,
  username TEXT NOT NULL DEFAULT 'root',
  auth TEXT NOT NULL DEFAULT 'key',
  secret_enc TEXT NOT NULL DEFAULT '',
  host_key TEXT NOT NULL DEFAULT '',
  group_id {{INT}} REFERENCES device_groups(id) ON DELETE SET NULL,
  ollama_port {{INT}} NOT NULL DEFAULT 11434,
  enabled {{INT}} NOT NULL DEFAULT 1,
  note TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS model_meta(
  model TEXT PRIMARY KEY,
  weight {{REAL}} NOT NULL DEFAULT 1,
  strengths TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS model_stats(
  device_id {{INT}} NOT NULL,
  model TEXT NOT NULL,
  tps {{REAL}} NOT NULL DEFAULT 0,
  ttft_ms {{INT}} NOT NULL DEFAULT 0,
  ok_rate {{REAL}} NOT NULL DEFAULT 0,
  updated_at {{INT}} NOT NULL DEFAULT 0,
  PRIMARY KEY(device_id, model)
);
CREATE TABLE IF NOT EXISTS bench_results(
  id {{ID}},
  ts {{INT}} NOT NULL,
  run_id TEXT NOT NULL,
  device_id {{INT}} NOT NULL,
  model TEXT NOT NULL,
  question TEXT NOT NULL,
  category TEXT NOT NULL DEFAULT '',
  answer TEXT NOT NULL DEFAULT '',
  tps {{REAL}} NOT NULL DEFAULT 0,
  ttft_ms {{INT}} NOT NULL DEFAULT 0,
  total_ms {{INT}} NOT NULL DEFAULT 0,
  tokens {{INT}} NOT NULL DEFAULT 0,
  ok {{INT}} NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_bench_ts ON bench_results(ts);
CREATE TABLE IF NOT EXISTS conversations(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  title TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  messages TEXT NOT NULL DEFAULT '[]',
  created_at {{INT}} NOT NULL,
  updated_at {{INT}} NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_conv_user ON conversations(user_id, updated_at);
CREATE TABLE IF NOT EXISTS memories(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  content TEXT NOT NULL,
  created_at {{INT}} NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mem_user ON memories(user_id);
CREATE TABLE IF NOT EXISTS vast_rentals(
  id {{ID}},
  instance_id {{INT}} NOT NULL DEFAULT 0,
  offer_id {{INT}} NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  gpu TEXT NOT NULL DEFAULT '',
  num_gpus {{INT}} NOT NULL DEFAULT 0,
  geolocation TEXT NOT NULL DEFAULT '',
  dph {{REAL}} NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'creating',
  device_id {{INT}},
  models TEXT NOT NULL DEFAULT '[]',
  error TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL,
  ended_at {{INT}} NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS security_events(
  id {{ID}},
  ts {{INT}} NOT NULL,
  device_id {{INT}} NOT NULL DEFAULT 0,
  level TEXT NOT NULL,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '',
  ekey TEXT NOT NULL DEFAULT '',
  acked {{INT}} NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_sec_key ON security_events(ekey);
CREATE TABLE IF NOT EXISTS telegram_links(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  chat_id {{INT}} NOT NULL UNIQUE,
  tg_username TEXT NOT NULL DEFAULT '',
  tg_name TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  prompt TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  alerts {{INT}} NOT NULL DEFAULT 0,
  enabled {{INT}} NOT NULL DEFAULT 1,
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS telegram_bots(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tg_id {{INT}} NOT NULL UNIQUE,
  username TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  token_enc TEXT NOT NULL,
  enabled {{INT}} NOT NULL DEFAULT 1,
  read_all {{INT}} NOT NULL DEFAULT 0,
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS telegram_bot_links(
  id {{ID}},
  bot_id {{INT}} NOT NULL REFERENCES telegram_bots(id) ON DELETE CASCADE,
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  chat_id {{INT}} NOT NULL,
  chat_type TEXT NOT NULL DEFAULT 'private',
  tg_username TEXT NOT NULL DEFAULT '',
  tg_name TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  prompt TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  alerts {{INT}} NOT NULL DEFAULT 0,
  enabled {{INT}} NOT NULL DEFAULT 1,
  reply_mode TEXT NOT NULL DEFAULT 'mention',
  allow_all {{INT}} NOT NULL DEFAULT 1,
  rules TEXT NOT NULL DEFAULT '',
  bound_by {{INT}} NOT NULL DEFAULT 0,
  created_at {{INT}} NOT NULL,
  UNIQUE(bot_id, chat_id)
);
CREATE TABLE IF NOT EXISTS usage_user_daily(
  date TEXT NOT NULL,
  user_id {{INT}} NOT NULL,
  source TEXT NOT NULL,
  model TEXT NOT NULL,
  requests {{INT}} NOT NULL DEFAULT 0,
  prompt_tokens {{INT}} NOT NULL DEFAULT 0,
  completion_tokens {{INT}} NOT NULL DEFAULT 0,
  PRIMARY KEY(date, user_id, source, model)
);
CREATE TABLE IF NOT EXISTS model_marks(
  id {{ID}},
  device_id {{INT}} NOT NULL,
  model TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  auto {{INT}} NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL,
  UNIQUE(device_id, model)
);
CREATE TABLE IF NOT EXISTS model_library(
  id {{ID}},
  name TEXT NOT NULL UNIQUE,
  note TEXT NOT NULL DEFAULT '',
  tags TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS domains(
  id {{ID}},
  host TEXT NOT NULL UNIQUE,
  target TEXT NOT NULL DEFAULT 'api',
  cert_mode TEXT NOT NULL DEFAULT 'acme',
  cert_pem TEXT NOT NULL DEFAULT '',
  key_enc TEXT NOT NULL DEFAULT '',
  expires_at {{INT}} NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS sec_baselines(
  id {{ID}},
  device_id {{INT}} NOT NULL,
  kind TEXT NOT NULL,
  data TEXT NOT NULL,
  updated_at {{INT}} NOT NULL,
  UNIQUE(device_id, kind)
);
CREATE TABLE IF NOT EXISTS inspections(
  id {{ID}},
  device_id {{INT}} NOT NULL,
  created_at {{INT}} NOT NULL,
  level TEXT NOT NULL,
  summary TEXT NOT NULL DEFAULT '',
  findings TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX IF NOT EXISTS idx_inspections_dev ON inspections(device_id, created_at);
CREATE TABLE IF NOT EXISTS products(
  id {{ID}},
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  token_quota {{INT}} NOT NULL DEFAULT 0,
  monthly_quota {{INT}} NOT NULL DEFAULT 0,
  valid_days {{INT}} NOT NULL DEFAULT 30,
  price_usd {{REAL}} NOT NULL DEFAULT 0,
  enabled {{INT}} NOT NULL DEFAULT 1,
  sort {{INT}} NOT NULL DEFAULT 0,
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS user_plans(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  product_id {{INT}} NOT NULL DEFAULT 0,
  product_name TEXT NOT NULL,
  token_quota {{INT}} NOT NULL DEFAULT 0,
  monthly_quota {{INT}} NOT NULL DEFAULT 0,
  price_usd {{REAL}} NOT NULL DEFAULT 0,
  starts_at {{INT}} NOT NULL,
  expires_at {{INT}} NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'active',
  note TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_user_plans_user ON user_plans(user_id, status);
CREATE TABLE IF NOT EXISTS backups(
  id {{ID}},
  created_at {{INT}} NOT NULL,
  object_key TEXT NOT NULL,
  size {{INT}} NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  trigger_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS user_identities(
  id {{ID}},
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  provider TEXT NOT NULL,
  subject TEXT NOT NULL,
  email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL,
  UNIQUE(provider, subject)
);
CREATE TABLE IF NOT EXISTS email_tokens(
  token_hash TEXT PRIMARY KEY,
  user_id {{INT}} NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  purpose TEXT NOT NULL,
  email TEXT NOT NULL DEFAULT '',
  expires_at {{INT}} NOT NULL,
  created_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS orders(
  id {{ID}},
  user_id {{INT}} NOT NULL,
  username TEXT NOT NULL DEFAULT '',
  product_id {{INT}} NOT NULL,
  product_name TEXT NOT NULL,
  amount_usd {{REAL}} NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  provider TEXT NOT NULL DEFAULT 'stripe',
  provider_ref TEXT NOT NULL DEFAULT '',
  country TEXT NOT NULL DEFAULT '',
  ip TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL,
  paid_at {{INT}} NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_orders_user ON orders(user_id, created_at);
CREATE TABLE IF NOT EXISTS pay_channels(
  id {{ID}},
  slug TEXT NOT NULL UNIQUE,
  file TEXT NOT NULL,
  enabled {{INT}} NOT NULL DEFAULT 0,
  display_name TEXT NOT NULL DEFAULT '',
  rate {{REAL}} NOT NULL DEFAULT 0,
  min_usd {{REAL}} NOT NULL DEFAULT 0,
  max_usd {{REAL}} NOT NULL DEFAULT 0,
  sort {{INT}} NOT NULL DEFAULT 0,
  params TEXT NOT NULL DEFAULT '{}',
  created_at {{INT}} NOT NULL,
  updated_at {{INT}} NOT NULL,
  updated_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS auto_buy(
  id {{ID}},
  user_id {{INT}} NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
  status TEXT NOT NULL DEFAULT 'off',
  channel TEXT NOT NULL DEFAULT '',
  product_id {{INT}} NOT NULL DEFAULT 0,
  terms TEXT NOT NULL DEFAULT '',
  on_expiry {{INT}} NOT NULL DEFAULT 0,
  on_low {{INT}} NOT NULL DEFAULT 0,
  threshold_pct {{INT}} NOT NULL DEFAULT 10,
  cap_usd {{REAL}} NOT NULL DEFAULT 0,
  token_enc TEXT NOT NULL DEFAULT '',
  token_label TEXT NOT NULL DEFAULT '',
  setup_ref TEXT NOT NULL DEFAULT '',
  consent_at {{INT}} NOT NULL DEFAULT 0,
  fails {{INT}} NOT NULL DEFAULT 0,
  next_try {{INT}} NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  noticed {{INT}} NOT NULL DEFAULT 0,
  updated_at {{INT}} NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS billing_accounts(
  id {{ID}},
  user_id {{INT}} NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
  company TEXT NOT NULL,
  country TEXT NOT NULL,
  address TEXT NOT NULL DEFAULT '',
  invoice_no TEXT NOT NULL DEFAULT '',
  contact TEXT NOT NULL DEFAULT '',
  phone TEXT NOT NULL DEFAULT '',
  website TEXT NOT NULL DEFAULT '',
  use_case TEXT NOT NULL DEFAULT '',
  monthly_volume TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  credit_limit_usd {{REAL}} NOT NULL DEFAULT 0,
  price_per_mtok {{REAL}} NOT NULL DEFAULT 0,
  review_note TEXT NOT NULL DEFAULT '',
  reviewed_by TEXT NOT NULL DEFAULT '',
  reviewed_at {{INT}} NOT NULL DEFAULT 0,
  created_at {{INT}} NOT NULL,
  updated_at {{INT}} NOT NULL
);
CREATE TABLE IF NOT EXISTS postpaid_statements(
  id {{ID}},
  account_id {{INT}} NOT NULL REFERENCES billing_accounts(id) ON DELETE CASCADE,
  month TEXT NOT NULL,
  tokens {{INT}} NOT NULL DEFAULT 0,
  amount_usd {{REAL}} NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'issued',
  created_at {{INT}} NOT NULL,
  paid_at {{INT}} NOT NULL DEFAULT 0,
  UNIQUE(account_id, month)
);
CREATE TABLE IF NOT EXISTS model_licenses(
  id {{ID}},
  pattern TEXT NOT NULL UNIQUE,
  license TEXT NOT NULL DEFAULT '',
  commercial_ok {{INT}} NOT NULL DEFAULT 0,
  url TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  created_at {{INT}} NOT NULL
)
`

// columns added after a table first shipped; ALTER is retried harmlessly.
var migrations = []struct{ table, col, def string }{
	{"users", "system_prompt", "TEXT NOT NULL DEFAULT ''"},
	{"users", "allowed_models", "TEXT NOT NULL DEFAULT '[]'"},
	{"api_keys", "system_prompt", "TEXT NOT NULL DEFAULT ''"},
	// v0.4
	{"users", "model_order", "TEXT NOT NULL DEFAULT '[]'"},
	{"users", "group_order", "TEXT NOT NULL DEFAULT '[]'"},
	{"users", "profile", "TEXT NOT NULL DEFAULT ''"},
	{"users", "totp_secret_enc", "TEXT NOT NULL DEFAULT ''"},
	{"users", "totp_enabled", "{{INT}} NOT NULL DEFAULT 0"},
	{"users", "totp_last", "{{INT}} NOT NULL DEFAULT 0"},
	{"sessions", "totp_at", "{{INT}} NOT NULL DEFAULT 0"},
	{"api_keys", "key_enc", "TEXT NOT NULL DEFAULT ''"},
	{"request_logs", "device_id", "{{INT}}"},
	{"devices", "edge_mode", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_token_enc", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_hostname", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_url", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_cf", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_error", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "edge_synced_at", "{{INT}} NOT NULL DEFAULT 0"},
	{"devices", "edge_log_id", "{{INT}} NOT NULL DEFAULT 0"},
	{"devices", "vast_id", "{{INT}} NOT NULL DEFAULT 0"},
	{"devices", "vast_dph", "{{REAL}} NOT NULL DEFAULT 0"},
	// v0.6
	{"request_logs", "user_id", "{{INT}}"},
	{"telegram_links", "chat_type", "TEXT NOT NULL DEFAULT 'private'"},
	{"telegram_links", "reply_mode", "TEXT NOT NULL DEFAULT 'mention'"},
	{"telegram_links", "allow_all", "{{INT}} NOT NULL DEFAULT 1"},
	// v0.7
	{"audit_logs", "prev_hash", "TEXT NOT NULL DEFAULT ''"},
	{"audit_logs", "hash", "TEXT NOT NULL DEFAULT ''"},
	{"devices", "ssh_hardened", "{{INT}} NOT NULL DEFAULT 0"},
	// v0.9: self-service customers
	{"users", "email", "TEXT NOT NULL DEFAULT ''"},
	{"users", "email_verified", "{{INT}} NOT NULL DEFAULT 0"},
	{"users", "display_name", "TEXT NOT NULL DEFAULT ''"},
	{"users", "locale", "TEXT NOT NULL DEFAULT ''"},
	{"users", "country", "TEXT NOT NULL DEFAULT ''"},
	{"users", "signup_source", "TEXT NOT NULL DEFAULT ''"},
	{"users", "terms_version", "TEXT NOT NULL DEFAULT ''"},
	{"users", "terms_at", "{{INT}} NOT NULL DEFAULT 0"},
	{"users", "marketing_ok", "{{INT}} NOT NULL DEFAULT 0"},
	// v0.10: payment files and automatic purchase
	{"orders", "pay_no", "TEXT NOT NULL DEFAULT ''"},
	{"orders", "pay_currency", "TEXT NOT NULL DEFAULT ''"},
	{"orders", "pay_minor", "{{INT}} NOT NULL DEFAULT 0"},
	{"orders", "pay_data", "TEXT NOT NULL DEFAULT ''"},
	{"orders", "auto_kind", "TEXT NOT NULL DEFAULT ''"},
	{"orders", "save_method", "{{INT}} NOT NULL DEFAULT 0"},
	{"orders", "checks", "{{INT}} NOT NULL DEFAULT 0"},
	{"orders", "checked_at", "{{INT}} NOT NULL DEFAULT 0"},
	{"user_plans", "used_before", "{{INT}} NOT NULL DEFAULT 0"},
	// v0.10: the real model behind a route name
	{"request_logs", "upstream_model", "TEXT NOT NULL DEFAULT ''"},
	// v0.13: what the *_usd columns of a row are counted in, see currency.go
	{"products", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"user_plans", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"orders", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"orders", "fx_rate", "{{REAL}} NOT NULL DEFAULT 0"},
	{"pay_channels", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"auto_buy", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"billing_accounts", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	{"postpaid_statements", "currency", "TEXT NOT NULL DEFAULT 'USD'"},
	// v0.14: per-group rules, see telegram_rules.go
	{"telegram_links", "rules", "TEXT NOT NULL DEFAULT ''"},
	{"telegram_links", "bound_by", "{{INT}} NOT NULL DEFAULT 0"},
}

// indexes on columns added by migrations
const postMigrate = `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email ON users(email) WHERE email<>''`

func (d *DB) fill(s string) string {
	if d.pg {
		return strings.NewReplacer("{{ID}}", "BIGSERIAL PRIMARY KEY", "{{INT}}", "BIGINT", "{{REAL}}", "DOUBLE PRECISION").Replace(s)
	}
	return strings.NewReplacer("{{ID}}", "INTEGER PRIMARY KEY AUTOINCREMENT", "{{INT}}", "INTEGER", "{{REAL}}", "REAL").Replace(s)
}

func (d *DB) migrate() error {
	for _, stmt := range strings.Split(d.fill(schema), ";\n") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := d.DB.Exec(stmt); err != nil {
			return fmt.Errorf("schema: %w\n%s", err, stmt)
		}
	}
	for _, m := range migrations {
		q := "ALTER TABLE " + m.table + " ADD COLUMN "
		if d.pg {
			q += "IF NOT EXISTS "
		}
		if _, err := d.DB.Exec(q + m.col + " " + d.fill(m.def)); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("migrate %s.%s: %w", m.table, m.col, err)
		}
	}
	if _, err := d.DB.Exec(postMigrate); err != nil {
		return fmt.Errorf("migrate index: %w", err)
	}
	return nil
}

// copyAll copies every table from src (SQLite) into an empty dst (PostgreSQL).
func copyAll(src, dst *DB) (map[string]int, error) {
	tables := append(slices.Clone(backupTables), notBackedUp...)
	var n int
	if err := dst.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err == nil && n > 0 {
		return nil, fmt.Errorf("目标 PostgreSQL 里已经有 %d 个用户，为避免覆盖已停止迁移", n)
	}
	counts := map[string]int{}
	tx, err := dst.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, t := range tables {
		rows, err := src.Query("SELECT * FROM " + t)
		if err != nil {
			continue // table missing in an old database
		}
		cols, _ := rows.Columns()
		ph := make([]string, len(cols))
		for i := range ph {
			ph[i] = "?"
		}
		ins := "INSERT INTO " + t + "(" + strings.Join(cols, ",") + ") VALUES(" + strings.Join(ph, ",") + ")"
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					vals[i] = string(b)
				}
			}
			if _, err := tx.Exec(ins, vals...); err != nil {
				rows.Close()
				return nil, fmt.Errorf("%s: %w", t, err)
			}
			counts[t]++
		}
		rows.Close()
		// move the sequence past copied ids
		if t != "settings" && t != "sessions" && t != "email_tokens" && t != "usage_daily" && t != "usage_user_daily" && t != "model_meta" && t != "model_stats" {
			tx.Exec("SELECT setval(pg_get_serial_sequence('" + t + "','id'), COALESCE((SELECT MAX(id) FROM " + t + "),0)+1, false)")
		}
	}
	return counts, tx.Commit()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
