// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Automatic model tests: ask every model on every device a fixed set of questions, keep the
// answers for review and the measured throughput (tokens/s) for routing and model ranking.

type BenchQuestion struct {
	Category string `json:"category"`
	Question string `json:"question"`
}

var defaultBenchQuestions = []BenchQuestion{
	{"中文问答", "用三句话介绍一下长城的历史意义。"},
	{"推理", "一个笼子里有鸡和兔共 35 只，脚共 94 只。鸡和兔各几只？请给出推理过程和答案。"},
	{"编程", "用 Python 写一个函数，判断一个字符串是不是回文，并给出两个测试用例。"},
	{"总结", "把这段话总结成一句话：今天上午公司召开了季度会议，会上回顾了上季度销售额增长 12%，同时指出客户投诉主要集中在物流慢，下季度将优先优化仓储和配送。"},
}

type BenchSettings struct {
	Questions     []BenchQuestion `json:"questions"`
	IntervalHours int             `json:"interval_hours"` // 0 = only manual
	MaxTokens     int             `json:"max_tokens"`
}

func (a *App) benchSettings() BenchSettings {
	var s BenchSettings
	if !a.getSettingJSON("bench", &s) {
		s = BenchSettings{Questions: defaultBenchQuestions, IntervalHours: 0, MaxTokens: 256}
	}
	if len(s.Questions) == 0 {
		s.Questions = defaultBenchQuestions
	}
	if s.MaxTokens <= 0 {
		s.MaxTokens = 256
	}
	return s
}

type ModelStat struct {
	TPS     float64 `json:"tps"`
	TTFT    int64   `json:"ttft_ms"`
	OKRate  float64 `json:"ok_rate"`
	Updated int64   `json:"updated_at"`
}

func statKey(dev int64, model string) string {
	return strconv.FormatInt(dev, 10) + "|" + normModel(model)
}

func (a *App) modelStats() map[string]ModelStat {
	out := map[string]ModelStat{}
	rows, err := a.db.Query(`SELECT device_id,model,tps,ttft_ms,ok_rate,updated_at FROM model_stats`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var d int64
		var m string
		var s ModelStat
		rows.Scan(&d, &m, &s.TPS, &s.TTFT, &s.OKRate, &s.Updated)
		out[statKey(d, m)] = s
	}
	return out
}

type ModelMeta struct {
	Weight    float64 `json:"weight"`
	Strengths string  `json:"strengths"`
}

func (a *App) modelMeta() map[string]ModelMeta {
	out := map[string]ModelMeta{}
	rows, err := a.db.Query(`SELECT model,weight,strengths FROM model_meta`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		var x ModelMeta
		rows.Scan(&m, &x.Weight, &x.Strengths)
		out[normModel(m)] = x
	}
	return out
}

func (a *App) setModelMeta(model string, weight float64, strengths string) error {
	_, err := a.db.Exec(`INSERT INTO model_meta(model,weight,strengths) VALUES(?,?,?) ON CONFLICT(model) DO UPDATE SET weight=excluded.weight, strengths=excluded.strengths`,
		normModel(model), weight, strings.TrimSpace(strengths))
	return err
}

type benchTarget struct {
	dev   *Device
	model string
}

var benchMu sync.Mutex

// startBench tests the given models (empty = all chat models) on all online devices.
func (a *App) startBench(onlyModel string, onlyDevice int64) (*Task, error) {
	if !benchMu.TryLock() {
		return nil, fmt.Errorf("已经有一轮测试在进行，请等它结束")
	}
	devs, err := a.devices.list()
	if err != nil {
		benchMu.Unlock()
		return nil, err
	}
	var targets []benchTarget
	for _, d := range devs {
		if !d.Enabled || (onlyDevice > 0 && d.ID != onlyDevice) {
			continue
		}
		st := a.devices.getStatus(d.ID)
		if !st.Online {
			continue
		}
		for _, t := range st.Tags {
			n, _ := t["name"].(string)
			if onlyModel != "" && normModel(n) != normModel(onlyModel) {
				continue
			}
			if !tagCanChat(t) {
				continue
			}
			targets = append(targets, benchTarget{d, n})
		}
	}
	if len(targets) == 0 {
		benchMu.Unlock()
		return nil, fmt.Errorf("没有可以测试的模型（设备都离线，或没有可对话的模型）")
	}
	bs := a.benchSettings()
	runID := randString(8)
	title := fmt.Sprintf("模型测试：%d 个模型×设备，每个 %d 题", len(targets), len(bs.Questions))
	t := a.tasks.start("bench", title, func(ctx context.Context, t *Task) error {
		defer benchMu.Unlock()
		// devices run in parallel, models on one device one after another
		byDev := map[int64][]benchTarget{}
		for _, tg := range targets {
			byDev[tg.dev.ID] = append(byDev[tg.dev.ID], tg)
		}
		var done, total int64 = 0, int64(len(targets) * len(bs.Questions))
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, list := range byDev {
			wg.Add(1)
			go func(list []benchTarget) {
				defer wg.Done()
				for _, tg := range list {
					a.benchOne(ctx, runID, tg, bs, func(msg string) {
						mu.Lock()
						done++
						p := float64(done) / float64(total)
						mu.Unlock()
						a.tasks.update(t, func(t *Task) { t.Progress = p; t.Message = msg; t.Log = append(t.Log, msg) })
					})
					if ctx.Err() != nil {
						return
					}
				}
			}(list)
		}
		wg.Wait()
		return ctx.Err()
	})
	return t, nil
}

func tagCanChat(t map[string]any) bool {
	if caps, ok := t["capabilities"].([]any); ok && len(caps) > 0 {
		for _, c := range caps {
			if c == "completion" {
				return true
			}
		}
		return false
	}
	n, _ := t["name"].(string)
	return !strings.Contains(strings.ToLower(n), "embed")
}

func (a *App) benchOne(ctx context.Context, runID string, tg benchTarget, bs BenchSettings, progress func(string)) {
	c, err := a.devices.client(tg.dev.ID)
	if err != nil {
		progress(tg.dev.Name + " / " + tg.model + "：" + err.Error())
		return
	}
	var sumTPS float64
	var sumTTFT int64
	ok, n := 0, 0
	for _, q := range bs.Questions {
		if ctx.Err() != nil {
			return
		}
		qctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		var resp struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			EvalCount          int64 `json:"eval_count"`
			EvalDuration       int64 `json:"eval_duration"`
			PromptEvalDuration int64 `json:"prompt_eval_duration"`
			LoadDuration       int64 `json:"load_duration"`
			TotalDuration      int64 `json:"total_duration"`
		}
		start := time.Now()
		err := c.doLong(qctx, "POST", "/api/chat", map[string]any{
			"model": tg.model, "stream": false, "think": false,
			"messages": []map[string]any{{"role": "user", "content": q.Question}},
			"options":  map[string]any{"num_predict": bs.MaxTokens, "temperature": 0.2},
		}, &resp)
		if err != nil && strings.Contains(err.Error(), "think") { // model without thinking support rejects think:false on old versions
			err = c.doLong(qctx, "POST", "/api/chat", map[string]any{
				"model": tg.model, "stream": false,
				"messages": []map[string]any{{"role": "user", "content": q.Question}},
				"options":  map[string]any{"num_predict": bs.MaxTokens, "temperature": 0.2},
			}, &resp)
		}
		cancel()
		n++
		r := struct {
			tps         float64
			ttft, total int64
		}{}
		r.total = time.Since(start).Milliseconds()
		if resp.EvalDuration > 0 {
			r.tps = float64(resp.EvalCount) / (float64(resp.EvalDuration) / 1e9)
		}
		r.ttft = (resp.PromptEvalDuration + resp.LoadDuration) / 1e6
		errMsg := ""
		good := err == nil && strings.TrimSpace(resp.Message.Content) != ""
		if err != nil {
			errMsg = err.Error()
		}
		if good {
			ok++
			sumTPS += r.tps
			sumTTFT += r.ttft
		}
		a.db.Exec(`INSERT INTO bench_results(ts,run_id,device_id,model,question,category,answer,tps,ttft_ms,total_ms,tokens,ok,error) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			time.Now().Unix(), runID, tg.dev.ID, normModel(tg.model), q.Question, q.Category, resp.Message.Content, r.tps, r.ttft, r.total, resp.EvalCount, b2i(good), errMsg)
		msg := fmt.Sprintf("%s / %s / %s：", tg.dev.Name, tg.model, q.Category)
		if good {
			msg += fmt.Sprintf("%.1f tokens/秒", r.tps)
		} else {
			msg += "失败 " + errMsg
		}
		progress(msg)
	}
	if n == 0 {
		return
	}
	st := ModelStat{OKRate: float64(ok) / float64(n), Updated: time.Now().Unix()}
	if ok > 0 {
		st.TPS = sumTPS / float64(ok)
		st.TTFT = sumTTFT / int64(ok)
	}
	a.db.Exec(`INSERT INTO model_stats(device_id,model,tps,ttft_ms,ok_rate,updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(device_id,model) DO UPDATE SET tps=excluded.tps, ttft_ms=excluded.ttft_ms, ok_rate=excluded.ok_rate, updated_at=excluded.updated_at`,
		tg.dev.ID, normModel(tg.model), st.TPS, st.TTFT, st.OKRate, st.Updated)
}

// benchLoop runs the automatic test on the configured interval.
func (a *App) benchLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
		bs := a.benchSettings()
		if bs.IntervalHours <= 0 {
			continue
		}
		last, _ := strconv.ParseInt(a.getSetting("bench_last_run"), 10, 64)
		if time.Since(time.Unix(last, 0)) < time.Duration(bs.IntervalHours)*time.Hour {
			continue
		}
		a.setSetting("bench_last_run", strconv.FormatInt(time.Now().Unix(), 10))
		a.startBench("", 0)
	}
}

// recordLiveTPS folds throughput from real traffic into the stats (light moving average),
// so routing keeps up when no test has run recently.
func (a *App) recordLiveTPS(dev int64, model string, evalCount, evalNs int64) {
	if evalCount < 16 || evalNs <= 0 {
		return
	}
	tps := float64(evalCount) / (float64(evalNs) / 1e9)
	a.db.Exec(`INSERT INTO model_stats(device_id,model,tps,ttft_ms,ok_rate,updated_at) VALUES(?,?,?,0,1,?)
		ON CONFLICT(device_id,model) DO UPDATE SET tps=model_stats.tps*0.8+excluded.tps*0.2, updated_at=excluded.updated_at`,
		dev, normModel(model), tps, time.Now().Unix())
}
