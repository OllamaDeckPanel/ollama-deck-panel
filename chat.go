// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
)

// Chat ("对话") storage. Every query is scoped by the logged-in user's id, so one user's
// conversations, profile (用户画像) and memories are never visible to or used for another user.

const (
	maxConversations = 200
	maxMemories      = 100
	maxConvBytes     = 4 << 20
)

// userContext is the text added to the system prompt of this user's own chats.
func (a *App) userContext(u *User) string {
	if u == nil {
		return ""
	}
	var profile string
	a.db.QueryRow(`SELECT profile FROM users WHERE id=?`, u.ID).Scan(&profile)
	var mems []string
	rows, err := a.db.Query(`SELECT content FROM memories WHERE user_id=? ORDER BY id`, u.ID)
	if err == nil {
		for rows.Next() {
			var c string
			rows.Scan(&c)
			mems = append(mems, c)
		}
		rows.Close()
	}
	profile = strings.TrimSpace(profile)
	if profile == "" && len(mems) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("以下是当前用户（" + u.Username + "）自己提供的背景信息，只适用于这位用户：\n")
	if profile != "" {
		b.WriteString("【用户画像】" + profile + "\n")
	}
	if len(mems) > 0 {
		b.WriteString("【记忆】\n")
		for _, m := range mems {
			b.WriteString("- " + m + "\n")
		}
	}
	return b.String()
}

type convSummary struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Model     string `json:"model"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func (a *App) hListConversations(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	rows, err := a.db.Query(`SELECT id,title,model,created_at,updated_at FROM conversations WHERE user_id=? ORDER BY updated_at DESC LIMIT 200`, u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []convSummary{}
	for rows.Next() {
		var c convSummary
		rows.Scan(&c.ID, &c.Title, &c.Model, &c.CreatedAt, &c.UpdatedAt)
		out = append(out, c)
	}
	writeJSON(w, 200, out)
}

func (a *App) hGetConversation(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var c convSummary
	var msgs string
	err := a.db.QueryRow(`SELECT id,title,model,created_at,updated_at,messages FROM conversations WHERE id=? AND user_id=?`, pathID(r), u.ID).
		Scan(&c.ID, &c.Title, &c.Model, &c.CreatedAt, &c.UpdatedAt, &msgs)
	if err != nil {
		writeErr(w, 404, "对话不存在")
		return
	}
	writeJSON(w, 200, map[string]any{"conversation": c, "messages": json.RawMessage(msgs)})
}

type convIn struct {
	Title    string            `json:"title"`
	Model    string            `json:"model"`
	Messages []json.RawMessage `json:"messages"`
}

func (a *App) hSaveConversation(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in convIn
	if err := readJSONLimit(r, &in, maxConvBytes+1024); err != nil {
		writeErr(w, 400, "对话太大，请新建一个对话")
		return
	}
	b, _ := json.Marshal(in.Messages)
	if in.Messages == nil {
		b = []byte("[]")
	}
	if len(b) > maxConvBytes {
		writeErr(w, 400, "对话太大（图片缩略图过多），请新建一个对话")
		return
	}
	title := strings.TrimSpace(in.Title)
	if r := []rune(title); len(r) > 60 {
		title = string(r[:60])
	}
	now := time.Now().Unix()
	id := pathID(r)
	if id > 0 {
		res, err := a.db.Exec(`UPDATE conversations SET title=?,model=?,messages=?,updated_at=? WHERE id=? AND user_id=?`, title, in.Model, string(b), now, id, u.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			writeErr(w, 404, "对话不存在")
			return
		}
	} else {
		var n int
		a.db.QueryRow(`SELECT COUNT(*) FROM conversations WHERE user_id=?`, u.ID).Scan(&n)
		if n >= maxConversations { // drop the oldest
			a.db.Exec(`DELETE FROM conversations WHERE id IN (SELECT id FROM conversations WHERE user_id=? ORDER BY updated_at LIMIT ?)`, u.ID, n-maxConversations+1)
		}
		var err error
		id, err = a.db.Insert(`INSERT INTO conversations(user_id,title,model,messages,created_at,updated_at) VALUES(?,?,?,?,?,?)`, u.ID, title, in.Model, string(b), now, now)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (a *App) hDeleteConversation(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if pathID(r) == 0 && r.URL.Query().Get("all") == "1" {
		a.db.Exec(`DELETE FROM conversations WHERE user_id=?`, u.ID)
	} else {
		a.db.Exec(`DELETE FROM conversations WHERE id=? AND user_id=?`, pathID(r), u.ID)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

type memory struct {
	ID        int64  `json:"id"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"created_at"`
}

func (a *App) hGetProfile(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var profile string
	a.db.QueryRow(`SELECT profile FROM users WHERE id=?`, u.ID).Scan(&profile)
	mems := []memory{}
	rows, err := a.db.Query(`SELECT id,content,created_at FROM memories WHERE user_id=? ORDER BY id`, u.ID)
	if err == nil {
		for rows.Next() {
			var m memory
			rows.Scan(&m.ID, &m.Content, &m.CreatedAt)
			mems = append(mems, m)
		}
		rows.Close()
	}
	writeJSON(w, 200, map[string]any{"profile": profile, "memories": mems})
}

func (a *App) hSaveProfile(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Profile string `json:"profile"`
	}
	if err := readJSON(r, &in); err != nil || len(in.Profile) > 8000 {
		writeErr(w, 400, "画像内容太长（最多约 8000 字节）")
		return
	}
	a.db.Exec(`UPDATE users SET profile=? WHERE id=?`, strings.TrimSpace(in.Profile), u.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hAddMemory(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Content string `json:"content"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	c := strings.TrimSpace(in.Content)
	if c == "" || len(c) > 2000 {
		writeErr(w, 400, "记忆内容需要 1–2000 字节")
		return
	}
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM memories WHERE user_id=?`, u.ID).Scan(&n)
	if n >= maxMemories {
		writeErr(w, 400, "记忆最多 100 条，请先删除一些")
		return
	}
	id, err := a.db.Insert(`INSERT INTO memories(user_id,content,created_at) VALUES(?,?,?)`, u.ID, c, time.Now().Unix())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (a *App) hDeleteMemory(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	a.db.Exec(`DELETE FROM memories WHERE id=? AND user_id=?`, pathID(r), u.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hEmbedTest: the 对话 page's test for embedding-only models (bge-m3, mxbai-embed-large …).
func (a *App) hEmbedTest(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if err := a.planAllows(u.ID); err != nil {
		writeErr(w, planStatus(err), err.Error())
		return
	}
	var in struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	if err := readJSON(r, &in); err != nil || in.Model == "" || len(in.Input) == 0 || len(in.Input) > 8 {
		writeErr(w, 400, "参数错误")
		return
	}
	picks, rt, perr := a.pickModel(a.userViewer(u), in.Model)
	if errors.Is(perr, errModelForbidden) {
		writeErr(w, 403, "你没有权限使用这个模型")
		return
	}
	if len(picks) == 0 {
		writeErr(w, 404, "没有在线设备上有这个模型")
		return
	}
	var res struct {
		Embeddings      [][]float64 `json:"embeddings"`
		PromptEvalCount int64       `json:"prompt_eval_count"`
	}
	start := time.Now()
	used, lastErr := a.callModel(picks, func(c *OllamaClient, p modelPick) error {
		return c.doLong(r.Context(), "POST", "/api/embed", map[string]any{"model": p.model, "input": in.Input}, &res)
	})
	logModel, upstream := in.Model, ""
	if rt != nil {
		logModel = rt.Name
		if used != nil {
			upstream = used.model
		}
	}
	if used == nil {
		msg := lastErr.Error()
		if rt != nil && rt.RealNames == realBlock && !u.isAdmin() {
			msg = "模型 " + rt.Name + " 暂时不可用，请稍后重试"
		}
		a.recordUserUsage(userUsage{user: u, source: "web", model: logModel, route: rt != nil, ip: panelIP(r), path: "/api/embed", status: 502, start: start, errMsg: msg})
		writeErr(w, 502, msg)
		return
	}
	a.recordUserUsage(userUsage{user: u, source: "web", model: logModel, upstream: upstream, device: used.dev.ID, ip: panelIP(r), path: "/api/embed", start: start, prompt: res.PromptEvalCount})
	out := map[string]any{"device": used.dev.Name, "ms": time.Since(start).Milliseconds(), "count": len(res.Embeddings)}
	if len(res.Embeddings) > 0 {
		out["dims"] = len(res.Embeddings[0])
		prev := res.Embeddings[0]
		if len(prev) > 8 {
			prev = prev[:8]
		}
		out["preview"] = prev
	}
	if len(res.Embeddings) >= 2 {
		out["similarity"] = cosine(res.Embeddings[0], res.Embeddings[1])
	}
	writeJSON(w, 200, out)
}

func cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
