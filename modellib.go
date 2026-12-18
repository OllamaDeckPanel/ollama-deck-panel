package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------- models marked as unsuitable for a device (kept after the model is deleted) ----------

type ModelMark struct {
	ID        int64  `json:"id"`
	DeviceID  int64  `json:"device_id"`
	Device    string `json:"device"`
	Model     string `json:"model"`
	Reason    string `json:"reason"`
	Note      string `json:"note"`
	Auto      bool   `json:"auto"`
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
}

func (a *App) modelMarks(dev int64) []ModelMark {
	q := `SELECT m.id,m.device_id,COALESCE(d.name,'(已删除的设备)'),m.model,m.reason,m.note,m.auto,m.created_by,m.created_at FROM model_marks m LEFT JOIN devices d ON d.id=m.device_id`
	var args []any
	if dev > 0 {
		q += ` WHERE m.device_id=?`
		args = append(args, dev)
	}
	q += ` ORDER BY m.created_at DESC`
	out := []ModelMark{}
	rows, err := a.db.Query(q, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m ModelMark
		rows.Scan(&m.ID, &m.DeviceID, &m.Device, &m.Model, &m.Reason, &m.Note, &m.Auto, &m.CreatedBy, &m.CreatedAt)
		out = append(out, m)
	}
	return out
}

func (a *App) markFor(dev int64, model string) *ModelMark {
	for _, m := range a.modelMarks(dev) {
		if m.Model == normModel(model) {
			return &m
		}
	}
	return nil
}

func (a *App) setMark(dev int64, model, reason, note, by string, auto bool) error {
	_, err := a.db.Exec(`INSERT INTO model_marks(device_id,model,reason,note,auto,created_by,created_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(device_id,model) DO UPDATE SET reason=excluded.reason, note=excluded.note, auto=excluded.auto, created_by=excluded.created_by, created_at=excluded.created_at`,
		dev, normModel(model), reason, note, b2i(auto), by, time.Now().Unix())
	return err
}

// autoMark records a bench result that shows the model can't run on this device at all
// (every question failed for a reason that won't go away by retrying). A person's own mark wins.
func (a *App) autoMark(dev int64, model, reason string) {
	if m := a.markFor(dev, model); m != nil && !m.Auto {
		return
	}
	a.setMark(dev, model, reason, "自动测试全部失败，自动标记。确认没问题可以取消标记", "自动测试", true)
}

// unsuitableReason maps a bench failure to a mark reason, or "" when it is not a property of the device.
func unsuitableReason(errMsg string) string {
	switch {
	case strings.HasPrefix(errMsg, "内存不足"):
		return "内存不足"
	case strings.HasPrefix(errMsg, "推理进程崩溃"):
		return "经常崩溃"
	case strings.HasPrefix(errMsg, "当前 Ollama 版本不支持"), strings.HasPrefix(errMsg, "模型的分词器或对话模板"):
		return "不兼容 / 报错"
	case strings.HasPrefix(errMsg, "超时"):
		return "太慢"
	}
	return ""
}

// pullBlocked answers 409 when the model was marked unsuitable for the device and the caller did not insist.
func (a *App) pullBlocked(w http.ResponseWriter, r *http.Request, dev *Device, model string) bool {
	if r.URL.Query().Get("force") == "1" || dev == nil || model == "" {
		return false
	}
	m := a.markFor(dev.ID, model)
	if m == nil {
		return false
	}
	msg := fmt.Sprintf("%s 在 %s 上被标记为不适合：%s", m.Model, dev.Name, m.Reason)
	if m.Note != "" {
		msg += "（" + m.Note + "）"
	}
	writeJSON(w, 409, map[string]any{"error": msg + "。确定还要安装吗？", "mark": m, "need_force": true})
	return true
}

func (a *App) hMarks(w http.ResponseWriter, r *http.Request) {
	dev, _ := strconv.ParseInt(r.URL.Query().Get("device"), 10, 64)
	writeJSON(w, 200, a.modelMarks(dev))
}

func (a *App) hSetMark(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device int64  `json:"device"`
		Model  string `json:"model"`
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Model) == "" || in.Device == 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	if _, err := a.devices.get(in.Device); err != nil {
		writeErr(w, 404, "设备不存在")
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" {
		in.Reason = "其它"
	}
	if len(in.Note) > 2000 {
		writeErr(w, 400, "备注太长")
		return
	}
	u := currentUser(r)
	if err := a.setMark(in.Device, in.Model, in.Reason, strings.TrimSpace(in.Note), u.Username, false); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "model_mark", in.Model, map[string]any{"device": in.Device, "reason": in.Reason})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hDelMark(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.db.Exec(`DELETE FROM model_marks WHERE id=?`, id)
	a.audit(currentUser(r), panelIP(r), "model_unmark", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 常用模型库: names kept for quick installs on any device ----------

type LibModel struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Note    string `json:"note"`
	Tags    string `json:"tags"`
	Created int64  `json:"created_at"`
}

func (a *App) hLibrary(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT id,name,note,tags,created_at FROM model_library ORDER BY name`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []LibModel{}
	for rows.Next() {
		var m LibModel
		rows.Scan(&m.ID, &m.Name, &m.Note, &m.Tags, &m.Created)
		out = append(out, m)
	}
	writeJSON(w, 200, map[string]any{"models": out, "marks": a.modelMarks(0)})
}

func (a *App) hLibrarySave(w http.ResponseWriter, r *http.Request) {
	var in LibModel
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	name, err := normalizePullName(in.Name)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Note, in.Tags = strings.TrimSpace(in.Note), strings.TrimSpace(in.Tags)
	if id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64); id > 0 {
		_, err = a.db.Exec(`UPDATE model_library SET name=?, note=?, tags=? WHERE id=?`, name, in.Note, in.Tags, id)
	} else {
		_, err = a.db.Exec(`INSERT INTO model_library(name,note,tags,created_at) VALUES(?,?,?,?) ON CONFLICT(name) DO UPDATE SET note=excluded.note, tags=excluded.tags`,
			name, in.Note, in.Tags, time.Now().Unix())
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "library_save", name, nil)
	writeJSON(w, 200, map[string]any{"ok": true, "name": name})
}

func (a *App) hLibraryDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.db.Exec(`DELETE FROM model_library WHERE id=?`, id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hLibraryInstall pulls the given models on the given devices, skipping ones already installed
// and (unless force) ones marked unsuitable for that device.
func (a *App) hLibraryInstall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Models  []string `json:"models"`
		Devices []int64  `json:"devices"`
		Force   bool     `json:"force"`
	}
	if err := readJSON(r, &in); err != nil || len(in.Models) == 0 || len(in.Devices) == 0 {
		writeErr(w, 400, "请选择模型和设备")
		return
	}
	type result struct {
		Device string `json:"device"`
		Model  string `json:"model"`
		Status string `json:"status"` // started | installed | marked | offline | error
		Detail string `json:"detail,omitempty"`
	}
	var out []result
	for _, id := range in.Devices {
		d, err := a.devices.get(id)
		if err != nil {
			continue
		}
		st := a.devices.getStatus(id)
		have := map[string]bool{}
		for _, m := range st.Models {
			have[normModel(m)] = true
		}
		for _, name := range in.Models {
			name, err := normalizePullName(name)
			if err != nil {
				out = append(out, result{d.Name, name, "error", err.Error()})
				continue
			}
			switch {
			case !st.Online:
				out = append(out, result{d.Name, name, "offline", "设备离线"})
			case have[normModel(name)]:
				out = append(out, result{d.Name, name, "installed", "已安装"})
			default:
				if m := a.markFor(id, name); m != nil && !in.Force {
					out = append(out, result{d.Name, name, "marked", "标记为不适合：" + m.Reason + ifNote(m.Note)})
					continue
				}
				c, err := a.devices.client(id)
				if err != nil {
					out = append(out, result{d.Name, name, "error", err.Error()})
					continue
				}
				a.startPull(c, d, name)
				out = append(out, result{d.Name, name, "started", "开始拉取"})
			}
		}
	}
	a.audit(currentUser(r), panelIP(r), "library_install", strings.Join(in.Models, ","), map[string]any{"devices": in.Devices})
	writeJSON(w, 200, map[string]any{"results": out})
}

func ifNote(n string) string {
	if n == "" {
		return ""
	}
	return "（" + n + "）"
}

func (a *App) libRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/models/marks", "admin", a.hMarks)
	api("POST /panel/api/models/marks", "admin", a.hSetMark)
	api("DELETE /panel/api/models/marks/{id}", "admin", a.hDelMark)
	api("GET /panel/api/library", "admin", a.hLibrary)
	api("POST /panel/api/library", "admin", a.hLibrarySave)
	api("PUT /panel/api/library/{id}", "admin", a.hLibrarySave)
	api("DELETE /panel/api/library/{id}", "admin", a.hLibraryDelete)
	api("POST /panel/api/library/install", "admin", a.hLibraryInstall)
}
