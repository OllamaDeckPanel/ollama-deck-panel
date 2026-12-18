// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Vast.ai: search GPU offers within the admin's budget / regions / GPU models, and after the
// admin confirms an offer, rent it, attach the panel's SSH key, add it as a device, install
// Ollama, pull the chosen models and (optionally) open a direct entry.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type VastSettings struct {
	APIKeyEnc      string   `json:"api_key_enc,omitempty"`
	HasKey         bool     `json:"has_key"`
	MaxDPH         float64  `json:"max_dph"`    // max $/hour for one instance
	BudgetDPH      float64  `json:"budget_dph"` // max $/hour for all instances rented by the panel
	Regions        []string `json:"regions"`    // country codes, e.g. US, JP; empty = anywhere
	GPUs           []string `json:"gpus"`       // e.g. "RTX 4090"; empty = any
	NumGPUs        int      `json:"num_gpus"`
	MinGPURAMGB    float64  `json:"min_gpu_ram_gb"`
	DiskGB         float64  `json:"disk_gb"`
	MinReliability float64  `json:"min_reliability"`
	MinInetDown    float64  `json:"min_inet_down"` // Mbps
	Image          string   `json:"image"`
	Models         []string `json:"models"` // pulled after setup
	GroupID        *int64   `json:"group_id"`
	Edge           bool     `json:"edge"` // open a quick-tunnel direct entry after setup
}

func (a *App) vastSettings() VastSettings {
	s := VastSettings{MaxDPH: 0.5, BudgetDPH: 2, NumGPUs: 1, MinGPURAMGB: 16, DiskGB: 60, MinReliability: 0.95, MinInetDown: 200, Image: "ubuntu:22.04", Regions: []string{}, GPUs: []string{}, Models: []string{}}
	a.getSettingJSON("vast", &s)
	s.HasKey = s.APIKeyEnc != ""
	if s.Image == "" {
		s.Image = "ubuntu:22.04"
	}
	return s
}

func vastBase() string {
	return strings.TrimRight(env("OLLAMADECK_VAST_API", "https://console.vast.ai/api/v0"), "/")
}

func (a *App) vastCall(ctx context.Context, method, path string, body any, out any) error {
	s := a.vastSettings()
	if s.APIKeyEnc == "" {
		return errors.New("还没有设置 Vast.ai API Key")
	}
	key, err := a.decrypt(s.APIKeyEnc)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, vastBase()+path, rd)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	cl := &http.Client{Timeout: 60 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Vast.ai 失败: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		msg := e.Msg
		if msg == "" {
			msg = e.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
			if len(msg) > 200 {
				msg = msg[:200]
			}
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			msg = "API Key 无效或没有权限: " + msg
		}
		return fmt.Errorf("Vast.ai %d: %s", resp.StatusCode, msg)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

type VastOffer struct {
	ID          int64   `json:"id"`
	GPUName     string  `json:"gpu_name"`
	NumGPUs     int     `json:"num_gpus"`
	GPURAM      float64 `json:"gpu_ram"` // MB
	CPUCores    float64 `json:"cpu_cores_effective"`
	CPURAM      float64 `json:"cpu_ram"` // MB
	DiskSpace   float64 `json:"disk_space"`
	DPH         float64 `json:"dph_total"`
	Geolocation string  `json:"geolocation"`
	Reliability float64 `json:"reliability2"`
	InetDown    float64 `json:"inet_down"`
	InetUp      float64 `json:"inet_up"`
	DLPerf      float64 `json:"dlperf"`
	CUDA        float64 `json:"cuda_max_good"`
	Verified    bool    `json:"verified"`
	MachineID   int64   `json:"machine_id"`
}

func regionMatch(geo string, regions []string) bool {
	if len(regions) == 0 {
		return true
	}
	geo = strings.ToUpper(geo)
	cc := geo
	if i := strings.LastIndex(geo, ","); i >= 0 {
		cc = strings.TrimSpace(geo[i+1:])
	}
	for _, r := range regions {
		r = strings.ToUpper(strings.TrimSpace(r))
		if r != "" && (cc == r || strings.Contains(geo, r)) {
			return true
		}
	}
	return false
}

func (a *App) vastSpending() (float64, int) {
	var dph float64
	var n int
	a.db.QueryRow(`SELECT COALESCE(SUM(dph),0), COUNT(*) FROM vast_rentals WHERE state NOT IN ('destroyed','failed')`).Scan(&dph, &n)
	return dph, n
}

func (a *App) vastSearch(ctx context.Context, s VastSettings) ([]VastOffer, error) {
	q := map[string]any{
		"verified": map[string]any{"eq": true}, "external": map[string]any{"eq": false},
		"rentable": map[string]any{"eq": true}, "rented": map[string]any{"eq": false},
		"num_gpus":    map[string]any{"gte": max(1, s.NumGPUs)},
		"gpu_ram":     map[string]any{"gte": s.MinGPURAMGB * 1000},
		"disk_space":  map[string]any{"gte": s.DiskGB},
		"reliability": map[string]any{"gte": s.MinReliability},
		"inet_down":   map[string]any{"gte": s.MinInetDown},
		"order":       [][]string{{"dph_total", "asc"}},
		"type":        "on-demand", "limit": 300, "allocated_storage": s.DiskGB,
	}
	if s.MaxDPH > 0 {
		q["dph_total"] = map[string]any{"lte": s.MaxDPH}
	}
	if len(s.GPUs) > 0 {
		q["gpu_name"] = map[string]any{"in": s.GPUs}
	}
	var res struct {
		Offers []VastOffer `json:"offers"`
	}
	if err := a.vastCall(ctx, "POST", "/bundles/", q, &res); err != nil {
		return nil, err
	}
	out := []VastOffer{}
	for _, o := range res.Offers {
		if !regionMatch(o.Geolocation, s.Regions) {
			continue
		}
		if s.MaxDPH > 0 && o.DPH > s.MaxDPH {
			continue
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].DPH < out[j].DPH })
	if len(out) > 60 {
		out = out[:60]
	}
	return out, nil
}

type vastInstance struct {
	ID           int64                                  `json:"id"`
	ActualStatus string                                 `json:"actual_status"`
	CurState     string                                 `json:"cur_state"`
	StatusMsg    string                                 `json:"status_msg"`
	SSHHost      string                                 `json:"ssh_host"`
	SSHPort      int                                    `json:"ssh_port"`
	PublicIP     string                                 `json:"public_ipaddr"`
	Ports        map[string][]struct{ HostPort string } `json:"ports"`
	DPH          float64                                `json:"dph_total"`
	GPUName      string                                 `json:"gpu_name"`
	NumGPUs      int                                    `json:"num_gpus"`
	Label        string                                 `json:"label"`
	Geolocation  string                                 `json:"geolocation"`
}

// sshAddr prefers the direct port (faster for model traffic), else Vast's SSH proxy.
func (v *vastInstance) sshAddr() (string, int) {
	if v.PublicIP != "" {
		if p := v.Ports["22/tcp"]; len(p) > 0 {
			if n, _ := strconv.Atoi(p[0].HostPort); n > 0 {
				return strings.TrimSpace(v.PublicIP), n
			}
		}
	}
	return v.SSHHost, v.SSHPort
}

func (a *App) vastInstance(ctx context.Context, id int64) (*vastInstance, error) {
	var res struct {
		Instances *vastInstance `json:"instances"`
	}
	if err := a.vastCall(ctx, "GET", "/instances/"+strconv.FormatInt(id, 10)+"/?owner=me", nil, &res); err != nil {
		return nil, err
	}
	if res.Instances == nil {
		return nil, errors.New("实例不存在（可能已被销毁）")
	}
	return res.Instances, nil
}

type VastRentInput struct {
	OfferID int64    `json:"offer_id"`
	DPH     float64  `json:"dph"` // price the admin saw and confirmed
	GPU     string   `json:"gpu"`
	NumGPUs int      `json:"num_gpus"`
	Geo     string   `json:"geolocation"`
	Models  []string `json:"models"`
	GroupID *int64   `json:"group_id"`
	Edge    bool     `json:"edge"`
	Confirm bool     `json:"confirm"`
}

func (a *App) vastRent(ctx context.Context, in VastRentInput, by string, t *Task) error {
	logf := func(l string) { a.tasks.update(t, func(t *Task) { t.Message = l; t.Log = append(t.Log, l) }) }
	s := a.vastSettings()
	label := "ollamadeck-" + strings.ToLower(randString(5))
	mj, _ := json.Marshal(in.Models)
	rid, err := a.db.Insert(`INSERT INTO vast_rentals(offer_id,label,gpu,num_gpus,geolocation,dph,state,models,created_by,created_at) VALUES(?,?,?,?,?,?,'creating',?,?,?)`,
		in.OfferID, label, in.GPU, in.NumGPUs, in.Geo, in.DPH, string(mj), by, time.Now().Unix())
	if err != nil {
		return err
	}
	fail := func(err error) error {
		a.db.Exec(`UPDATE vast_rentals SET state='failed', error=? WHERE id=?`, err.Error(), rid)
		return err
	}
	logf(fmt.Sprintf(">>> 租用 Vast 机器 #%d（%s ×%d，%s，$%.3f/小时）", in.OfferID, in.GPU, in.NumGPUs, in.Geo, in.DPH))
	body := map[string]any{
		"client_id": "me", "image": s.Image, "disk": s.DiskGB, "label": label,
		"runtype": "ssh_direc ssh_proxy",
		"onstart": "env | grep -v '^_' >> /etc/environment; touch /root/onstart.sh",
	}
	var created struct {
		Success     bool  `json:"success"`
		NewContract int64 `json:"new_contract"`
	}
	if err := a.vastCall(ctx, "PUT", "/asks/"+strconv.FormatInt(in.OfferID, 10)+"/", body, &created); err != nil {
		return fail(fmt.Errorf("租用失败（这台机器可能刚被别人租走，重新搜索换一台）: %w", err))
	}
	if created.NewContract == 0 {
		return fail(errors.New("Vast.ai 没有返回实例编号"))
	}
	iid := created.NewContract
	a.db.Exec(`UPDATE vast_rentals SET instance_id=?, state='starting' WHERE id=?`, iid, rid)
	logf(fmt.Sprintf(">>> 实例 %d 已创建，开始计费，等待开机", iid))

	pub := strings.TrimSpace(a.devices.pubKey)
	for i := 0; i < 5; i++ {
		if err = a.vastCall(ctx, "POST", "/instances/"+strconv.FormatInt(iid, 10)+"/ssh/", map[string]any{"ssh_key": pub}, nil); err == nil {
			break
		}
		time.Sleep(5 * time.Second)
	}
	if err != nil {
		return fail(fmt.Errorf("给实例添加面板 SSH 公钥失败: %w", err))
	}
	logf(">>> 已添加面板 SSH 公钥")

	var inst *vastInstance
	deadline := time.Now().Add(30 * time.Minute)
	last := ""
	for {
		if ctx.Err() != nil {
			return fail(errors.New("已取消（实例仍在 Vast 上计费，请在列表里销毁）"))
		}
		inst, err = a.vastInstance(ctx, iid)
		if err == nil {
			h, p := inst.sshAddr()
			msg := inst.ActualStatus + " " + strings.TrimSpace(inst.StatusMsg)
			if msg != last {
				logf(">>> 状态: " + msg)
				last = msg
			}
			if inst.ActualStatus == "running" && h != "" && p > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			return fail(errors.New("30 分钟内没有开机（镜像下载太慢或机器故障），请在列表里销毁后换一台"))
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
	host, port := inst.sshAddr()
	logf(fmt.Sprintf(">>> 已开机，SSH %s:%d", host, port))

	name := fmt.Sprintf("vast-%d", iid)
	note := fmt.Sprintf("Vast.ai 实例 %d · %s ×%d · %s · $%.3f/小时", iid, in.GPU, in.NumGPUs, in.Geo, in.DPH)
	devID, err := a.db.Insert(`INSERT INTO devices(name,kind,host,port,username,auth,secret_enc,group_id,ollama_port,enabled,note,created_at,vast_id,vast_dph) VALUES(?,'ssh',?,?,'root','manager_key','',?,11434,1,?,?,?,?)`,
		name, host, port, in.GroupID, note, time.Now().Unix(), iid, in.DPH)
	if err != nil {
		return fail(err)
	}
	a.db.Exec(`UPDATE vast_rentals SET device_id=?, state='setup' WHERE id=?`, devID, rid)

	// SSH can lag a bit behind "running"
	var connErr error
	for i := 0; i < 24; i++ {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		connErr = a.devices.exec(c, devID, "echo ok", nil)
		cancel()
		if connErr == nil {
			break
		}
		a.devices.reset(devID)
		time.Sleep(10 * time.Second)
	}
	if connErr != nil {
		return fail(fmt.Errorf("SSH 连不上: %w", connErr))
	}
	logf(">>> SSH 已连接，安装 Ollama")
	if err := a.devices.exec(ctx, devID, ollamaSetupScript(11434, "install"), logf); err != nil {
		return fail(fmt.Errorf("安装 Ollama 失败: %w", err))
	}
	d, _ := a.devices.get(devID)
	rctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	a.devices.refresh(rctx, d, true)
	cancel()
	if c, err := a.devices.client(devID); err == nil {
		for _, m := range in.Models {
			if m = strings.TrimSpace(m); m != "" {
				logf(">>> 开始拉取模型 " + m + "（进度见任务列表）")
				a.startPull(c, d, m)
			}
		}
	}
	if in.Edge {
		logf(">>> 开启直连入口（临时隧道）")
		if err := a.edgeDeploy(ctx, d, EdgeInput{Mode: "quick"}, logf); err != nil {
			logf(">>> 直连入口开启失败（不影响通过面板使用）: " + err.Error())
		}
	}
	a.db.Exec(`UPDATE vast_rentals SET state='ready', error='' WHERE id=?`, rid)
	logf(">>> 完成：设备 " + name + " 已加入面板")
	return nil
}

// ---------- HTTP ----------

func (a *App) hVastGet(w http.ResponseWriter, r *http.Request) {
	s := a.vastSettings()
	s.APIKeyEnc = ""
	spend, n := a.vastSpending()
	out := map[string]any{"settings": s, "spend_dph": spend, "active": n}
	if s.HasKey && r.URL.Query().Get("credit") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		var u map[string]any
		if err := a.vastCall(ctx, "GET", "/users/current/", nil, &u); err == nil {
			out["credit"] = u["credit"]
			out["balance"] = u["balance"]
		} else {
			out["credit_error"] = err.Error()
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hVastSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		VastSettings
		APIKey *string `json:"api_key"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	cur := a.vastSettings()
	s := in.VastSettings
	s.APIKeyEnc = cur.APIKeyEnc
	if in.APIKey != nil {
		k := strings.TrimSpace(*in.APIKey)
		if k == "" {
			s.APIKeyEnc = ""
		} else {
			s.APIKeyEnc, _ = a.encrypt(k)
		}
	}
	if s.MaxDPH < 0 || s.BudgetDPH < 0 || s.DiskGB < 10 {
		writeErr(w, 400, "预算不能为负数，磁盘至少 10 GB")
		return
	}
	s.HasKey = false
	a.setSettingJSON("vast", s)
	a.audit(currentUser(r), panelIP(r), "vast_settings", "", nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hVastSearch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	s := a.vastSettings()
	offers, err := a.vastSearch(ctx, s)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	spend, _ := a.vastSpending()
	writeJSON(w, 200, map[string]any{"offers": offers, "spend_dph": spend, "budget_dph": s.BudgetDPH})
}

func (a *App) hVastRent(w http.ResponseWriter, r *http.Request) {
	var in VastRentInput
	if err := readJSON(r, &in); err != nil || in.OfferID == 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	if !in.Confirm {
		writeErr(w, 400, "需要管理员确认")
		return
	}
	s := a.vastSettings()
	if s.MaxDPH > 0 && in.DPH > s.MaxDPH+1e-9 {
		writeErr(w, 400, fmt.Sprintf("单台价格 $%.3f/小时 超过上限 $%.3f", in.DPH, s.MaxDPH))
		return
	}
	spend, _ := a.vastSpending()
	if s.BudgetDPH > 0 && spend+in.DPH > s.BudgetDPH+1e-9 {
		writeErr(w, 400, fmt.Sprintf("超出总预算：已在用 $%.3f/小时，加上这台 $%.3f，超过预算 $%.3f/小时", spend, in.DPH, s.BudgetDPH))
		return
	}
	if len(in.Models) == 0 {
		in.Models = s.Models
	}
	if in.GroupID == nil {
		in.GroupID = s.GroupID
	}
	u := currentUser(r)
	t := a.tasks.start("device", fmt.Sprintf("租用 Vast %s ×%d", in.GPU, in.NumGPUs), func(ctx context.Context, t *Task) error {
		// the rental outlives the HTTP request and the task's cancel button stops only the waiting
		return a.vastRent(ctx, in, u.Username, t)
	})
	a.audit(u, panelIP(r), "vast_rent", strconv.FormatInt(in.OfferID, 10), map[string]any{"dph": in.DPH, "gpu": in.GPU})
	writeJSON(w, 202, t)
}

type VastRental struct {
	ID         int64   `json:"id"`
	InstanceID int64   `json:"instance_id"`
	OfferID    int64   `json:"offer_id"`
	Label      string  `json:"label"`
	GPU        string  `json:"gpu"`
	NumGPUs    int     `json:"num_gpus"`
	Geo        string  `json:"geolocation"`
	DPH        float64 `json:"dph"`
	State      string  `json:"state"`
	DeviceID   *int64  `json:"device_id"`
	Error      string  `json:"error"`
	CreatedBy  string  `json:"created_by"`
	CreatedAt  int64   `json:"created_at"`
	EndedAt    int64   `json:"ended_at"`
	Live       string  `json:"live,omitempty"`
}

func (a *App) listRentals() ([]VastRental, error) {
	rows, err := a.db.Query(`SELECT id,instance_id,offer_id,label,gpu,num_gpus,geolocation,dph,state,device_id,error,created_by,created_at,ended_at FROM vast_rentals ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VastRental{}
	for rows.Next() {
		var v VastRental
		if err := rows.Scan(&v.ID, &v.InstanceID, &v.OfferID, &v.Label, &v.GPU, &v.NumGPUs, &v.Geo, &v.DPH, &v.State, &v.DeviceID, &v.Error, &v.CreatedBy, &v.CreatedAt, &v.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (a *App) hVastRentals(w http.ResponseWriter, r *http.Request) {
	l, err := a.listRentals()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"rentals": l})
}

func (a *App) hVastAction(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	var v VastRental
	var dev *int64
	err := a.db.QueryRow(`SELECT id,instance_id,state,device_id FROM vast_rentals WHERE id=?`, id).Scan(&v.ID, &v.InstanceID, &v.State, &dev)
	if err != nil {
		writeErr(w, 404, "记录不存在")
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	readJSON(r, &in)
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	iid := strconv.FormatInt(v.InstanceID, 10)
	switch in.Action {
	case "stop", "start":
		if v.InstanceID == 0 {
			writeErr(w, 400, "实例还没创建")
			return
		}
		state := map[string]string{"stop": "stopped", "start": "running"}[in.Action]
		if err := a.vastCall(ctx, "PUT", "/instances/"+iid+"/", map[string]any{"state": state}, nil); err != nil {
			writeErr(w, 502, err.Error())
			return
		}
		ns := map[string]string{"stop": "stopped", "start": "ready"}[in.Action]
		a.db.Exec(`UPDATE vast_rentals SET state=? WHERE id=?`, ns, id)
		if dev != nil {
			a.db.Exec(`UPDATE devices SET enabled=? WHERE id=?`, b2i(in.Action == "start"), *dev)
			a.devices.reset(*dev)
		}
	case "destroy":
		if v.InstanceID != 0 {
			if err := a.vastCall(ctx, "DELETE", "/instances/"+iid+"/", map[string]any{}, nil); err != nil && !strings.Contains(err.Error(), "404") {
				writeErr(w, 502, err.Error())
				return
			}
		}
		a.db.Exec(`UPDATE vast_rentals SET state='destroyed', ended_at=? WHERE id=?`, time.Now().Unix(), id)
		if dev != nil {
			if d, err := a.devices.get(*dev); err == nil {
				a.edgeDeleteCFTunnel(ctx, d, func(string) {})
			}
			a.devices.reset(*dev)
			a.db.Exec(`DELETE FROM devices WHERE id=?`, *dev)
			a.db.Exec(`DELETE FROM model_stats WHERE device_id=?`, *dev)
		}
	case "forget": // failed / destroyed records
		a.db.Exec(`DELETE FROM vast_rentals WHERE id=? AND state IN ('failed','destroyed')`, id)
	default:
		writeErr(w, 400, "未知操作")
		return
	}
	a.audit(currentUser(r), panelIP(r), "vast_"+in.Action, iid, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// vastLoop follows rented instances: SSH address changes after a restart, and instances
// destroyed on the Vast website.
func (a *App) vastLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Minute):
		}
		if !a.vastSettings().HasKey {
			continue
		}
		l, _ := a.listRentals()
		for _, v := range l {
			if v.InstanceID == 0 || v.State == "destroyed" || v.State == "failed" || v.State == "creating" || v.State == "starting" {
				continue
			}
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			inst, err := a.vastInstance(c, v.InstanceID)
			cancel()
			if err != nil {
				if strings.Contains(err.Error(), "不存在") {
					log.Printf("vast: instance %d gone", v.InstanceID)
					a.db.Exec(`UPDATE vast_rentals SET state='destroyed', ended_at=?, error='在 Vast 网站上被销毁或到期' WHERE id=?`, time.Now().Unix(), v.ID)
					if v.DeviceID != nil {
						a.db.Exec(`UPDATE devices SET enabled=0 WHERE id=?`, *v.DeviceID)
					}
				}
				continue
			}
			if v.DeviceID != nil {
				h, p := inst.sshAddr()
				if d, err := a.devices.get(*v.DeviceID); err == nil && h != "" && (d.Host != h || d.Port != p) {
					a.db.Exec(`UPDATE devices SET host=?, port=?, host_key='' WHERE id=?`, h, p, d.ID)
					a.devices.reset(d.ID)
				}
			}
			if inst.DPH > 0 && inst.DPH != v.DPH {
				a.db.Exec(`UPDATE vast_rentals SET dph=? WHERE id=?`, inst.DPH, v.ID)
			}
		}
	}
}
