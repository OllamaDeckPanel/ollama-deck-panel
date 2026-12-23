// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Products (套餐) and user plans: a product has a total token quota, a monthly token quota,
// a validity in days and a price in the base currency. Giving a product to a user creates a plan with a
// snapshot of those values. The gateway, web chat and Telegram refuse calls once the user's
// plan has expired or a quota is used up. Admins are never limited; users without any plan
// are unlimited unless "plans_enforce" is on.

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Product struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	TokenQuota   int64   `json:"token_quota"`   // 0 = unlimited
	MonthlyQuota int64   `json:"monthly_quota"` // 0 = unlimited
	ValidDays    int     `json:"valid_days"`    // 0 = never expires
	Price        float64 `json:"price"`
	Currency     string  `json:"currency"`
	Enabled      bool    `json:"enabled"`
	Sort         int     `json:"sort"`
	CreatedAt    int64   `json:"created_at"`
}

type UserPlan struct {
	ID           int64   `json:"id"`
	UserID       int64   `json:"user_id"`
	Username     string  `json:"username,omitempty"`
	ProductID    int64   `json:"product_id"`
	ProductName  string  `json:"product_name"`
	TokenQuota   int64   `json:"token_quota"`
	MonthlyQuota int64   `json:"monthly_quota"`
	Price        float64 `json:"price"`
	Currency     string  `json:"currency"`
	StartsAt     int64   `json:"starts_at"`
	ExpiresAt    int64   `json:"expires_at"` // 0 = never
	Status       string  `json:"status"`     // active | ended
	Note         string  `json:"note"`
	CreatedAt    int64   `json:"created_at"`
	UsedBefore   int64   `json:"-"` // tokens already used on the start day, before this plan began
	// filled when read
	Used         int64 `json:"used"`
	UsedMonth    int64 `json:"used_month"`
	DaysLeft     int   `json:"days_left"`
	Expired      bool  `json:"expired"`
	Exhausted    bool  `json:"exhausted"`
	MonthLimited bool  `json:"month_limited"`
}

const planCols = `p.id,p.user_id,COALESCE(u.username,''),p.product_id,p.product_name,p.token_quota,p.monthly_quota,p.price_usd,p.currency,p.starts_at,p.expires_at,p.status,p.note,p.created_at,p.used_before`

func scanPlan(row interface{ Scan(...any) error }) (*UserPlan, error) {
	var p UserPlan
	err := row.Scan(&p.ID, &p.UserID, &p.Username, &p.ProductID, &p.ProductName, &p.TokenQuota, &p.MonthlyQuota, &p.Price, &p.Currency, &p.StartsAt, &p.ExpiresAt, &p.Status, &p.Note, &p.CreatedAt, &p.UsedBefore)
	return &p, err
}

// tokensSince sums prompt+completion tokens of a user from the given local date (inclusive).
func (a *App) tokensSince(uid int64, day string) int64 {
	var n int64
	a.db.QueryRow(`SELECT COALESCE(SUM(prompt_tokens+completion_tokens),0) FROM `+usageUnion+` WHERE uid=? AND date>=?`, uid, day).Scan(&n)
	return n
}

func (a *App) fillPlan(p *UserPlan) {
	now := time.Now()
	// usage is kept per day, so leave out what the start day already had before the plan began
	p.Used = max(0, a.tokensSince(p.UserID, time.Unix(p.StartsAt, 0).Format("2006-01-02"))-p.UsedBefore)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	if month.Unix() <= p.StartsAt {
		p.UsedMonth = p.Used
	} else {
		p.UsedMonth = a.tokensSince(p.UserID, month.Format("2006-01-02"))
	}
	if p.ExpiresAt > 0 {
		p.Expired = now.Unix() >= p.ExpiresAt
		p.DaysLeft = int((p.ExpiresAt - now.Unix() + 86399) / 86400)
		if p.DaysLeft < 0 {
			p.DaysLeft = 0
		}
	}
	p.Exhausted = p.TokenQuota > 0 && p.Used >= p.TokenQuota
	p.MonthLimited = p.MonthlyQuota > 0 && p.UsedMonth >= p.MonthlyQuota
}

// currentPlan is the user's newest active plan (expired ones included, so the reason can be shown).
func (a *App) currentPlan(uid int64) *UserPlan {
	p, err := scanPlan(a.db.QueryRow(`SELECT `+planCols+` FROM user_plans p LEFT JOIN users u ON u.id=p.user_id WHERE p.user_id=? AND p.status='active' ORDER BY p.id DESC LIMIT 1`, uid))
	if err != nil {
		return nil
	}
	a.fillPlan(p)
	return p
}

var planCache = struct {
	sync.Mutex
	m map[int64]planVerdict
}{m: map[int64]planVerdict{}}

type planVerdict struct {
	err error
	at  time.Time
}

func invalidatePlanCache(uid int64) {
	planCache.Lock()
	delete(planCache.m, uid)
	planCache.Unlock()
}

var (
	errPlanNone      = errors.New("你的账号还没有开通套餐，请联系管理员")
	errPlanExpired   = errors.New("套餐已到期，请联系管理员续费")
	errPlanExhausted = errors.New("套餐的 Token 额度已用完，请联系管理员充值")
	errPlanMonth     = errors.New("本月的 Token 额度已用完，下月 1 日恢复")
)

// planAllows reports why a user may not call models right now (nil = allowed). Cached 30 s.
func (a *App) planAllows(uid int64) error {
	if uid == 0 {
		return nil
	}
	planCache.Lock()
	v, ok := planCache.m[uid]
	planCache.Unlock()
	if ok && time.Since(v.at) < 30*time.Second {
		return v.err
	}
	var err error
	var role string
	a.db.QueryRow(`SELECT role FROM users WHERE id=?`, uid).Scan(&role)
	if role != "admin" {
		err = a.accountGate(uid)
		var p *UserPlan
		postpaid := false
		if err == nil {
			postpaid, err = a.postpaidAllows(uid)
		}
		if err == nil && !postpaid {
			p = a.currentPlan(uid)
		}
		switch {
		case err != nil || postpaid:
		case p == nil:
			// self-registered customers always need a plan or an approved postpaid account
			if a.getSetting("plans_enforce") == "1" || a.isCustomer(uid) {
				err = errPlanNone
			}
		case p.Expired:
			err = errPlanExpired
		case p.Exhausted:
			err = errPlanExhausted
		case p.MonthLimited:
			err = errPlanMonth
		}
	}
	planCache.Lock()
	planCache.m[uid] = planVerdict{err: err, at: time.Now()}
	planCache.Unlock()
	return err
}

func planStatus(err error) int {
	if err == errEmailUnverified || err == errTermsNeeded || err == errPostpaidSuspended {
		return 403
	}
	if err == errPlanNone || err == errPlanExpired || err == errPostpaidLimit {
		return 402
	}
	return 429
}

// ---------- HTTP: products (admin) ----------

func (a *App) listProducts(all bool) []Product {
	q := `SELECT id,name,description,token_quota,monthly_quota,valid_days,price_usd,currency,enabled,sort,created_at FROM products`
	if !all {
		q += ` WHERE enabled=1`
	}
	rows, err := a.db.Query(q + ` ORDER BY sort, id`)
	out := []Product{}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p Product
		rows.Scan(&p.ID, &p.Name, &p.Description, &p.TokenQuota, &p.MonthlyQuota, &p.ValidDays, &p.Price, &p.Currency, &p.Enabled, &p.Sort, &p.CreatedAt)
		out = append(out, p)
	}
	return out
}

func (a *App) hProducts(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	writeJSON(w, 200, map[string]any{"products": a.listProducts(u.isAdmin()), "enforce": a.getSetting("plans_enforce") == "1", "base": a.baseCurrency()})
}

func validProduct(p *Product) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len([]rune(p.Name)) > 60 {
		return errors.New("名称不能为空，最多 60 字")
	}
	if p.TokenQuota < 0 || p.MonthlyQuota < 0 || p.ValidDays < 0 || p.Price < 0 || p.ValidDays > 3650 {
		return errors.New("数值不能为负，有效期最多 3650 天")
	}
	if err := validMoney(p.Price, p.Currency); err != nil {
		return err
	}
	if p.TokenQuota > 0 && p.MonthlyQuota > p.TokenQuota {
		return errors.New("每月额度不能大于总额度")
	}
	return nil
}

func (a *App) hProductSave(w http.ResponseWriter, r *http.Request) {
	var p Product
	if err := readJSON(r, &p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !a.sameBase(w, p.Currency) {
		return
	}
	if err := validProduct(&p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if id := r.PathValue("id"); id != "" {
		p.ID, _ = strconv.ParseInt(id, 10, 64)
		_, err := a.db.Exec(`UPDATE products SET name=?,description=?,token_quota=?,monthly_quota=?,valid_days=?,price_usd=?,currency=?,enabled=?,sort=? WHERE id=?`,
			p.Name, p.Description, p.TokenQuota, p.MonthlyQuota, p.ValidDays, p.Price, p.Currency, b2i(p.Enabled), p.Sort, p.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	} else {
		id, err := a.db.Insert(`INSERT INTO products(name,description,token_quota,monthly_quota,valid_days,price_usd,currency,enabled,sort,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			p.Name, p.Description, p.TokenQuota, p.MonthlyQuota, p.ValidDays, p.Price, p.Currency, b2i(p.Enabled), p.Sort, time.Now().Unix())
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		p.ID, p.CreatedAt = id, time.Now().Unix()
	}
	a.audit(currentUser(r), panelIP(r), "product_save", p.Name, p)
	writeJSON(w, 200, p)
}

func (a *App) hProductDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.db.Exec(`DELETE FROM products WHERE id=?`, id) // plans keep their snapshot
	a.audit(currentUser(r), panelIP(r), "product_delete", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hPlansEnforce(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enforce bool `json:"enforce"`
	}
	readJSON(r, &in)
	a.setSetting("plans_enforce", map[bool]string{true: "1", false: "0"}[in.Enforce])
	planCache.Lock()
	planCache.m = map[int64]planVerdict{}
	planCache.Unlock()
	a.audit(currentUser(r), panelIP(r), "plans_enforce", "", in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- HTTP: user plans (admin) ----------

func (a *App) hPlans(w http.ResponseWriter, r *http.Request) {
	q := `SELECT ` + planCols + ` FROM user_plans p LEFT JOIN users u ON u.id=p.user_id`
	args := []any{}
	if uid := r.URL.Query().Get("user"); uid != "" {
		q += ` WHERE p.user_id=?`
		args = append(args, uid)
	}
	rows, err := a.db.Query(q+` ORDER BY p.id DESC LIMIT 500`, args...)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := []*UserPlan{}
	for rows.Next() {
		if p, err := scanPlan(rows); err == nil {
			out = append(out, p)
		}
	}
	rows.Close()
	for _, p := range out {
		if p.Status == "active" {
			a.fillPlan(p)
		}
	}
	writeJSON(w, 200, out)
}

// hPlanGrant gives a product to a user. mode=replace ends the current plan; mode=renew adds the
// product's days and quota on top of the current plan (keeps the used tokens).
func (a *App) hPlanGrant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID    int64  `json:"user_id"`
		ProductID int64  `json:"product_id"`
		Mode      string `json:"mode"`
		Note      string `json:"note"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	pr, err := a.productByID(in.ProductID)
	if err != nil {
		writeErr(w, 404, "商品不存在")
		return
	}
	if a.userByID(in.UserID) == nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	if err := a.grantPlan(in.UserID, pr, in.Mode, in.Note); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	invalidatePlanCache(in.UserID)
	a.audit(currentUser(r), panelIP(r), "plan_grant", strconv.FormatInt(in.UserID, 10), in)
	writeJSON(w, 200, a.currentPlan(in.UserID))
}

func (a *App) productByID(id int64) (Product, error) {
	var pr Product
	err := a.db.QueryRow(`SELECT id,name,description,token_quota,monthly_quota,valid_days,price_usd,currency,enabled FROM products WHERE id=?`, id).
		Scan(&pr.ID, &pr.Name, &pr.Description, &pr.TokenQuota, &pr.MonthlyQuota, &pr.ValidDays, &pr.Price, &pr.Currency, &pr.Enabled)
	return pr, err
}

// grantPlan gives a product to a user.
//   - replace: ends the current plan and starts a new one
//   - renew: adds the product's days and quota on top of the current plan (keeps used tokens)
//   - purchase: a paid top-up; adds the quota, and the expiry becomes the later of the current
//     one and now + the product's days, so credits are never valid longer than the product says
func (a *App) grantPlan(uid int64, pr Product, mode, note string) error {
	now := time.Now()
	cur := a.currentPlan(uid)
	defer invalidatePlanCache(uid)
	if cur != nil && (mode == "renew" || (mode == "purchase" && !cur.Expired)) {
		exp := cur.ExpiresAt
		if pr.ValidDays > 0 {
			if mode == "renew" {
				base := max(exp, now.Unix())
				exp = base + int64(pr.ValidDays)*86400
			} else if exp > 0 {
				exp = max(exp, now.Unix()+int64(pr.ValidDays)*86400)
			}
		} else {
			exp = 0
		}
		quota := cur.TokenQuota
		if quota > 0 && pr.TokenQuota > 0 {
			quota += pr.TokenQuota
		} else {
			quota = 0
		}
		label := map[string]string{"renew": "续费", "purchase": "购买"}[mode]
		n := strings.TrimSpace(cur.Note + " | " + label + " " + pr.Name + " " + now.Format("2006-01-02") + " " + strings.TrimSpace(note))
		// the total paid so far; after a change of the base currency it continues in the new one
		paid := pr.Price
		if r, err := a.fx().rate(cur.Currency, pr.Currency); err == nil {
			paid = roundMoney(paid+cur.Price*r, pr.Currency)
		}
		_, err := a.db.Exec(`UPDATE user_plans SET expires_at=?, token_quota=?, monthly_quota=?, price_usd=?, currency=?, note=? WHERE id=?`,
			exp, quota, max(cur.MonthlyQuota, pr.MonthlyQuota), paid, pr.Currency, n, cur.ID)
		return err
	}
	a.db.Exec(`UPDATE user_plans SET status='ended' WHERE user_id=? AND status='active'`, uid)
	exp := int64(0)
	if pr.ValidDays > 0 {
		exp = now.Unix() + int64(pr.ValidDays)*86400
	}
	_, err := a.db.Exec(`INSERT INTO user_plans(user_id,product_id,product_name,token_quota,monthly_quota,price_usd,currency,starts_at,expires_at,status,note,created_at,used_before) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		uid, pr.ID, pr.Name, pr.TokenQuota, pr.MonthlyQuota, pr.Price, pr.Currency, now.Unix(), exp, "active", strings.TrimSpace(note), now.Unix(), a.tokensSince(uid, now.Format("2006-01-02")))
	return err
}

// hPlanUpdate lets the admin adjust a plan by hand (expiry, quotas, note) or end it.
func (a *App) hPlanUpdate(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		ExpiresAt    *int64  `json:"expires_at"`
		TokenQuota   *int64  `json:"token_quota"`
		MonthlyQuota *int64  `json:"monthly_quota"`
		Note         *string `json:"note"`
		End          bool    `json:"end"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var uid int64
	if a.db.QueryRow(`SELECT user_id FROM user_plans WHERE id=?`, id).Scan(&uid) != nil {
		writeErr(w, 404, "套餐记录不存在")
		return
	}
	if in.ExpiresAt != nil && *in.ExpiresAt >= 0 {
		a.db.Exec(`UPDATE user_plans SET expires_at=? WHERE id=?`, *in.ExpiresAt, id)
	}
	if in.TokenQuota != nil && *in.TokenQuota >= 0 {
		a.db.Exec(`UPDATE user_plans SET token_quota=? WHERE id=?`, *in.TokenQuota, id)
	}
	if in.MonthlyQuota != nil && *in.MonthlyQuota >= 0 {
		a.db.Exec(`UPDATE user_plans SET monthly_quota=? WHERE id=?`, *in.MonthlyQuota, id)
	}
	if in.Note != nil {
		a.db.Exec(`UPDATE user_plans SET note=? WHERE id=?`, strings.TrimSpace(*in.Note), id)
	}
	if in.End {
		a.db.Exec(`UPDATE user_plans SET status='ended' WHERE id=?`, id)
	}
	invalidatePlanCache(uid)
	a.audit(currentUser(r), panelIP(r), "plan_update", strconv.FormatInt(id, 10), in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- HTTP: the user's own home ----------

// hMyHome: usage and plan for the signed-in user (the user home page).
func (a *App) hMyHome(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	now := time.Now()
	today := now.Format("2006-01-02")
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local).Format("2006-01-02")
	var reqToday, tokToday int64
	a.db.QueryRow(`SELECT COALESCE(SUM(requests),0), COALESCE(SUM(prompt_tokens+completion_tokens),0) FROM `+usageUnion+` WHERE uid=? AND date=?`, u.ID, today).Scan(&reqToday, &tokToday)
	type day struct {
		Date   string `json:"date"`
		Tokens int64  `json:"tokens"`
	}
	days := []day{}
	rows, err := a.db.Query(`SELECT date, SUM(prompt_tokens+completion_tokens) FROM `+usageUnion+` WHERE uid=? AND date>=? GROUP BY date ORDER BY date`, u.ID, now.AddDate(0, 0, -29).Format("2006-01-02"))
	if err == nil {
		for rows.Next() {
			var d day
			rows.Scan(&d.Date, &d.Tokens)
			days = append(days, d)
		}
		rows.Close()
	}
	out := map[string]any{
		"today_requests": reqToday, "today_tokens": tokToday,
		"month_tokens": a.tokensSince(u.ID, month), "days": days,
		"plan": a.currentPlan(u.ID), "blocked": "", "is_admin": u.isAdmin(),
	}
	if err := a.planAllows(u.ID); err != nil {
		out["blocked"] = err.Error()
		out["blocked_code"] = planErrCode(err)
	}
	if b := a.billingAccount(u.ID); b != nil && (b.Status == "approved" || b.Status == "suspended") {
		out["postpaid"] = b
	}
	writeJSON(w, 200, out)
}

// planErrCode names a planAllows error for the translated customer pages.
func planErrCode(err error) string {
	switch err {
	case errPlanNone:
		return "plan_none"
	case errPlanExpired:
		return "plan_expired"
	case errPlanExhausted:
		return "plan_exhausted"
	case errPlanMonth:
		return "plan_month"
	case errEmailUnverified:
		return "need_verify"
	case errTermsNeeded:
		return "need_terms"
	case errPostpaidLimit:
		return "postpaid_limit"
	case errPostpaidSuspended:
		return "postpaid_suspended"
	}
	return ""
}

func fmtTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}
