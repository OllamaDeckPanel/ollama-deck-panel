package main

import (
	"bytes"
	"encoding/json"
	"log"
	"time"
)

// Usage that does not go through an API key (web 对话, Telegram) is counted per user and source.

type userUsage struct {
	user     *User
	source   string // web | telegram
	model    string
	upstream string // real model when model is a route name
	route    bool   // model is a route name even though no device answered
	device   int64
	ip, path string
	status   int
	start    time.Time
	prompt   int64
	complete int64
	errMsg   string
}

func sourceLabel(s string) string {
	switch s {
	case "web":
		return "网页对话"
	case "telegram":
		return "Telegram"
	}
	return s
}

func (a *App) recordUserUsage(x userUsage) {
	if x.user == nil {
		return
	}
	if x.status == 0 {
		x.status = 200
	}
	if x.upstream == "" && !x.route {
		x.model = normModel(x.model)
	}
	lat := time.Since(x.start).Milliseconds()
	_, err := a.db.Exec(`INSERT INTO request_logs(ts,api_key_id,key_name,client_ip,entry,method,path,model,status,latency_ms,prompt_tokens,completion_tokens,error,device_id,user_id,upstream_model) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.start.Unix(), nil, sourceLabel(x.source)+" · "+x.user.Username, x.ip, x.source, "POST", x.path, x.model, x.status, lat, x.prompt, x.complete, x.errMsg, x.device, x.user.ID, x.upstream)
	if err != nil {
		log.Printf("usage log: %v", err)
	}
	if x.status < 400 {
		a.db.Exec(`INSERT INTO usage_user_daily(date,user_id,source,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,?,1,?,?)
			ON CONFLICT(date,user_id,source,model) DO UPDATE SET requests=usage_user_daily.requests+1, prompt_tokens=usage_user_daily.prompt_tokens+excluded.prompt_tokens, completion_tokens=usage_user_daily.completion_tokens+excluded.completion_tokens`,
			x.start.Format("2006-01-02"), x.user.ID, x.source, x.model, x.prompt, x.complete)
	}
}

// ndjsonUsage watches an Ollama NDJSON stream for the final line's token counts.
type ndjsonUsage struct {
	line          []byte
	prompt, compl int64
	chunks        int64
	errMsg        string
}

func (n *ndjsonUsage) feed(b []byte) {
	n.line = append(n.line, b...)
	for {
		i := bytes.IndexByte(n.line, '\n')
		if i < 0 {
			if len(n.line) > 1<<20 { // a huge line without newline: not interesting
				n.line = n.line[:0]
			}
			return
		}
		n.parse(n.line[:i])
		n.line = n.line[i+1:]
	}
}

func (n *ndjsonUsage) parse(l []byte) {
	if answerChunk(l, false) {
		n.chunks++
	}
	if !bytes.Contains(l, []byte(`"done":true`)) && !bytes.Contains(l, []byte(`"error"`)) {
		return
	}
	var m struct {
		PromptEvalCount int64  `json:"prompt_eval_count"`
		EvalCount       int64  `json:"eval_count"`
		Error           string `json:"error"`
	}
	if json.Unmarshal(l, &m) == nil {
		n.prompt += m.PromptEvalCount
		n.compl += m.EvalCount
		if m.Error != "" {
			n.errMsg = m.Error
		}
	}
}

func (n *ndjsonUsage) flush() {
	if len(bytes.TrimSpace(n.line)) > 0 {
		n.parse(n.line)
	}
	n.line = nil
}

// usageUnion is every usage row (API keys and per-user sources) with a label and owner.
const usageUnion = `(
  SELECT d.date AS date, d.model AS model, d.requests AS requests, d.prompt_tokens AS prompt_tokens, d.completion_tokens AS completion_tokens,
    k.user_id AS uid,
    CASE WHEN d.api_key_id=0 THEN '(局域网免 Key)' ELSE COALESCE(k.name || ' (' || k.prefix || ')', '(已删除的 Key #' || CAST(d.api_key_id AS TEXT) || ')') END AS klabel,
    'API' AS src
  FROM usage_daily d LEFT JOIN api_keys k ON k.id=d.api_key_id
  UNION ALL
  SELECT x.date, x.model, x.requests, x.prompt_tokens, x.completion_tokens, x.user_id,
    CASE x.source WHEN 'web' THEN '网页对话' WHEN 'telegram' THEN 'Telegram' ELSE x.source END || ' · ' || COALESCE(uu.username, '#' || CAST(x.user_id AS TEXT)),
    CASE x.source WHEN 'web' THEN '网页对话' WHEN 'telegram' THEN 'Telegram' ELSE x.source END
  FROM usage_user_daily x LEFT JOIN users uu ON uu.id=x.user_id
) t`
