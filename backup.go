// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Encrypted database backups to Cloudflare R2 (or any S3-compatible storage).
// A backup is the JSON of every table plus the master key (needed to decrypt stored secrets),
// gzip-compressed and encrypted with AES-256-GCM using a key derived (scrypt) from a passphrase
// that only the admin knows. Works the same for SQLite and PostgreSQL, and restores across them.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/scrypt"
)

type BackupSettings struct {
	Enabled     bool   `json:"enabled"`
	Endpoint    string `json:"endpoint"` // https://<account>.r2.cloudflarestorage.com
	Bucket      string `json:"bucket"`
	Region      string `json:"region"`
	AccessKey   string `json:"access_key"`
	SecretEnc   string `json:"secret_enc,omitempty"`
	PassEnc     string `json:"pass_enc,omitempty"`
	Prefix      string `json:"prefix"`
	IntervalH   int    `json:"interval_h"`
	Keep        int    `json:"keep"`
	IncludeLogs bool   `json:"include_logs"`
}

func (a *App) backupSettings() BackupSettings {
	s := BackupSettings{IntervalH: 24, Keep: 14, Region: "auto", Prefix: "ollamadeck/"}
	a.getSettingJSON("backup", &s)
	if s.Region == "" {
		s.Region = "auto"
	}
	return s
}

// backupTables lists every table that is backed up, parents before the tables that refer to them.
// A new table must be added here or to notBackedUp; TestEveryTableIsBackedUp checks that.
var backupTables = []string{"users", "settings", "device_groups", "devices", "api_keys", "ip_rules",
	"usage_daily", "audit_logs", "model_meta", "model_stats", "bench_results", "conversations", "memories", "vast_rentals",
	"security_events", "telegram_links", "telegram_bots", "telegram_bot_links", "usage_user_daily", "model_marks", "model_library", "domains", "sec_baselines",
	"inspections", "backups", "products", "user_plans", "user_identities", "orders", "pay_channels", "auto_buy",
	"billing_accounts", "postpaid_statements", "model_licenses", "request_logs"}

// notBackedUp: short-lived login and mail tokens. A restore signs everyone out.
var notBackedUp = []string{"sessions", "email_tokens"}

// laterTables did not exist, or were left out, in backups made by older versions, and lose their rows
// when users are replaced. Restoring such a backup keeps the current rows, see importDB.
var laterTables = []string{"user_plans", "user_identities", "auto_buy", "billing_accounts", "postpaid_statements", "telegram_bots", "telegram_bot_links"}

type backupFile struct {
	Format    string                      `json:"format"`
	Version   string                      `json:"version"`
	CreatedAt int64                       `json:"created_at"`
	Host      string                      `json:"host"`
	MasterKey string                      `json:"master_key"`
	AuditHead string                      `json:"audit_head"`
	Tables    map[string][]map[string]any `json:"tables"`
}

// readRows returns the rows of a query as column → value maps.
func readRows(tx *Tx, q string) ([]map[string]any, error) {
	rows, err := tx.Tx.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	list := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			v := vals[i]
			switch x := v.(type) {
			case []byte:
				v = string(x)
			case time.Time:
				v = x.Unix()
			}
			m[c] = v
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// exportDB dumps the tables to JSON. All tables are read from one snapshot, so that rows never
// refer to a user or key that is missing from the same backup.
func (a *App) exportDB(includeLogs bool) ([]byte, error) {
	host, _ := os.Hostname()
	f := backupFile{Format: "ollamadeck-backup-1", Version: Version, CreatedAt: time.Now().Unix(), Host: host,
		MasterKey: hex.EncodeToString(a.masterKey), Tables: map[string][]map[string]any{}}
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if tx.pg { // a SQLite transaction always reads one snapshot
		if _, err := tx.Exec("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
			return nil, err
		}
	}
	if err := tx.QueryRow(`SELECT hash FROM audit_logs WHERE hash<>'' ORDER BY id DESC LIMIT 1`).Scan(&f.AuditHead); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	for _, t := range backupTables {
		if t == "request_logs" && !includeLogs {
			continue
		}
		list, err := readRows(tx, "SELECT * FROM "+t)
		if err != nil {
			return nil, fmt.Errorf("读取 %s: %w", t, err) // an incomplete backup must not look like a good one
		}
		f.Tables[t] = list
	}
	return json.Marshal(f)
}

const backupMagic = "ODKB1"

func sealBackup(plain []byte, pass string) ([]byte, error) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(plain)
	w.Close()
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := scrypt.Key([]byte(pass), salt, 1<<15, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(block)
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	out := append([]byte(backupMagic), salt...)
	out = append(out, nonce...)
	return g.Seal(out, nonce, gz.Bytes(), []byte(backupMagic)), nil
}

func openBackup(data []byte, pass string) (*backupFile, error) {
	if len(data) < len(backupMagic)+16+12+16 || string(data[:len(backupMagic)]) != backupMagic {
		return nil, errors.New("不是 OllamaDeck 备份文件")
	}
	salt := data[len(backupMagic) : len(backupMagic)+16]
	key, err := scrypt.Key([]byte(pass), salt, 1<<15, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(block)
	rest := data[len(backupMagic)+16:]
	plain, err := g.Open(nil, rest[:g.NonceSize()], rest[g.NonceSize():], []byte(backupMagic))
	if err != nil {
		return nil, errors.New("备份密码不正确，或文件已损坏")
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	var f backupFile
	dec := json.NewDecoder(zr)
	dec.UseNumber()
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.Format != "ollamadeck-backup-1" {
		return nil, errors.New("备份格式不支持: " + f.Format)
	}
	return &f, nil
}

// missing lists the tables this backup does not contain (request logs are optional).
func (f *backupFile) missing() []string {
	var out []string
	for _, t := range backupTables {
		if _, ok := f.Tables[t]; !ok && t != "request_logs" {
			out = append(out, t)
		}
	}
	return out
}

// sameInstall: the backup was made by this installation, so ids mean the same thing in both.
func (a *App) sameInstall(f *backupFile) bool {
	return strings.EqualFold(f.MasterKey, hex.EncodeToString(a.masterKey))
}

// importDB replaces every table with the backup's rows in one transaction.
//
// Backups of older versions lack some tables. When the backup is from this installation, their
// current rows stay, as far as the user they belong to is in the backup. When it is from another
// one, the current rows belong to other people and are not attached to the restored users.
func (a *App) importDB(f *backupFile) (map[string]int, error) {
	for t, rows := range f.Tables {
		if len(rows) > 0 && !slices.Contains(backupTables, t) {
			return nil, fmt.Errorf("备份来自更新的版本（%s），包含当前版本没有的数据 %s，请先更新面板再恢复", f.Version, t)
		}
	}
	same := a.sameInstall(f)
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// first, so that SQLite takes the write lock before anything is read
	if _, err := tx.Exec("DELETE FROM sessions"); err != nil {
		return nil, err
	}
	kept := map[string][]map[string]any{}
	created := map[string]string{} // user id → created_at before the restore
	if same {
		for _, t := range laterTables {
			if _, ok := f.Tables[t]; ok {
				continue
			}
			if kept[t], err = readRows(tx, "SELECT * FROM "+t); err != nil {
				return nil, fmt.Errorf("读取 %s: %w", t, err)
			}
		}
		users, err := readRows(tx, "SELECT id,created_at FROM users")
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			created[fmt.Sprint(u["id"])] = fmt.Sprint(u["created_at"])
		}
	}
	counts := map[string]int{}
	for i := len(backupTables) - 1; i >= 0; i-- {
		t := backupTables[i]
		_, ok := f.Tables[t]
		if !ok && !slices.Contains(laterTables, t) && (same || t != "orders") {
			continue
		}
		if _, err := tx.Exec("DELETE FROM " + t); err != nil {
			return nil, fmt.Errorf("清空 %s: %w", t, err)
		}
	}
	if !same {
		if _, ok := f.Tables["request_logs"]; !ok {
			if _, err := tx.Exec("UPDATE request_logs SET user_id=NULL, api_key_id=NULL"); err != nil {
				return nil, err
			}
		}
		if _, ok := f.Tables["pay_channels"]; !ok { // their secrets can't be read with the backup's key
			if _, err := tx.Exec("UPDATE pay_channels SET enabled=0"); err != nil {
				return nil, err
			}
		}
	}
	insert := func(t string, existing map[string]bool, row map[string]any) error {
		var cols []string
		var vals []any
		for c, v := range row {
			if !existing[c] {
				continue // column from a newer version
			}
			if n, ok := v.(json.Number); ok {
				if iv, err := n.Int64(); err == nil {
					v = iv
				} else if fv, err := n.Float64(); err == nil {
					v = fv
				}
			}
			cols = append(cols, c)
			vals = append(vals, v)
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")
		if _, err := tx.Exec("INSERT INTO "+t+"("+strings.Join(cols, ",")+") VALUES("+ph+")", vals...); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		return nil
	}
	for _, t := range backupTables {
		rows, ok := f.Tables[t]
		if !ok {
			continue
		}
		existing := a.tableCols(t)
		for _, row := range rows {
			if err := insert(t, existing, row); err != nil {
				return nil, err
			}
			counts[t]++
		}
		if a.db.pg && existing["id"] {
			// never move the sequence back: the id of an order or user made after the backup may still
			// be known to a payment provider and must not be given to a new one
			if _, err := tx.Exec("SELECT setval(pg_get_serial_sequence('" + t + "','id'), GREATEST(COALESCE((SELECT MAX(id) FROM " + t + "),0)+1, nextval(pg_get_serial_sequence('" + t + "','id'))), false)"); err != nil {
				return nil, fmt.Errorf("%s: %w", t, err)
			}
		}
	}
	// put back what older backups don't contain, for users who are in the backup
	restored := map[string]bool{}
	for _, u := range f.Tables["users"] {
		id := fmt.Sprint(u["id"])
		restored[id] = created[id] != "" && created[id] == fmt.Sprint(u["created_at"])
	}
	accounts := map[string]bool{}
	for _, t := range laterTables {
		existing := a.tableCols(t)
		for _, row := range kept[t] {
			if t == "postpaid_statements" && !accounts[fmt.Sprint(row["account_id"])] || t != "postpaid_statements" && !restored[fmt.Sprint(row["user_id"])] {
				continue
			}
			if err := insert(t, existing, row); err != nil {
				return nil, err
			}
			if t == "billing_accounts" {
				accounts[fmt.Sprint(row["id"])] = true
			}
		}
	}
	if err := holdAutoBuy(tx); err != nil {
		return nil, err
	}
	return counts, tx.Commit()
}

// holdAutoBuy switches automatic purchase off for the whole site when a customer uses it. The restored
// plans may have been renewed since the backup, and buying again would charge customers twice.
func holdAutoBuy(tx *Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM auto_buy WHERE status='on'`).Scan(&n); err != nil || n == 0 {
		return err
	}
	var raw string
	if err := tx.QueryRow(`SELECT value FROM settings WHERE key='portal'`).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	portal := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &portal); err != nil {
		return fmt.Errorf("settings portal: %w", err)
	}
	if string(portal["auto_buy"]) != "true" {
		return nil
	}
	portal["auto_buy"] = json.RawMessage("false")
	b, err := json.Marshal(portal)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE settings SET value=? WHERE key='portal'`, string(b))
	return err
}

// paidAfter lists orders paid after the backup was made: their plans are not in it.
func (a *App) paidAfter(f *backupFile) []string {
	out := []string{}
	if !a.sameInstall(f) {
		return out
	}
	rows, err := a.db.Query(`SELECT id,username FROM orders WHERE status='paid' AND paid_at>=? ORDER BY id`, f.CreatedAt)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		rows.Scan(&id, &name)
		out = append(out, fmt.Sprintf("#%d（%s）", id, name))
	}
	return out
}

// autoBuyOn: automatic purchase was switched on in the backup.
func (f *backupFile) autoBuyOn() bool {
	for _, row := range f.Tables["settings"] {
		if row["key"] == "portal" {
			var c PortalConfig
			v, _ := row["value"].(string)
			json.Unmarshal([]byte(v), &c)
			return c.AutoBuy
		}
	}
	return false
}

// restoreNotes tells the admin what to check after a restore.
func restoreNotes(f *backupFile, same, autoWasOn, autoOn bool, late []string) []string {
	notes := []string{}
	if len(late) > 0 {
		list := strings.Join(late[:min(len(late), 20)], "、")
		if len(late) > 20 {
			list += " 等"
		}
		notes = append(notes, fmt.Sprintf("有 %d 笔订单在这份备份之后付款：%s。对应的套餐不在备份里，请核对后手动补发。", len(late), list))
	}
	if autoWasOn && !autoOn {
		notes = append(notes, "客户的自动购买已暂停，避免重复扣款。核对套餐后，请到「商用设置」重新打开。")
	}
	if len(f.missing()) > 0 {
		if same {
			notes = append(notes, "这份备份由旧版本生成，不含订单、支付渠道、第三方登录绑定等数据。这些数据已保留恢复前的内容；备份之后才注册的用户除外。")
		} else {
			notes = append(notes, "这份备份由旧版本生成，不含订单、支付渠道、第三方登录绑定等数据，无法从中恢复。支付渠道需要重新填写密钥并启用。")
		}
	}
	return notes
}

func (a *App) tableCols(t string) map[string]bool {
	out := map[string]bool{}
	rows, err := a.db.Query("SELECT * FROM " + t + " WHERE 1=0")
	if err != nil {
		return out
	}
	cols, _ := rows.Columns()
	rows.Close()
	for _, c := range cols {
		out[c] = true
	}
	return out
}

// ---------- S3 (SigV4) ----------

type s3Client struct {
	endpoint, bucket, region, ak, sk string
	hc                               *http.Client
	now                              func() time.Time
}

func (a *App) s3(s BackupSettings) (*s3Client, error) {
	sk, _ := a.decrypt(s.SecretEnc)
	if s.Endpoint == "" || s.Bucket == "" || s.AccessKey == "" || sk == "" {
		return nil, errors.New("请先填写 R2 Endpoint、Bucket 和访问密钥")
	}
	return &s3Client{endpoint: strings.TrimRight(s.Endpoint, "/"), bucket: s.Bucket, region: s.Region, ak: s.AccessKey, sk: sk,
		hc: &http.Client{Timeout: 10 * time.Minute}, now: time.Now}, nil
}

func hmacSHA(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func awsEscape(s string, slash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !slash) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// sign adds SigV4 headers. Signs host, range and every x-amz-* header.
func (c *s3Client) sign(req *http.Request, payloadHash string) {
	t := c.now().UTC()
	amz := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("x-amz-date", amz)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	hdr := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "range" || lk == "content-type" {
			hdr[lk] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	keys := make([]string, 0, len(hdr))
	for k := range hdr {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var ch strings.Builder
	for _, k := range keys {
		ch.WriteString(k + ":" + hdr[k] + "\n")
	}
	signed := strings.Join(keys, ";")
	q := req.URL.Query()
	qk := make([]string, 0, len(q))
	for k := range q {
		qk = append(qk, k)
	}
	sort.Strings(qk)
	var cq []string
	for _, k := range qk {
		for _, v := range q[k] {
			cq = append(cq, awsEscape(k, true)+"="+awsEscape(v, true))
		}
	}
	creq := strings.Join([]string{req.Method, awsEscape(req.URL.Path, false), strings.Join(cq, "&"), ch.String(), signed, payloadHash}, "\n")
	scope := day + "/" + c.region + "/s3/aws4_request"
	h := sha256.Sum256([]byte(creq))
	sts := "AWS4-HMAC-SHA256\n" + amz + "\n" + scope + "\n" + hex.EncodeToString(h[:])
	k := hmacSHA([]byte("AWS4"+c.sk), day)
	k = hmacSHA(k, c.region)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, sts))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.ak+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func (c *s3Client) do(ctx context.Context, method, key string, q url.Values, body []byte) ([]byte, error) {
	u := c.endpoint + "/" + c.bucket + "/" + key
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(body))
	h := sha256.Sum256(body)
	c.sign(req, hex.EncodeToString(h[:]))
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		xml.Unmarshal(b, &e)
		msg := strings.TrimSpace(e.Code + " " + e.Message)
		if msg == "" {
			msg = shortBody(b)
		}
		return nil, fmt.Errorf("R2 返回 %d: %s", resp.StatusCode, msg)
	}
	return b, nil
}

type s3Object struct {
	Key          string `xml:"Key" json:"key"`
	Size         int64  `xml:"Size" json:"size"`
	LastModified string `xml:"LastModified" json:"last_modified"`
}

func (c *s3Client) list(ctx context.Context, prefix string) ([]s3Object, error) {
	var all []s3Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		b, err := c.do(ctx, "GET", "", q, nil)
		if err != nil {
			return nil, err
		}
		var r struct {
			Contents  []s3Object `xml:"Contents"`
			Truncated bool       `xml:"IsTruncated"`
			Next      string     `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Contents...)
		if !r.Truncated || r.Next == "" {
			break
		}
		token = r.Next
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key > all[j].Key })
	return all, nil
}

// ---------- run ----------

var backupRunning atomic.Bool

func (a *App) runBackup(ctx context.Context, by string) (string, int64, error) {
	if !backupRunning.CompareAndSwap(false, true) {
		return "", 0, errors.New("已有备份在进行")
	}
	defer backupRunning.Store(false)
	s := a.backupSettings()
	key := strings.TrimLeft(s.Prefix, "/") + "backup-" + time.Now().UTC().Format("20060102-150405") + ".odkb"
	fail := func(err error) (string, int64, error) {
		a.db.Exec(`INSERT INTO backups(created_at,object_key,size,status,error,trigger_by) VALUES(?,?,?,?,?,?)`, time.Now().Unix(), key, 0, "failed", err.Error(), by)
		if by == "schedule" {
			a.secEvent(0, Finding{Level: "medium", Kind: "backup_fail", Title: "自动备份失败", Detail: err.Error(), Key: "backupfail:" + time.Now().Format("2006-01-02")})
		}
		return "", 0, err
	}
	pass, _ := a.decrypt(s.PassEnc)
	if pass == "" {
		return fail(errors.New("没有设置备份加密密码"))
	}
	c, err := a.s3(s)
	if err != nil {
		return fail(err)
	}
	plain, err := a.exportDB(s.IncludeLogs)
	if err != nil {
		return fail(err)
	}
	data, err := sealBackup(plain, pass)
	if err != nil {
		return fail(err)
	}
	if _, err := c.do(ctx, "PUT", key, nil, data); err != nil {
		return fail(err)
	}
	a.db.Exec(`INSERT INTO backups(created_at,object_key,size,status,error,trigger_by) VALUES(?,?,?,?,?,?)`, time.Now().Unix(), key, len(data), "ok", "", by)
	a.db.Exec(`DELETE FROM backups WHERE created_at<?`, time.Now().AddDate(0, 0, -365).Unix())
	if s.Keep > 0 {
		if objs, err := c.list(ctx, strings.TrimLeft(s.Prefix, "/")+"backup-"); err == nil && len(objs) > s.Keep {
			for _, o := range objs[s.Keep:] {
				c.do(ctx, "DELETE", o.Key, nil, nil)
			}
		}
	}
	return key, int64(len(data)), nil
}

func (a *App) backupLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
		s := a.backupSettings()
		if !s.Enabled || s.IntervalH <= 0 {
			continue
		}
		var last int64
		a.db.QueryRow(`SELECT COALESCE(MAX(created_at),0) FROM backups WHERE status='ok'`).Scan(&last)
		var lastTry int64
		a.db.QueryRow(`SELECT COALESCE(MAX(created_at),0) FROM backups`).Scan(&lastTry)
		if time.Since(time.Unix(last, 0)) < time.Duration(s.IntervalH)*time.Hour || time.Since(time.Unix(lastTry, 0)) < time.Hour {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Minute)
		a.runBackup(c, "schedule")
		cancel()
	}
}

// ---------- HTTP ----------

func (a *App) hBackupGet(w http.ResponseWriter, r *http.Request) {
	s := a.backupSettings()
	hasSecret, hasPass := s.SecretEnc != "", s.PassEnc != ""
	s.SecretEnc, s.PassEnc = "", ""
	rows, _ := a.db.Query(`SELECT id,created_at,object_key,size,status,error,trigger_by FROM backups ORDER BY id DESC LIMIT 50`)
	hist := []map[string]any{}
	if rows != nil {
		for rows.Next() {
			var id, at, size int64
			var key, st, e, by string
			rows.Scan(&id, &at, &key, &size, &st, &e, &by)
			hist = append(hist, map[string]any{"id": id, "created_at": at, "key": key, "size": size, "status": st, "error": e, "by": by})
		}
		rows.Close()
	}
	writeJSON(w, 200, map[string]any{"settings": s, "has_secret": hasSecret, "has_pass": hasPass, "history": hist, "running": backupRunning.Load()})
}

func (a *App) hBackupSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BackupSettings
		Secret string `json:"secret"`
		Pass   string `json:"passphrase"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	cur := a.backupSettings()
	s := in.BackupSettings
	s.Endpoint = strings.TrimRight(strings.TrimSpace(s.Endpoint), "/")
	if s.Endpoint != "" && !strings.HasPrefix(s.Endpoint, "https://") && !strings.HasPrefix(s.Endpoint, "http://127.0.0.1") {
		writeErr(w, 400, "Endpoint 要以 https:// 开头，例如 https://<账户ID>.r2.cloudflarestorage.com")
		return
	}
	if u, err := url.Parse(s.Endpoint); err == nil && strings.Count(u.Path, "/") > 0 && u.Path != "" {
		writeErr(w, 400, "Endpoint 只填域名部分，不要带 bucket 路径")
		return
	}
	s.Bucket = strings.Trim(strings.TrimSpace(s.Bucket), "/")
	s.Prefix = strings.TrimLeft(strings.TrimSpace(s.Prefix), "/")
	if s.Prefix != "" && !strings.HasSuffix(s.Prefix, "/") {
		s.Prefix += "/"
	}
	s.SecretEnc, s.PassEnc = cur.SecretEnc, cur.PassEnc
	if in.Secret != "" {
		s.SecretEnc, _ = a.encrypt(strings.TrimSpace(in.Secret))
	}
	if in.Pass != "" {
		if len(in.Pass) < 10 {
			writeErr(w, 400, "备份加密密码至少 10 位")
			return
		}
		s.PassEnc, _ = a.encrypt(in.Pass)
	}
	if s.Keep < 0 {
		s.Keep = 0
	}
	a.setSettingJSON("backup", s)
	a.audit(currentUser(r), panelIP(r), "backup_settings", s.Bucket, map[string]any{"enabled": s.Enabled, "interval_h": s.IntervalH})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hBackupRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()
	key, size, err := a.runBackup(ctx, "manual")
	a.audit(currentUser(r), panelIP(r), "backup_run", key, nil)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"key": key, "size": size})
}

func (a *App) hBackupList(w http.ResponseWriter, r *http.Request) {
	s := a.backupSettings()
	c, err := a.s3(s)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	objs, err := c.list(ctx, s.Prefix)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if objs == nil {
		objs = []s3Object{}
	}
	writeJSON(w, 200, objs)
}

// hBackupDownload streams the encrypted backup file (safe to keep offline).
func (a *App) hBackupDownload(w http.ResponseWriter, r *http.Request) {
	s := a.backupSettings()
	c, err := a.s3(s)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	key := r.URL.Query().Get("key")
	if !strings.HasPrefix(key, s.Prefix) || strings.Contains(key, "..") {
		writeErr(w, 400, "路径错误")
		return
	}
	b, err := c.do(r.Context(), "GET", key, nil, nil)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", attachment(key))
	w.Write(b)
}

// hBackupRestore: needs TOTP, the passphrase and the word RESTORE. A copy of the current
// database is uploaded first so the restore itself can be undone.
func (a *App) hBackupRestore(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	var in struct {
		Key     string `json:"key"`
		Pass    string `json:"passphrase"`
		Confirm string `json:"confirm"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.Confirm != "RESTORE" {
		writeErr(w, 400, "请输入 RESTORE 确认")
		return
	}
	s := a.backupSettings()
	c, err := a.s3(s)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !strings.HasPrefix(in.Key, s.Prefix) || strings.Contains(in.Key, "..") {
		writeErr(w, 400, "路径错误")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()
	data, err := c.do(ctx, "GET", in.Key, nil, nil)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	pass := in.Pass
	if pass == "" {
		pass, _ = a.decrypt(s.PassEnc)
	}
	f, err := openBackup(data, pass)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	mk, err := hex.DecodeString(f.MasterKey)
	if err != nil || len(mk) != 32 {
		writeErr(w, 400, "备份里的主密钥无效")
		return
	}
	if _, _, err := a.runBackup(ctx, "before-restore"); err != nil {
		writeErr(w, 502, "恢复前自动备份当前数据失败，已停止恢复: "+err.Error())
		return
	}
	u := currentUser(r)
	ip := panelIP(r)
	curSK, _ := a.decrypt(s.SecretEnc)
	curPass, _ := a.decrypt(s.PassEnc)
	same := a.sameInstall(f)
	late := a.paidAfter(f)
	before, _ := a.sites()
	counts, err := a.importDB(f)
	if err != nil {
		writeErr(w, 500, "恢复失败（数据库未改动）: "+err.Error())
		return
	}
	if !bytes.Equal(mk, a.masterKey) {
		kp := filepath.Join(a.cfg.DataDir, "master.key")
		os.Rename(kp, kp+".before-restore-"+strconv.FormatInt(time.Now().Unix(), 10))
		if err := os.WriteFile(kp, []byte(hex.EncodeToString(mk)), 0o600); err != nil {
			writeErr(w, 500, "数据已恢复，但写入主密钥失败: "+err.Error())
			return
		}
		a.masterKey = mk
	}
	// keep the backup target that was just used, re-encrypted with the (possibly new) master key
	s.SecretEnc, _ = a.encrypt(curSK)
	s.PassEnc, _ = a.encrypt(curPass)
	a.setSettingJSON("backup", s)
	a.auditMu.Lock()
	a.auditLast = ""
	a.auditMu.Unlock()
	a.audit(u, ip, "backup_restore", in.Key, counts)
	a.acl.invalidate()
	commercialCache.reset()
	planCache.Lock()
	clear(planCache.m)
	planCache.Unlock()
	a.direct.apply()
	a.tgSync()
	notes := append(restoreNotes(f, same, f.autoBuyOn(), a.portal().AutoBuy, late), a.restoredSites(r, before)...)
	writeJSON(w, 200, map[string]any{"ok": true, "counts": counts, "notes": notes, "message": "已恢复。请重新登录；建议执行 systemctl restart ollamadeck 让所有服务按新数据重启"})
}

// hBackupExport downloads an encrypted backup directly (no R2 needed).
func (a *App) hBackupExport(w http.ResponseWriter, r *http.Request) {
	if !a.requireTOTP(w, r) {
		return
	}
	var in struct {
		Pass string `json:"passphrase"`
	}
	readJSON(r, &in)
	if len(in.Pass) < 10 {
		writeErr(w, 400, "加密密码至少 10 位")
		return
	}
	plain, err := a.exportDB(false)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	data, err := sealBackup(plain, in.Pass)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "backup_export", "", nil)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=ollamadeck-"+time.Now().Format("20060102-150405")+".odkb")
	w.Write(data)
}
