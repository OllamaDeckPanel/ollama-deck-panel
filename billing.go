// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Customer billing:
//   - prepaid: buy a product with Stripe Checkout; the paid webhook grants it (top-up). Only
//     products valid for 1–180 days can be sold online, so credits never last over 6 months.
//   - postpaid (B2B): companies apply with their details; after an admin approves, they are billed
//     monthly for the tokens they used (price per 1M tokens, optional monthly credit limit).
// Card data never touches this server.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var stripeAPI = "https://api.stripe.com"

var (
	errPostpaidLimit     = errors.New("本月后付费额度已用完，请联系我们提高额度")
	errPostpaidSuspended = errors.New("后付费账户已暂停，请联系我们")
)

// purchasable: enabled, priced, and valid for 1..180 days.
func purchasable(p Product) bool {
	return p.Enabled && p.PriceUSD > 0 && p.ValidDays > 0 && p.ValidDays <= maxPrepaidDays
}

// hShop lists products a customer can buy online.
func (a *App) hShop(w http.ResponseWriter, r *http.Request) {
	c := a.portal()
	list := []Product{}
	for _, p := range a.listProducts(false) {
		if purchasable(p) {
			list = append(list, p)
		}
	}
	writeJSON(w, 200, map[string]any{"products": list, "stripe": c.Stripe.Enabled && c.Stripe.SecretEnc != "", "max_days": maxPrepaidDays, "postpaid_price": c.PostpaidPrice})
}

func (a *App) hCheckout(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	c := a.portal()
	var in struct {
		ProductID int64 `json:"product_id"`
	}
	readJSON(r, &in)
	if !c.Stripe.Enabled || c.Stripe.SecretEnc == "" {
		writeCode(w, 503, "pay_off", "在线支付暂未开通")
		return
	}
	pr, err := a.productByID(in.ProductID)
	if err != nil || !purchasable(pr) {
		writeCode(w, 404, "no_product", "商品不存在或不能在线购买")
		return
	}
	ac, err := a.account(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ac.NeedsOnboarding {
		writeCode(w, 403, "need_terms", "请先同意服务条款")
		return
	}
	if ac.Email == "" || !ac.EmailVerified {
		writeCode(w, 403, "need_verify", "请先验证邮箱")
		return
	}
	if c.countryBlocked(ac.Country) || c.countryBlocked(requestCountry(r)) {
		writeCode(w, 403, "region_blocked", "很抱歉，本服务暂不向你所在的国家或地区提供")
		return
	}
	if !rateOK("checkout:"+strconv.FormatInt(u.ID, 10), 10, time.Hour) {
		writeCode(w, 429, "rate_limited", "操作太频繁，请稍后再试")
		return
	}
	now := time.Now().Unix()
	oid, err := a.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,provider,country,ip,created_at) VALUES(?,?,?,?,?,'pending','stripe',?,?,?)`,
		u.ID, u.Username, pr.ID, pr.Name, pr.PriceUSD, ac.Country, panelIP(r), now)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	secret, _ := a.decrypt(c.Stripe.SecretEnc)
	base := a.baseURL(r)
	cents := int64(math.Round(pr.PriceUSD * 100))
	form := url.Values{
		"mode":                                   {"payment"},
		"success_url":                            {fmt.Sprintf("%s/#/billing?paid=%d", base, oid)},
		"cancel_url":                             {base + "/#/billing?cancelled=1"},
		"client_reference_id":                    {strconv.FormatInt(oid, 10)},
		"customer_email":                         {ac.Email},
		"metadata[order_id]":                     {strconv.FormatInt(oid, 10)},
		"metadata[user_id]":                      {strconv.FormatInt(u.ID, 10)},
		"line_items[0][quantity]":                {"1"},
		"line_items[0][price_data][currency]":    {"usd"},
		"line_items[0][price_data][unit_amount]": {strconv.FormatInt(cents, 10)},
		"line_items[0][price_data][product_data][name]":        {pr.Name},
		"payment_intent_data[metadata][order_id]":              {strconv.FormatInt(oid, 10)},
		"line_items[0][price_data][product_data][description]": {fmt.Sprintf("Valid for %d days", pr.ValidDays)},
	}
	if loc := stripeLocale(ac.Locale); loc != "" {
		form.Set("locale", loc)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var sess struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := stripeCall(ctx, secret, "/v1/checkout/sessions", form, &sess); err != nil || sess.URL == "" {
		a.db.Exec(`UPDATE orders SET status='failed' WHERE id=?`, oid)
		writeCode(w, 502, "pay_failed", "创建支付失败："+fmt.Sprint(err))
		return
	}
	a.db.Exec(`UPDATE orders SET provider_ref=? WHERE id=?`, sess.ID, oid)
	a.audit(u, panelIP(r), "checkout", pr.Name, map[string]any{"order": oid, "usd": pr.PriceUSD})
	writeJSON(w, 200, map[string]any{"url": sess.URL, "order_id": oid})
}

func stripeLocale(l string) string {
	switch l {
	case "ja", "en", "ko":
		return l
	case "zh-CN":
		return "zh"
	case "zh-TW":
		return "zh-TW"
	}
	return "auto"
}

func stripeCall(ctx context.Context, secret, path string, form url.Values, out any) error {
	req, _ := http.NewRequestWithContext(ctx, "POST", stripeAPI+path, strings.NewReader(form.Encode()))
	req.SetBasicAuth(secret, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(b, &e)
		return fmt.Errorf("Stripe HTTP %d: %s", res.StatusCode, e.Error.Message)
	}
	return json.Unmarshal(b, out)
}

// verifyStripeSig checks the Stripe-Signature header (t=…,v1=…) with a 5-minute tolerance.
func verifyStripeSig(header string, body []byte, secret string, now time.Time) bool {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || secret == "" || math.Abs(float64(now.Unix()-t)) > 300 {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	want := m.Sum(nil)
	for _, s := range sigs {
		if got, err := hex.DecodeString(s); err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}

// POST /panel/api/billing/stripe/webhook (no session, no CSRF header: Stripe signs it)
func (a *App) hStripeWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read", 400)
		return
	}
	secret, _ := a.decrypt(a.portal().Stripe.WebhookSecretEnc)
	if !verifyStripeSig(r.Header.Get("Stripe-Signature"), body, secret, time.Now()) {
		http.Error(w, "bad signature", 400)
		return
	}
	var ev struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID                string            `json:"id"`
				PaymentStatus     string            `json:"payment_status"`
				ClientReferenceID string            `json:"client_reference_id"`
				AmountTotal       int64             `json:"amount_total"`
				Metadata          map[string]string `json:"metadata"`
			} `json:"object"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &ev) != nil {
		http.Error(w, "json", 400)
		return
	}
	o := ev.Data.Object
	switch ev.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		if o.PaymentStatus != "paid" {
			break // async methods (e.g. konbini) finish later with async_payment_succeeded
		}
		oid, _ := strconv.ParseInt(o.ClientReferenceID, 10, 64)
		if err := a.fulfilOrder(oid, o.ID, o.AmountTotal); err != nil {
			a.audit(nil, panelIP(r), "order_fulfil_failed", strconv.FormatInt(oid, 10), err.Error())
			http.Error(w, err.Error(), 500) // Stripe retries
			return
		}
	case "checkout.session.expired", "checkout.session.async_payment_failed":
		a.db.Exec(`UPDATE orders SET status='failed' WHERE provider_ref=? AND status='pending'`, o.ID)
	}
	writeJSON(w, 200, map[string]any{"received": true})
}

// fulfilOrder marks a pending order paid (once) and grants its product as a top-up.
func (a *App) fulfilOrder(oid int64, ref string, cents int64) error {
	var uid, pid int64
	var amount float64
	var status, savedRef string
	if err := a.db.QueryRow(`SELECT user_id,product_id,amount_usd,status,provider_ref FROM orders WHERE id=?`, oid).Scan(&uid, &pid, &amount, &status, &savedRef); err != nil {
		return fmt.Errorf("order %d not found", oid)
	}
	if status == "paid" {
		return nil // webhook retried
	}
	if savedRef != "" && savedRef != ref {
		return fmt.Errorf("order %d: session mismatch", oid)
	}
	if cents != int64(math.Round(amount*100)) {
		return fmt.Errorf("order %d: amount mismatch %d", oid, cents)
	}
	res, err := a.db.Exec(`UPDATE orders SET status='paid', paid_at=? WHERE id=? AND status<>'paid'`, time.Now().Unix(), oid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	pr, err := a.productByID(pid)
	if err != nil {
		// product deleted after checkout: grant from the order snapshot
		pr = Product{ID: pid, PriceUSD: amount}
		a.db.QueryRow(`SELECT product_name FROM orders WHERE id=?`, oid).Scan(&pr.Name)
	}
	if pr.ValidDays <= 0 || pr.ValidDays > maxPrepaidDays {
		pr.ValidDays = maxPrepaidDays
	}
	if err := a.grantPlan(uid, pr, "purchase", fmt.Sprintf("订单 #%d", oid)); err != nil {
		return err
	}
	a.audit(&User{ID: uid}, "", "order_paid", strconv.FormatInt(oid, 10), map[string]any{"usd": amount})
	return nil
}

type Order struct {
	ID          int64   `json:"id"`
	UserID      int64   `json:"user_id"`
	Username    string  `json:"username"`
	ProductName string  `json:"product_name"`
	AmountUSD   float64 `json:"amount_usd"`
	Status      string  `json:"status"`
	Country     string  `json:"country"`
	CreatedAt   int64   `json:"created_at"`
	PaidAt      int64   `json:"paid_at"`
}

func (a *App) orders(uid int64) []Order {
	q := `SELECT id,user_id,username,product_name,amount_usd,status,country,created_at,paid_at FROM orders`
	args := []any{}
	if uid > 0 {
		q += ` WHERE user_id=? AND status<>'failed'`
		args = append(args, uid)
	}
	out := []Order{}
	rows, err := a.db.Query(q+` ORDER BY id DESC LIMIT 500`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var o Order
		rows.Scan(&o.ID, &o.UserID, &o.Username, &o.ProductName, &o.AmountUSD, &o.Status, &o.Country, &o.CreatedAt, &o.PaidAt)
		out = append(out, o)
	}
	return out
}

func (a *App) hMyOrders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.orders(currentUser(r).ID))
}

func (a *App) hAllOrders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.orders(0))
}

// hOrderMarkPaid: admin fulfils an order by hand (e.g. bank transfer, or a missed webhook).
func (a *App) hOrderMarkPaid(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var amount float64
	var ref string
	if a.db.QueryRow(`SELECT amount_usd,provider_ref FROM orders WHERE id=?`, id).Scan(&amount, &ref) != nil {
		writeErr(w, 404, "订单不存在")
		return
	}
	if err := a.fulfilOrder(id, ref, int64(math.Round(amount*100))); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "order_mark_paid", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- postpaid (B2B) ----------

type BillingAccount struct {
	ID            int64   `json:"id"`
	UserID        int64   `json:"user_id"`
	Username      string  `json:"username,omitempty"`
	Company       string  `json:"company"`
	Country       string  `json:"country"`
	Address       string  `json:"address"`
	InvoiceNo     string  `json:"invoice_no"`
	Contact       string  `json:"contact"`
	Phone         string  `json:"phone"`
	Website       string  `json:"website"`
	UseCase       string  `json:"use_case"`
	MonthlyVolume string  `json:"monthly_volume"`
	Status        string  `json:"status"` // pending | approved | rejected | suspended
	CreditLimit   float64 `json:"credit_limit_usd"`
	PricePerMTok  float64 `json:"price_per_mtok"`
	ReviewNote    string  `json:"review_note"`
	ReviewedBy    string  `json:"reviewed_by"`
	ReviewedAt    int64   `json:"reviewed_at"`
	CreatedAt     int64   `json:"created_at"`
	UpdatedAt     int64   `json:"updated_at"`
	// filled when read
	MonthTokens int64   `json:"month_tokens"`
	MonthUSD    float64 `json:"month_usd"`
}

const baCols = `b.id,b.user_id,COALESCE(u.username,''),b.company,b.country,b.address,b.invoice_no,b.contact,b.phone,b.website,b.use_case,b.monthly_volume,b.status,b.credit_limit_usd,b.price_per_mtok,b.review_note,b.reviewed_by,b.reviewed_at,b.created_at,b.updated_at`

func scanBA(row interface{ Scan(...any) error }) (*BillingAccount, error) {
	var b BillingAccount
	err := row.Scan(&b.ID, &b.UserID, &b.Username, &b.Company, &b.Country, &b.Address, &b.InvoiceNo, &b.Contact, &b.Phone, &b.Website, &b.UseCase, &b.MonthlyVolume,
		&b.Status, &b.CreditLimit, &b.PricePerMTok, &b.ReviewNote, &b.ReviewedBy, &b.ReviewedAt, &b.CreatedAt, &b.UpdatedAt)
	return &b, err
}

func (a *App) billingAccount(uid int64) *BillingAccount {
	b, err := scanBA(a.db.QueryRow(`SELECT `+baCols+` FROM billing_accounts b LEFT JOIN users u ON u.id=b.user_id WHERE b.user_id=?`, uid))
	if err != nil {
		return nil
	}
	a.fillBA(b)
	return b
}

func (b *BillingAccount) price(def float64) float64 {
	if b.PricePerMTok > 0 {
		return b.PricePerMTok
	}
	return def
}

func monthRange(month string) (string, string) {
	t, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		now := time.Now()
		t = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	}
	return t.Format("2006-01-02"), t.AddDate(0, 1, 0).Format("2006-01-02")
}

func (a *App) tokensBetween(uid int64, from, to string) int64 {
	var n int64
	a.db.QueryRow(`SELECT COALESCE(SUM(prompt_tokens+completion_tokens),0) FROM `+usageUnion+` WHERE uid=? AND date>=? AND date<?`, uid, from, to).Scan(&n)
	return n
}

func (a *App) fillBA(b *BillingAccount) {
	from, to := monthRange(time.Now().Format("2006-01"))
	b.MonthTokens = a.tokensBetween(b.UserID, from, to)
	b.MonthUSD = math.Round(float64(b.MonthTokens)/1e6*b.price(a.portal().PostpaidPrice)*100) / 100
}

// postpaidAllows: (true, nil) when the user is billed monthly and may call models now.
func (a *App) postpaidAllows(uid int64) (bool, error) {
	var status string
	var limit, price float64
	if a.db.QueryRow(`SELECT status,credit_limit_usd,price_per_mtok FROM billing_accounts WHERE user_id=?`, uid).Scan(&status, &limit, &price) != nil {
		return false, nil
	}
	switch status {
	case "suspended":
		return false, errPostpaidSuspended
	case "approved":
		if limit > 0 {
			b := &BillingAccount{UserID: uid, PricePerMTok: price}
			a.fillBA(b)
			if b.MonthUSD >= limit {
				return false, errPostpaidLimit
			}
		}
		return true, nil
	}
	return false, nil // pending / rejected: prepaid rules apply
}

func (a *App) hMyPostpaid(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	writeJSON(w, 200, map[string]any{"account": a.billingAccount(u.ID), "default_price": a.portal().PostpaidPrice})
}

func (a *App) hPostpaidApply(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in BillingAccount
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	trim := func(s *string, n int) {
		*s = strings.TrimSpace(*s)
		if len([]rune(*s)) > n {
			*s = string([]rune(*s)[:n])
		}
	}
	trim(&in.Company, 120)
	trim(&in.Address, 300)
	trim(&in.InvoiceNo, 40)
	trim(&in.Contact, 80)
	trim(&in.Phone, 40)
	trim(&in.Website, 200)
	trim(&in.UseCase, 2000)
	trim(&in.MonthlyVolume, 80)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	if in.Company == "" || len(in.Country) != 2 || in.Address == "" || in.Contact == "" || in.UseCase == "" {
		writeCode(w, 400, "missing_fields", "请填写公司名、总部所在国家、地址、联系人和用途")
		return
	}
	c := a.portal()
	if c.countryBlocked(in.Country) {
		writeCode(w, 403, "region_blocked", "很抱歉，本服务暂不向该国家或地区的企业提供")
		return
	}
	ac, _ := a.account(u.ID)
	if ac == nil || ac.NeedsOnboarding || (ac.Source != "" && !ac.EmailVerified) {
		writeCode(w, 403, "need_verify", "请先验证邮箱并同意服务条款")
		return
	}
	cur := a.billingAccount(u.ID)
	now := time.Now().Unix()
	if cur != nil && (cur.Status == "approved" || cur.Status == "suspended") {
		writeCode(w, 400, "already_approved", "企业账户已审核通过，如需修改信息请联系我们")
		return
	}
	if cur == nil {
		_, err := a.db.Exec(`INSERT INTO billing_accounts(user_id,company,country,address,invoice_no,contact,phone,website,use_case,monthly_volume,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,'pending',?,?)`,
			u.ID, in.Company, in.Country, in.Address, in.InvoiceNo, in.Contact, in.Phone, in.Website, in.UseCase, in.MonthlyVolume, now, now)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	} else {
		a.db.Exec(`UPDATE billing_accounts SET company=?,country=?,address=?,invoice_no=?,contact=?,phone=?,website=?,use_case=?,monthly_volume=?,status='pending',updated_at=? WHERE user_id=?`,
			in.Company, in.Country, in.Address, in.InvoiceNo, in.Contact, in.Phone, in.Website, in.UseCase, in.MonthlyVolume, now, u.ID)
	}
	a.audit(u, panelIP(r), "postpaid_apply", in.Company, map[string]string{"country": in.Country})
	writeJSON(w, 200, a.billingAccount(u.ID))
}

func (a *App) hBillingAccounts(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT ` + baCols + ` FROM billing_accounts b LEFT JOIN users u ON u.id=b.user_id ORDER BY CASE b.status WHEN 'pending' THEN 0 ELSE 1 END, b.updated_at DESC`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	list := []*BillingAccount{}
	for rows.Next() {
		if b, err := scanBA(rows); err == nil {
			list = append(list, b)
		}
	}
	rows.Close()
	for _, b := range list {
		a.fillBA(b)
	}
	writeJSON(w, 200, map[string]any{"accounts": list, "default_price": a.portal().PostpaidPrice})
}

func (a *App) hBillingAccountReview(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Status       string   `json:"status"`
		CreditLimit  *float64 `json:"credit_limit_usd"`
		PricePerMTok *float64 `json:"price_per_mtok"`
		ReviewNote   *string  `json:"review_note"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var uid int64
	if a.db.QueryRow(`SELECT user_id FROM billing_accounts WHERE id=?`, id).Scan(&uid) != nil {
		writeErr(w, 404, "企业账户不存在")
		return
	}
	me := currentUser(r)
	now := time.Now().Unix()
	if in.Status != "" {
		switch in.Status {
		case "approved", "rejected", "suspended", "pending":
		default:
			writeErr(w, 400, "状态不正确")
			return
		}
		a.db.Exec(`UPDATE billing_accounts SET status=?, reviewed_by=?, reviewed_at=?, updated_at=? WHERE id=?`, in.Status, me.Username, now, now, id)
	}
	if in.CreditLimit != nil && *in.CreditLimit >= 0 {
		a.db.Exec(`UPDATE billing_accounts SET credit_limit_usd=? WHERE id=?`, *in.CreditLimit, id)
	}
	if in.PricePerMTok != nil && *in.PricePerMTok >= 0 {
		a.db.Exec(`UPDATE billing_accounts SET price_per_mtok=? WHERE id=?`, *in.PricePerMTok, id)
	}
	if in.ReviewNote != nil {
		a.db.Exec(`UPDATE billing_accounts SET review_note=? WHERE id=?`, strings.TrimSpace(*in.ReviewNote), id)
	}
	invalidatePlanCache(uid)
	a.audit(me, panelIP(r), "postpaid_review", strconv.FormatInt(id, 10), in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hStatements: per-account usage and amount for a month, with the recorded invoice status.
func (a *App) hStatements(w http.ResponseWriter, r *http.Request) {
	month := r.URL.Query().Get("month")
	if _, err := time.Parse("2006-01", month); err != nil {
		month = time.Now().AddDate(0, -1, 0).Format("2006-01")
	}
	from, to := monthRange(month)
	def := a.portal().PostpaidPrice
	rows, err := a.db.Query(`SELECT ` + baCols + ` FROM billing_accounts b LEFT JOIN users u ON u.id=b.user_id WHERE b.status IN ('approved','suspended') ORDER BY b.company`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	accts := []*BillingAccount{}
	for rows.Next() {
		if b, err := scanBA(rows); err == nil {
			accts = append(accts, b)
		}
	}
	rows.Close()
	type line struct {
		Account   *BillingAccount `json:"account"`
		Tokens    int64           `json:"tokens"`
		AmountUSD float64         `json:"amount_usd"`
		Status    string          `json:"status"` // "" (not issued) | issued | paid
		Issued    float64         `json:"issued_usd"`
	}
	out := []line{}
	for _, b := range accts {
		l := line{Account: b, Tokens: a.tokensBetween(b.UserID, from, to)}
		l.AmountUSD = math.Round(float64(l.Tokens)/1e6*b.price(def)*100) / 100
		a.db.QueryRow(`SELECT status,amount_usd FROM postpaid_statements WHERE account_id=? AND month=?`, b.ID, month).Scan(&l.Status, &l.Issued)
		out = append(out, l)
	}
	writeJSON(w, 200, map[string]any{"month": month, "lines": out})
}

func (a *App) hStatementSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID int64   `json:"account_id"`
		Month     string  `json:"month"`
		Status    string  `json:"status"` // issued | paid
		Tokens    int64   `json:"tokens"`
		AmountUSD float64 `json:"amount_usd"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if _, err := time.Parse("2006-01", in.Month); err != nil || (in.Status != "issued" && in.Status != "paid") {
		writeErr(w, 400, "参数错误")
		return
	}
	now := time.Now().Unix()
	paid := int64(0)
	if in.Status == "paid" {
		paid = now
	}
	_, err := a.db.Exec(`INSERT INTO postpaid_statements(account_id,month,tokens,amount_usd,status,created_at,paid_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(account_id,month) DO UPDATE SET status=excluded.status, paid_at=excluded.paid_at`, in.AccountID, in.Month, in.Tokens, in.AmountUSD, in.Status, now, paid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "statement_"+in.Status, fmt.Sprintf("%d/%s", in.AccountID, in.Month), in)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// hMyStatements: the customer's own monthly statements.
func (a *App) hMyStatements(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	rows, err := a.db.Query(`SELECT s.month,s.tokens,s.amount_usd,s.status,s.created_at,s.paid_at FROM postpaid_statements s JOIN billing_accounts b ON b.id=s.account_id WHERE b.user_id=? ORDER BY s.month DESC`, currentUser(r).ID)
	if err == nil {
		for rows.Next() {
			var m string
			var t, c, p int64
			var amt float64
			var st string
			rows.Scan(&m, &t, &amt, &st, &c, &p)
			out = append(out, map[string]any{"month": m, "tokens": t, "amount_usd": amt, "status": st, "created_at": c, "paid_at": p})
		}
		rows.Close()
	}
	writeJSON(w, 200, out)
}
