// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// backupApps returns constructors for the databases to test. PostgreSQL only runs when
// OLLAMADECK_TEST_PG is set to a server URL without a database name; every app gets its own database.
func backupApps(t *testing.T) map[string]func(*testing.T) *App {
	out := map[string]func(*testing.T) *App{"sqlite": newTestApp}
	if base := os.Getenv("OLLAMADECK_TEST_PG"); base != "" {
		out["postgres"] = func(t *testing.T) *App {
			t.Helper()
			adm, err := sql.Open("pgx", base+"/postgres")
			if err != nil {
				t.Fatal(err)
			}
			defer adm.Close()
			name := fmt.Sprintf("odk_test_%d", time.Now().UnixNano())
			if _, err := adm.Exec("CREATE DATABASE " + name); err != nil {
				t.Fatal(err)
			}
			app, err := NewApp(&Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", TunnelAddr: "127.0.0.1:0", DatabaseURL: base + "/" + name})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				app.db.Close()
				if adm, err := sql.Open("pgx", base+"/postgres"); err == nil {
					adm.Exec("DROP DATABASE " + name)
					adm.Close()
				}
			})
			return app
		}
	}
	return out
}

func mustExec(t *testing.T, a *App, q string, args ...any) {
	t.Helper()
	if _, err := a.db.Exec(q, args...); err != nil {
		t.Fatal(q, err)
	}
}

func count(a *App, q string, args ...any) (n int) {
	n = -1
	a.db.QueryRow(q, args...).Scan(&n)
	return
}

func exportFile(t *testing.T, a *App) *backupFile {
	t.Helper()
	b, err := a.exportDB(true)
	if err != nil {
		t.Fatal(err)
	}
	data, err := sealBackup(b, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	f, err := openBackup(data, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestEveryTableIsBackedUp(t *testing.T) {
	for _, m := range regexp.MustCompile(`CREATE TABLE IF NOT EXISTS (\w+)\(`).FindAllStringSubmatch(schema, -1) {
		if !slices.Contains(backupTables, m[1]) && !slices.Contains(notBackedUp, m[1]) {
			t.Errorf("table %s is neither in backupTables nor in notBackedUp", m[1])
		}
	}
}

func tableJSON(t *testing.T, a *App, table string) string {
	t.Helper()
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rows, err := readRows(tx, "SELECT * FROM "+table)
	if err != nil {
		t.Fatal(err)
	}
	return mustJSON(rows)
}

// Every column of every table survives a restore, also between SQLite and PostgreSQL.
func TestBackupKeepsEveryColumn(t *testing.T) {
	apps := backupApps(t)
	for from, newFrom := range apps {
		for to, newTo := range apps {
			t.Run(from+" to "+to, func(t *testing.T) {
				src, dst := newFrom(t), newTo(t)
				for _, table := range backupTables {
					rows, err := src.db.Query("SELECT * FROM " + table + " WHERE 1=0")
					if err != nil {
						t.Fatal(err)
					}
					types, _ := rows.ColumnTypes()
					rows.Close()
					var cols, ph []string
					var vals []any
					for _, c := range types {
						var v any = "文字 x"
						switch strings.ToUpper(c.DatabaseTypeName()) {
						case "INTEGER", "INT8":
							v = 1
						case "REAL", "FLOAT8":
							v = 2.25
						}
						cols, ph, vals = append(cols, c.Name()), append(ph, "?"), append(vals, v)
					}
					mustExec(t, src, "DELETE FROM "+table)
					mustExec(t, src, "INSERT INTO "+table+"("+strings.Join(cols, ",")+") VALUES("+strings.Join(ph, ",")+")", vals...)
				}
				f := exportFile(t, src)
				if _, err := dst.importDB(f); err != nil {
					t.Fatal(err)
				}
				for _, table := range backupTables {
					if a, b := tableJSON(t, src, table), tableJSON(t, dst, table); a != b || a == "[]" {
						t.Errorf("%s:\n%s\n%s", table, a, b)
					}
				}
			})
		}
	}
}

// seedCustomers adds two customers with an order, a login binding, automatic purchase and a company account each.
func seedCustomers(t *testing.T, a *App) {
	t.Helper()
	a.setSettingJSON("portal", PortalConfig{AutoBuy: true, TermsVersion: "7"})
	tok, _ := a.encrypt("saved-method")
	for i, name := range []string{"ann", "bob"} {
		uid, err := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES(?,'x','user',?)`, name, 100+i)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, a, `INSERT INTO user_identities(user_id,provider,subject,created_at) VALUES(?,'line',?,1)`, uid, "sub-"+name)
		mustExec(t, a, `INSERT INTO user_plans(user_id,product_name,starts_at,created_at) VALUES(?,'p',1,1)`, uid)
		mustExec(t, a, `INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,created_at,paid_at) VALUES(?,?,1,'p',10,'paid',1,1)`, uid, name)
		mustExec(t, a, `INSERT INTO auto_buy(user_id,status,token_enc) VALUES(?,'on',?)`, uid, tok)
		acc, err := a.db.Insert(`INSERT INTO billing_accounts(user_id,company,country,status,created_at,updated_at) VALUES(?,?,'JP','approved',1,1)`, uid, name)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, a, `INSERT INTO postpaid_statements(account_id,month,created_at) VALUES(?,'2026-11',1)`, acc)
	}
	mustExec(t, a, `INSERT INTO pay_channels(slug,file,enabled,created_at,updated_at) VALUES('epay','{}',1,1,1)`)
}

// oldBackup removes what version 0.10.0 left out.
func oldBackup(f *backupFile) *backupFile {
	for _, table := range []string{"user_identities", "orders", "pay_channels", "auto_buy", "billing_accounts", "postpaid_statements", "model_licenses", "request_logs"} {
		delete(f.Tables, table)
	}
	return f
}

func TestRestoreOldBackupKeepsCustomerData(t *testing.T) {
	for kind, newApp := range backupApps(t) {
		t.Run(kind, func(t *testing.T) {
			a := newApp(t)
			seedCustomers(t, a)
			f := oldBackup(exportFile(t, a))
			// cara signs up after the backup
			cara, _ := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('cara','x','user',300)`)
			mustExec(t, a, `INSERT INTO user_identities(user_id,provider,subject,created_at) VALUES(?,'line','sub-cara',1)`, cara)
			if _, err := a.importDB(f); err != nil {
				t.Fatal(err)
			}
			for table, want := range map[string]int{"users": 2, "user_identities": 2, "user_plans": 2, "orders": 2, "auto_buy": 2, "billing_accounts": 2, "postpaid_statements": 2, "pay_channels": 1} {
				if n := count(a, "SELECT COUNT(*) FROM "+table); n != want {
					t.Errorf("%s: %d rows, want %d", table, n, want)
				}
			}
			if n := count(a, `SELECT COUNT(*) FROM user_identities i JOIN users u ON u.id=i.user_id WHERE i.subject='sub-' || u.username`); n != 2 {
				t.Error("login bindings belong to the wrong users")
			}
			if id, _ := a.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('dan','x','user',400)`); id <= cara {
				t.Errorf("user id %d was given out before (cara had %d)", id, cara)
			}
		})
	}
}

func TestRestoreOldBackupOfAnotherInstall(t *testing.T) {
	for kind, newApp := range backupApps(t) {
		t.Run(kind, func(t *testing.T) {
			a, b := newApp(t), newApp(t)
			seedCustomers(t, a)
			seedCustomers(t, b)
			mustExec(t, b, `INSERT INTO request_logs(ts,user_id,api_key_id) VALUES(1,1,1)`)
			if _, err := b.importDB(oldBackup(exportFile(t, a))); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"user_identities", "orders", "auto_buy", "billing_accounts", "postpaid_statements"} {
				if n := count(b, "SELECT COUNT(*) FROM "+table); n != 0 {
					t.Errorf("%s: %d rows of other people left", table, n)
				}
			}
			if count(b, `SELECT COUNT(*) FROM request_logs WHERE user_id IS NULL AND api_key_id IS NULL`) != 1 || count(b, `SELECT COUNT(*) FROM pay_channels WHERE enabled=0`) != 1 {
				t.Error("logs or payment channels still active")
			}
		})
	}
}

func TestRestoreNewerBackupIsRefused(t *testing.T) {
	a := newTestApp(t)
	seedCustomers(t, a)
	f := exportFile(t, a)
	f.Tables["from_the_future"] = []map[string]any{{"id": 1}}
	if _, err := a.importDB(f); err == nil || count(a, `SELECT COUNT(*) FROM users`) != 2 {
		t.Fatal("must be refused without changes", err)
	}
}

// memS3 is a tiny S3 server.
func memS3(t *testing.T) string {
	objs := map[string][]byte{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "PUT":
			objs[r.URL.Path], _ = io.ReadAll(r.Body)
		case r.URL.Query().Get("list-type") != "":
			io.WriteString(w, "<ListBucketResult>")
			for k := range objs {
				io.WriteString(w, "<Contents><Key>"+strings.TrimPrefix(k, "/bkt/")+"</Key></Contents>")
			}
			io.WriteString(w, "</ListBucketResult>")
		default:
			w.Write(objs[r.URL.Path])
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The whole way through the panel: back up, lose data, restore, and the state before the restore can be restored too.
func TestRestoreThroughPanel(t *testing.T) {
	for kind, newApp := range backupApps(t) {
		t.Run(kind, func(t *testing.T) {
			a := newApp(t)
			seedCustomers(t, a)
			sec, _ := a.encrypt("sk")
			pass, _ := a.encrypt("correct horse battery")
			a.setSettingJSON("backup", BackupSettings{Endpoint: memS3(t), Bucket: "bkt", Region: "auto", AccessKey: "ak", SecretEnc: sec, PassEnc: pass, Prefix: "odk/"})
			hash := hashPassword("password1")
			mustExec(t, a, `INSERT INTO users(username,password_hash,role,created_at) VALUES('boss',?,'admin',1)`, hash)
			login := func() *tclient {
				c := newClient(t, a)
				if st, m, _ := c.do("POST", "/panel/api/auth/login", map[string]string{"username": "boss", "password": "password1"}); st != 200 {
					t.Fatal(st, m)
				}
				mustExec(t, a, `UPDATE sessions SET totp_at=?`, time.Now().Unix())
				return c
			}
			c := login()
			st, m, _ := c.do("POST", "/panel/api/backup/run", nil)
			if st != 200 {
				t.Fatal(st, m)
			}
			key := m["key"]
			// after the backup: one more paid order, and data is lost
			mustExec(t, a, `INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,created_at,paid_at) VALUES(1,'ann',1,'p',10,'paid',1,?)`, time.Now().Unix()+5)
			mustExec(t, a, `DELETE FROM user_identities`)
			mustExec(t, a, `DELETE FROM pay_channels`)
			time.Sleep(1100 * time.Millisecond) // backup names have a resolution of one second
			st, m, _ = c.do("POST", "/panel/api/backup/restore", map[string]any{"key": key, "confirm": "RESTORE"})
			if st != 200 {
				t.Fatal(st, m)
			}
			notes, _ := json.Marshal(m["notes"])
			if !strings.Contains(string(notes), "1 笔订单") || !strings.Contains(string(notes), "#3（ann）") || !strings.Contains(string(notes), "自动购买已暂停") || strings.Contains(string(notes), "旧版本") {
				t.Error(string(notes))
			}
			if count(a, `SELECT COUNT(*) FROM user_identities`) != 2 || count(a, `SELECT COUNT(*) FROM pay_channels`) != 1 || count(a, `SELECT COUNT(*) FROM orders`) != 2 {
				t.Error("customer data not restored")
			}
			if p := a.portal(); p.AutoBuy || p.TermsVersion != "7" {
				t.Error("automatic purchase must wait for the admin, and nothing else may change", p.AutoBuy, p.TermsVersion)
			}
			if tok, err := a.decrypt(a.autoBuy(1).TokenEnc); tok != "saved-method" {
				t.Error("saved payment method", err)
			}
			if st, _, _ := c.do("GET", "/panel/api/backup", nil); st != 401 {
				t.Error("old sessions must end", st)
			}
			// the copy made just before the restore brings the third order back
			cl, err := a.s3(a.backupSettings())
			if err != nil {
				t.Fatal(err)
			}
			objs, err := cl.list(t.Context(), "odk/")
			if err != nil || len(objs) != 2 {
				t.Fatal(objs, err)
			}
			time.Sleep(1100 * time.Millisecond)
			if st, m, _ := login().do("POST", "/panel/api/backup/restore", map[string]any{"key": objs[0].Key, "confirm": "RESTORE"}); st != 200 {
				t.Fatal(st, m)
			}
			if count(a, `SELECT COUNT(*) FROM orders`) != 3 || count(a, `SELECT COUNT(*) FROM user_identities`) != 0 {
				t.Error("the restore was not undone")
			}
		})
	}
}
