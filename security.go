// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Guard: periodic checks on every device (heuristic malware / miner scan, SSH brute force),
// on the panel itself (API key abuse, panel login failures) and on device health
// (offline, disk / memory full). Findings are stored in security_events and pushed to
// the admins' Telegram accounts.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

type GuardSettings struct {
	Enabled       bool `json:"enabled"`
	IntervalMin   int  `json:"interval_min"`   // full scan interval
	SSHFailAlert  int  `json:"ssh_fail_alert"` // failed SSH logins from one IP in 24 h
	APIFailAlert  int  `json:"api_fail_alert"` // rejected API calls from one IP in 10 min
	DiskPct       int  `json:"disk_pct"`
	MemPct        int  `json:"mem_pct"`
	AlertMedium   bool `json:"alert_medium"` // also push medium findings
	AlertOffline  bool `json:"alert_offline"`
	AlertInfoScan bool `json:"alert_info"`
}

func (a *App) guardSettings() GuardSettings {
	s := GuardSettings{Enabled: true, IntervalMin: 15, SSHFailAlert: 30, APIFailAlert: 60, DiskPct: 90, MemPct: 95, AlertMedium: true, AlertOffline: true}
	a.getSettingJSON("guard", &s)
	if s.IntervalMin < 5 {
		s.IntervalMin = 5
	}
	return s
}

// secEvent stores a finding unless the same one (by key) was recorded in the last 24 h.
// Returns true if it is new.
func (a *App) secEvent(dev int64, f Finding) bool { return a.secEventPush(dev, f, true) }

func (a *App) secEventPush(dev int64, f Finding, push bool) bool {
	key := f.Key
	if key == "" {
		key = f.Kind + ":" + f.Title + ":" + f.Detail
	}
	if len(key) > 500 {
		key = key[:500]
	}
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM security_events WHERE ekey=? AND device_id=? AND ts>?`, key, dev, time.Now().Add(-24*time.Hour).Unix()).Scan(&n)
	if n > 0 {
		return false
	}
	a.db.Exec(`INSERT INTO security_events(ts,device_id,level,kind,title,detail,ekey) VALUES(?,?,?,?,?,?,?)`, time.Now().Unix(), dev, f.Level, f.Kind, f.Title, f.Detail, key)
	gs := a.guardSettings()
	if push && (f.Level == "high" || (f.Level == "medium" && gs.AlertMedium) || (f.Level == "info" && gs.AlertInfoScan)) {
		name := "面板"
		if d, err := a.devices.get(dev); err == nil {
			name = d.Name
		}
		icon := map[string]string{"high": "🚨", "medium": "⚠️", "info": "ℹ️"}[f.Level]
		a.alert(fmt.Sprintf("%s [%s] %s\n%s", icon, name, f.Title, f.Detail))
	}
	return true
}

func (a *App) runSecScan(ctx context.Context, dev int64) (map[string]any, error) {
	var res struct {
		Findings []Finding `json:"findings"`
		ClamAV   bool      `json:"clamav"`
	}
	if err := a.sysopJSON(ctx, dev, "sec.scan", fsArgs{}, &res); err != nil {
		return nil, err
	}
	newN := 0
	for _, f := range res.Findings {
		if f.Kind == "listen" && f.Level == "info" {
			continue // shown on the page, not worth an event
		}
		if f.Kind == "tmp_exe" && (strings.Contains(f.Detail, "ollamadeck") || strings.Contains(f.Detail, "helper sysop")) {
			continue
		}
		if a.secEvent(dev, f) {
			newN++
		}
	}
	gs := a.guardSettings()
	var att struct {
		Failures int `json:"ssh_failures"`
		Top      []struct {
			IP    string `json:"ip"`
			Count int    `json:"count"`
		} `json:"top_ips"`
	}
	if a.sysopJSON(ctx, dev, "sec.attacks", fsArgs{}, &att) == nil {
		for _, t := range att.Top {
			if gs.SSHFailAlert > 0 && t.Count >= gs.SSHFailAlert {
				a.secEvent(dev, Finding{Level: "medium", Kind: "ssh_bruteforce", Title: "SSH 暴力破解尝试", Detail: fmt.Sprintf("%s 在 24 小时内登录失败 %d 次（建议改用密钥登录、关闭密码登录或安装 fail2ban）", t.IP, t.Count), Key: "sshbf:" + t.IP + ":" + time.Now().Format("2006-01-02")})
			}
		}
	}
	return map[string]any{"findings": res.Findings, "clamav": res.ClamAV, "new": newN, "attacks": att}, nil
}

// guardLoop: health every minute, full scan every IntervalMin.
func (a *App) guardLoop(ctx context.Context) {
	var lastScan time.Time
	online := map[int64]bool{}
	var mu sync.Mutex
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		gs := a.guardSettings()
		if !gs.Enabled {
			continue
		}
		devs, _ := a.devices.list()
		for _, d := range devs {
			if !d.Enabled {
				continue
			}
			st := a.devices.getStatus(d.ID)
			if st == nil {
				continue
			}
			mu.Lock()
			was, seen := online[d.ID]
			online[d.ID] = st.Online
			mu.Unlock()
			if seen && was && !st.Online && gs.AlertOffline {
				a.secEvent(d.ID, Finding{Level: "medium", Kind: "offline", Title: "设备离线", Detail: st.Error, Key: "offline:" + time.Now().Format("2006-01-02T15")})
			}
			if seen && !was && st.Online && gs.AlertOffline {
				a.alert("✅ [" + d.Name + "] 设备恢复在线")
			}
			if i := st.Info; i != nil {
				if i.DiskTot > 0 && gs.DiskPct > 0 && i.DiskUsed/i.DiskTot*100 >= float64(gs.DiskPct) {
					a.secEvent(d.ID, Finding{Level: "medium", Kind: "disk", Title: "磁盘空间不足", Detail: fmt.Sprintf("已用 %.0f%%", i.DiskUsed/i.DiskTot*100), Key: "disk:" + time.Now().Format("2006-01-02")})
				}
				if i.MemTotal > 0 && gs.MemPct > 0 && i.MemUsed/i.MemTotal*100 >= float64(gs.MemPct) {
					a.secEvent(d.ID, Finding{Level: "medium", Kind: "mem", Title: "内存快用完了", Detail: fmt.Sprintf("已用 %.0f%%", i.MemUsed/i.MemTotal*100), Key: "mem:" + time.Now().Format("2006-01-02T15")})
				}
			}
		}
		a.checkAPIAbuse(gs)
		if inspectRunning.CompareAndSwap(false, true) {
			go func() { defer inspectRunning.Store(false); a.inspectDue(ctx, devs) }()
		}
		if time.Since(lastScan) >= time.Duration(gs.IntervalMin)*time.Minute {
			lastScan = time.Now()
			for _, d := range devs {
				if !d.Enabled {
					continue
				}
				if st := a.devices.getStatus(d.ID); d.Kind == "ssh" && (st == nil || !st.Online) {
					continue
				}
				c, cancel := context.WithTimeout(ctx, 2*time.Minute)
				if _, err := a.runSecScan(c, d.ID); err != nil {
					log.Printf("guard scan %s: %v", d.Name, err)
				}
				cancel()
			}
		}
	}
}

// checkAPIAbuse: many rejected API calls / panel logins from one IP in 10 minutes.
func (a *App) checkAPIAbuse(gs GuardSettings) {
	if gs.APIFailAlert <= 0 {
		return
	}
	since := time.Now().Add(-10 * time.Minute).Unix()
	rows, err := a.db.Query(`SELECT client_ip, COUNT(*) FROM request_logs WHERE ts>? AND status IN (401,403) GROUP BY client_ip HAVING COUNT(*)>=?`, since, gs.APIFailAlert)
	if err == nil {
		for rows.Next() {
			var ip string
			var n int
			rows.Scan(&ip, &n)
			a.secEvent(0, Finding{Level: "medium", Kind: "api_abuse", Title: "API 被大量拒绝的请求", Detail: fmt.Sprintf("%s 在 10 分钟内有 %d 次请求被拒（密钥无效或不在白名单）。可以在「IP 访问控制」里封禁", ip, n), Key: "apiabuse:" + ip + ":" + time.Now().Format("2006-01-02T15")})
		}
		rows.Close()
	}
	rows, err = a.db.Query(`SELECT ip, COUNT(*) FROM audit_logs WHERE ts>? AND action='login_failed' GROUP BY ip HAVING COUNT(*)>=5`, since)
	if err == nil {
		for rows.Next() {
			var ip string
			var n int
			rows.Scan(&ip, &n)
			a.secEvent(0, Finding{Level: "high", Kind: "panel_bruteforce", Title: "面板登录被反复尝试", Detail: fmt.Sprintf("%s 在 10 分钟内登录失败 %d 次（已按频率自动限制）", ip, n), Key: "panelbf:" + ip + ":" + time.Now().Format("2006-01-02T15")})
		}
		rows.Close()
	}
}

func (a *App) hGuardGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.guardSettings())
}

func (a *App) hGuardSave(w http.ResponseWriter, r *http.Request) {
	var s GuardSettings
	if err := readJSON(r, &s); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	b, _ := json.Marshal(s)
	a.setSetting("guard", string(b))
	writeJSON(w, 200, map[string]any{"ok": true})
}
