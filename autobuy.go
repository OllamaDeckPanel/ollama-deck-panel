// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Automatic purchase (自动续费 / 自动充值). A customer opts in by picking a product, when to buy it
// (when the plan expires and/or when few tokens are left) and a monthly spending cap, and saves a
// payment method with Stripe or with a payment file that has a "charge" section. Nothing is ever
// charged without that consent, and it pauses by itself when the price or contents of the product
// change, when the cap is reached, or after repeated failures.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type AutoBuy struct {
	ID           int64   `json:"id"`
	UserID       int64   `json:"user_id"`
	Status       string  `json:"status"` // off | waiting (payment method not saved yet) | on | paused
	Channel      string  `json:"channel"`
	ProductID    int64   `json:"product_id"`
	Terms        string  `json:"-"` // what the customer agreed to; a change pauses it
	OnExpiry     bool    `json:"on_expiry"`
	OnLow        bool    `json:"on_low"`
	ThresholdPct int64   `json:"threshold_pct"`
	Cap          float64 `json:"cap"`
	Currency     string  `json:"currency"` // of the cap
	TokenEnc     string  `json:"-"`
	TokenLabel   string  `json:"token_label"`
	SetupRef     string  `json:"-"`
	ConsentAt    int64   `json:"consent_at"`
	Fails        int     `json:"-"`
	NextTry      int64   `json:"-"`
	LastError    string  `json:"last_error"`
	Noticed      int64   `json:"-"` // expiry date the customer was last notified about
}

const autoCols = `id,user_id,status,channel,product_id,terms,on_expiry,on_low,threshold_pct,cap_usd,currency,token_enc,token_label,setup_ref,consent_at,fails,next_try,last_error,noticed`

func scanAuto(row interface{ Scan(...any) error }) (*AutoBuy, error) {
	var b AutoBuy
	err := row.Scan(&b.ID, &b.UserID, &b.Status, &b.Channel, &b.ProductID, &b.Terms, &b.OnExpiry, &b.OnLow, &b.ThresholdPct, &b.Cap, &b.Currency, &b.TokenEnc, &b.TokenLabel, &b.SetupRef,
		&b.ConsentAt, &b.Fails, &b.NextTry, &b.LastError, &b.Noticed)
	return &b, err
}

func (a *App) autoBuy(uid int64) *AutoBuy {
	b, err := scanAuto(a.db.QueryRow(`SELECT `+autoCols+` FROM auto_buy WHERE user_id=?`, uid))
	if err != nil {
		return nil
	}
	return b
}

// productTerms is the part of a product the customer consented to buy repeatedly.
func productTerms(p Product) string {
	return fmt.Sprintf("%s / %d tokens / %d monthly / %d days", fmtMoney(p.Price, p.Currency), p.TokenQuota, p.MonthlyQuota, p.ValidDays)
}

// autoSpent: automatic purchases of this calendar month in one currency, including ones still in
// progress. The error matters: without it a purchase before a currency change would escape the cap.
func (a *App) autoSpent(uid int64, cur string) (float64, error) {
	now := time.Now()
	f := a.fx()
	rows, err := a.db.Query(`SELECT currency,SUM(amount_usd) FROM orders WHERE user_id=? AND auto_kind<>'' AND status IN ('paid','pending') AND created_at>=? GROUP BY currency`,
		uid, time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local).Unix())
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	sum := 0.0
	for rows.Next() {
		var c string
		var v float64
		if err := rows.Scan(&c, &v); err != nil {
			return 0, err
		}
		r, err := f.rate(c, cur)
		if err != nil {
			return 0, err
		}
		sum += v * r
	}
	return roundMoney(sum, cur), rows.Err()
}

// ---------- customer ----------

func (a *App) hAutoBuy(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	b := a.autoBuy(uid)
	if b != nil && b.Status == "off" {
		b = nil
	}
	out := map[string]any{"available": a.portal().AutoBuy, "settings": b}
	if b != nil {
		if s, err := a.autoSpent(uid, b.Currency); err == nil {
			out["spent"] = s
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hAutoBuySave(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	pc := a.portal()
	var in struct {
		ProductID    int64   `json:"product_id"`
		Channel      string  `json:"channel"`
		OnExpiry     bool    `json:"on_expiry"`
		OnLow        bool    `json:"on_low"`
		ThresholdPct int64   `json:"threshold_pct"`
		Cap          float64 `json:"cap"`
		Accept       bool    `json:"accept"`
		Price        float64 `json:"price"` // the price shown next to the consent box
		Currency     string  `json:"currency"`
		shownAmount
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !pc.AutoBuy {
		writeCode(w, 403, "auto_off", "自动购买暂未开放")
		return
	}
	if !in.Accept {
		writeCode(w, 400, "auto_consent", "请先勾选同意自动扣款")
		return
	}
	pr, ac := a.checkoutGuard(w, r, in.ProductID)
	if ac == nil {
		return
	}
	if math.Abs(in.Price-pr.Price) > 0.001 || in.Currency != pr.Currency {
		writeCode(w, 409, "price_changed", "商品价格已变化，请刷新后重新确认")
		return
	}
	if pr.TokenQuota <= 0 {
		in.OnLow = false // unlimited products never run low
	}
	if !in.OnExpiry && !in.OnLow {
		writeCode(w, 400, "auto_trigger", "请至少选择一种自动购买的时机")
		return
	}
	if in.ThresholdPct < 1 || in.ThresholdPct > 50 {
		in.ThresholdPct = 10
	}
	if in.Cap < pr.Price || in.Cap > max(100000, pr.Price*1000) || validMoney(in.Cap, pr.Currency) != nil {
		writeCode(w, 400, "auto_cap", "每月上限不能低于商品价格")
		return
	}
	ok := in.Channel == "stripe" && pc.stripeReady()
	var q quote
	var qerr error
	if in.Channel != "stripe" {
		c, err := a.payChannel(in.Channel)
		if ok = err == nil && a.channelLive(c, pc.PublicURL) && c.File.Charge != nil; ok {
			q, qerr = c.quote(a.fx(), pr)
		}
	} else {
		q, qerr = a.stripeQuote(pr)
	}
	if ok && qerr == nil && !in.matches(q) {
		writeCode(w, 409, "price_changed", "价格已变化，请刷新后重新确认")
		return
	}
	if !ok || qerr != nil {
		writeCode(w, 503, "pay_off", "该支付方式暂不可用")
		return
	}
	now := time.Now().Unix()
	cur := a.autoBuy(u.ID)
	status := "waiting"
	if cur != nil && cur.TokenEnc != "" && cur.Channel == in.Channel && (cur.Status == "on" || cur.LastError == "price_changed") {
		status = "on" // the saved payment method is reused, unless it was the reason for the pause
	} else if cur != nil && cur.TokenEnc != "" {
		a.forgetMethod(u.ID)
	}
	_, err := a.db.Exec(`INSERT INTO auto_buy(user_id,status,channel,product_id,terms,on_expiry,on_low,threshold_pct,cap_usd,currency,consent_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET status=excluded.status, channel=excluded.channel, product_id=excluded.product_id, terms=excluded.terms, on_expiry=excluded.on_expiry, on_low=excluded.on_low,
		threshold_pct=excluded.threshold_pct, cap_usd=excluded.cap_usd, currency=excluded.currency, consent_at=excluded.consent_at, updated_at=excluded.updated_at, fails=0, next_try=0, last_error='', setup_ref=''`,
		u.ID, status, in.Channel, pr.ID, productTerms(pr), b2i(in.OnExpiry), b2i(in.OnLow), in.ThresholdPct, in.Cap, pr.Currency, now, now)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(u, panelIP(r), "autobuy_consent", pr.Name, map[string]any{"terms": productTerms(pr), "channel": in.Channel, "on_expiry": in.OnExpiry, "on_low": in.OnLow, "threshold_pct": in.ThresholdPct, "cap": fmtMoney(in.Cap, pr.Currency), "charged": q})
	if status == "on" {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if in.Channel != "stripe" {
		// these channels save the payment method together with a first purchase
		a.checkoutFile(w, r, u, ac, pr, in.Channel, true, in.shownAmount)
		return
	}
	secret, _ := a.decrypt(pc.Stripe.SecretEnc)
	uid := strconv.FormatInt(u.ID, 10)
	base := a.baseURL(r)
	form := url.Values{
		"mode": {"setup"}, "currency": {strings.ToLower(q.Currency)}, "payment_method_types[0]": {"card"}, "customer_creation": {"always"},
		"customer_email": {ac.Email}, "client_reference_id": {uid}, "metadata[user_id]": {uid},
		"success_url": {base + "/#/billing?auto=1"}, "cancel_url": {base + "/#/billing?cancelled=1"},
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
	if err := stripeCall(ctx, "POST", secret, "/v1/checkout/sessions", form, "", &sess); err != nil || sess.URL == "" {
		writeCode(w, 502, "pay_failed", "打开支付页面失败："+fmt.Sprint(err))
		return
	}
	a.db.Exec(`UPDATE auto_buy SET setup_ref=? WHERE user_id=?`, sess.ID, u.ID)
	writeJSON(w, 200, payStart{URL: sess.URL})
}

func (a *App) hAutoBuyOff(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	a.stopAuto(u.ID)
	a.audit(u, panelIP(r), "autobuy_off", "", nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) stopAuto(uid int64) {
	a.db.Exec(`UPDATE auto_buy SET status='off', setup_ref='', updated_at=? WHERE user_id=?`, time.Now().Unix(), uid)
	a.forgetMethod(uid)
}

type stripeMethod struct {
	Customer string `json:"customer"`
	Method   string `json:"method"`
}

// forgetMethod deletes the saved payment method, at Stripe too.
func (a *App) forgetMethod(uid int64) {
	b := a.autoBuy(uid)
	if b == nil || b.TokenEnc == "" {
		return
	}
	a.db.Exec(`UPDATE auto_buy SET token_enc='', token_label='' WHERE user_id=?`, uid)
	tok, _ := a.decrypt(b.TokenEnc)
	secret, _ := a.decrypt(a.portal().Stripe.SecretEnc)
	var m stripeMethod
	if b.Channel != "stripe" || secret == "" || json.Unmarshal([]byte(tok), &m) != nil || m.Method == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var out any
		if err := stripeCall(ctx, "POST", secret, "/v1/payment_methods/"+url.PathEscape(m.Method)+"/detach", url.Values{}, "", &out); err != nil {
			log.Printf("stripe detach: %v", err)
		}
	}()
}

// stripeSetupDone: the customer saved a card in Stripe Checkout (setup mode).
func (a *App) stripeSetupDone(ctx context.Context, session, customer, intent string) error {
	b, err := scanAuto(a.db.QueryRow(`SELECT `+autoCols+` FROM auto_buy WHERE setup_ref=? AND setup_ref<>''`, session))
	if err != nil {
		return nil // abandoned or already done
	}
	if customer == "" || intent == "" {
		return errors.New("setup session without customer")
	}
	secret, _ := a.decrypt(a.portal().Stripe.SecretEnc)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var si struct {
		Status        string `json:"status"`
		PaymentMethod struct {
			ID   string `json:"id"`
			Card struct {
				Brand string `json:"brand"`
				Last4 string `json:"last4"`
			} `json:"card"`
		} `json:"payment_method"`
	}
	if err := stripeCall(ctx, "GET", secret, "/v1/setup_intents/"+url.PathEscape(intent)+"?expand[]=payment_method", nil, "", &si); err != nil {
		return err
	}
	if si.Status != "succeeded" || si.PaymentMethod.ID == "" {
		return fmt.Errorf("setup intent %s", si.Status)
	}
	tok, _ := json.Marshal(stripeMethod{customer, si.PaymentMethod.ID})
	return a.saveMethod(b, string(tok), strings.TrimSpace(si.PaymentMethod.Card.Brand+" •••• "+si.PaymentMethod.Card.Last4))
}

func (a *App) saveMethod(b *AutoBuy, token, label string) error {
	enc, err := a.encrypt(token)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`UPDATE auto_buy SET token_enc=?, token_label=?, setup_ref='', status='on', fails=0, next_try=?, last_error='', updated_at=? WHERE id=? AND status='waiting'`,
		enc, label, time.Now().Unix()+120, time.Now().Unix(), b.ID)
	a.audit(&User{ID: b.UserID}, "", "autobuy_on", b.Channel, map[string]string{"method": label})
	return err
}

// autoMethodSaved: a payment-file purchase came back with a reusable token.
func (a *App) autoMethodSaved(uid int64, channel, no, token, label string) {
	if b := a.autoBuy(uid); b != nil && b.Status == "waiting" && b.Channel == channel {
		a.saveMethod(b, token, label)
	}
}

// ---------- charging ----------

// autoDue decides whether to buy now: "expiry", "low" or "".
func autoDue(b *AutoBuy, p *UserPlan, quota int64, now int64) string {
	if p == nil || now < b.NextTry {
		return ""
	}
	// an hour early so that service does not stop; not for plans that ended days ago
	if b.OnExpiry && p.ExpiresAt > 0 && now >= p.ExpiresAt-3600 {
		if now < p.ExpiresAt+3*86400 {
			return "expiry"
		}
		return ""
	}
	if b.OnLow && !p.Expired && p.TokenQuota > 0 && quota > 0 && p.TokenQuota-p.Used <= quota*b.ThresholdPct/100 {
		return "low"
	}
	return ""
}

func (a *App) autoTick(ctx context.Context) {
	a.autoResolve(ctx)
	pc := a.portal()
	if !pc.AutoBuy {
		return
	}
	rows, err := a.db.Query(`SELECT `+autoCols+` FROM auto_buy WHERE status='on' AND next_try<=?`, time.Now().Unix())
	if err != nil {
		return
	}
	list := []*AutoBuy{}
	for rows.Next() {
		if b, err := scanAuto(rows); err == nil {
			list = append(list, b)
		}
	}
	rows.Close()
	for _, b := range list {
		if ctx.Err() != nil {
			return
		}
		a.autoOne(ctx, pc, b)
	}
}

func (a *App) autoOne(ctx context.Context, pc PortalConfig, b *AutoBuy) {
	var disabled bool
	a.db.QueryRow(`SELECT disabled FROM users WHERE id=?`, b.UserID).Scan(&disabled)
	ac, err := a.account(b.UserID)
	if err != nil || disabled || ac.NeedsOnboarding || ac.Email == "" || !ac.EmailVerified || pc.countryBlocked(ac.Country) || b.TokenEnc == "" {
		return
	}
	if post, err := a.postpaidAllows(b.UserID); post || err != nil {
		return
	}
	plan := a.currentPlan(b.UserID)
	now := time.Now().Unix()
	pr, perr := a.productByID(b.ProductID)
	if perr != nil || !purchasable(pr) || productTerms(pr) != b.Terms {
		a.pauseAuto(b, "price_changed", ac) // consent covered the old price and contents only
		return
	}
	// a reminder before a renewal, so that the customer can still cancel
	if b.OnExpiry && plan != nil && plan.ExpiresAt > now && plan.ExpiresAt < now+3*86400 && b.Noticed != plan.ExpiresAt {
		a.db.Exec(`UPDATE auto_buy SET noticed=? WHERE id=?`, plan.ExpiresAt, b.ID)
		a.autoMail(ac, "auto_soon", fmt.Sprintf("%s  %s  (%s)", pr.Name, fmtMoney(pr.Price, pr.Currency), time.Unix(plan.ExpiresAt, 0).UTC().Format("2006-01-02 UTC")))
	}
	kind := autoDue(b, plan, pr.TokenQuota, now)
	if kind == "" {
		return
	}
	var open int
	a.db.QueryRow(`SELECT COUNT(*) FROM orders WHERE user_id=? AND auto_kind<>'' AND status='pending'`, b.UserID).Scan(&open)
	if open > 0 {
		return // the previous one is not decided yet
	}
	spent, err := a.autoSpent(b.UserID, pr.Currency)
	if err != nil {
		log.Printf("autobuy user %d: %v", b.UserID, err)
		return
	}
	if spent+pr.Price > b.Cap+0.001 {
		if b.LastError != "cap" {
			a.autoMail(ac, "auto_cap", fmt.Sprintf("%s  %s / %s", pr.Name, fmtMoney(pr.Price, pr.Currency), fmtMoney(b.Cap, b.Currency)))
		}
		a.db.Exec(`UPDATE auto_buy SET last_error='cap', next_try=? WHERE id=?`, now+3600, b.ID)
		return
	}
	var oid int64
	if b.Channel == "stripe" {
		if !pc.stripeReady() {
			return
		}
		q, qerr := a.stripeQuote(pr)
		if qerr != nil {
			log.Printf("autobuy user %d: %v", b.UserID, qerr)
			return
		}
		if oid, err = a.stripeOrder(ac, pr, q, "", kind); err == nil {
			a.chargeStripe(ctx, b, oid)
		}
	} else {
		c, cerr := a.payChannel(b.Channel)
		if cerr != nil || !a.channelLive(c, pc.PublicURL) || c.File.Charge == nil {
			return
		}
		q, qerr := c.quote(a.fx(), pr)
		if qerr != nil {
			log.Printf("autobuy user %d: %v", b.UserID, qerr)
			return
		}
		var vars map[string]string
		if oid, vars, err = a.newFileOrder(c, strings.TrimRight(pc.PublicURL, "/"), ac, pr, q, "", kind, false); err == nil {
			a.chargeFile(ctx, c, b, oid, vars)
		}
	}
	if err != nil {
		log.Printf("autobuy user %d: %v", b.UserID, err)
	}
}

// chargeStripe charges the saved card. The idempotency key is the order, so repeating the call
// after a network problem can never charge twice.
func (a *App) chargeStripe(ctx context.Context, b *AutoBuy, oid int64) {
	secret, _ := a.decrypt(a.portal().Stripe.SecretEnc)
	tok, _ := a.decrypt(b.TokenEnc)
	var m stripeMethod
	var name string
	json.Unmarshal([]byte(tok), &m)
	a.db.QueryRow(`SELECT product_name FROM orders WHERE id=?`, oid).Scan(&name)
	minor, cur, err := a.orderDue(oid)
	if err != nil {
		log.Printf("autobuy order %d: %v", oid, err)
		return
	}
	id := strconv.FormatInt(oid, 10)
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var pi struct {
		ID             string `json:"id"`
		Status         string `json:"status"`
		AmountReceived int64  `json:"amount_received"`
		Currency       string `json:"currency"`
	}
	err = stripeCall(ctx, "POST", secret, "/v1/payment_intents", url.Values{
		"amount": {strconv.FormatInt(minor, 10)}, "currency": {strings.ToLower(cur)}, "customer": {m.Customer}, "payment_method": {m.Method}, "payment_method_types[0]": {"card"},
		"off_session": {"true"}, "confirm": {"true"}, "description": {name}, "metadata[order_id]": {id}, "metadata[user_id]": {strconv.FormatInt(b.UserID, 10)},
	}, "ollamadeck-"+sha256hex(string(a.masterKey) + "/order/" + id)[:32], &pi)
	var se *stripeErr
	switch {
	case errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Status != 409 && se.Status != 429:
		code := "declined"
		if se.Code == "authentication_required" || se.DeclineCode == "authentication_required" {
			code = "auth"
		}
		a.autoFailed(oid, code)
	case err != nil:
		log.Printf("autobuy order %d: %v (will retry)", oid, err) // unknown: autoResolve repeats it
	case pi.Status == "succeeded":
		if err := a.fulfilOrder(oid, pi.ID, pi.AmountReceived, pi.Currency); err != nil {
			a.audit(nil, "", "order_fulfil_failed", id, err.Error())
		}
	case pi.Status == "requires_action" || pi.Status == "requires_payment_method" || pi.Status == "canceled":
		a.autoFailed(oid, "auth")
	}
	// processing: the webhook finishes it
}

func (a *App) chargeFile(ctx context.Context, c *PayChannel, b *AutoBuy, oid int64, vars map[string]string) {
	tok, _ := a.decrypt(b.TokenEnc)
	vars["saved.token"] = tok
	pc := c.ctx(vars)
	no := vars["order.no"]
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	code, tree, err := pc.send(ctx, c.File.Charge)
	var be *payBuildErr
	if errors.As(err, &be) {
		payLog(c.Slug, "charge", false, no, "", err.Error())
		a.autoFailed(oid, "declined")
		return
	}
	if err != nil {
		payLog(c.Slug, "charge", false, no, "", err.Error()+"；稍后查询结果")
		return // unknown outcome: the query decides, never a second charge
	}
	o, err := pc.outcome(c.File.Charge.Result, treeGet(tree))
	switch {
	case code < 300 && err == nil && o.State != "":
		msg, err := a.settle(c, no, o)
		if err != nil {
			msg = err.Error()
		}
		payLog(c.Slug, "charge", err == nil && o.State == "paid", no, "", msg+" "+o.Error)
	case code >= 400 && code < 500 && code != 408 && code != 409 && code != 429:
		payLog(c.Slug, "charge", false, no, "", fmt.Sprintf("HTTP %d %s", code, o.Error))
		a.autoFailed(oid, "declined")
	default:
		payLog(c.Slug, "charge", false, no, "", fmt.Sprintf("HTTP %d，结果不明，稍后查询", code))
	}
}

// autoResolve finishes automatic orders without a definite answer. Payment-file orders are
// queried by payTick; Stripe charges are repeated with the same idempotency key.
func (a *App) autoResolve(ctx context.Context) {
	now := time.Now().Unix()
	rows, err := a.db.Query(`SELECT id,user_id,provider,provider_ref,checks,checked_at,created_at FROM orders WHERE auto_kind<>'' AND status='pending'`)
	if err != nil {
		return
	}
	type row struct {
		id, uid, checks, at, created int64
		prov, ref                    string
	}
	list := []row{}
	for rows.Next() {
		var x row
		rows.Scan(&x.id, &x.uid, &x.prov, &x.ref, &x.checks, &x.at, &x.created)
		list = append(list, x)
	}
	rows.Close()
	for _, x := range list {
		switch b := a.autoBuy(x.uid); {
		case now-x.created > 20*3600: // Stripe keeps idempotency keys for 24 hours
			a.autoFailed(x.id, "timeout")
		case x.prov == "stripe" && b != nil && b.TokenEnc != "" && b.Channel == "stripe" && now-max(x.at, x.created) >= min(int64(60)<<min(x.checks, 6), 3600):
			a.db.Exec(`UPDATE orders SET checks=checks+1, checked_at=? WHERE id=?`, now, x.id)
			a.chargeStripe(ctx, b, x.id)
		}
	}
}

func (a *App) autoPaid(uid, oid int64) {
	a.db.Exec(`UPDATE auto_buy SET fails=0, last_error='', next_try=? WHERE user_id=?`, time.Now().Unix()+600, uid)
	if ac, err := a.account(uid); err == nil {
		name, amount := a.orderText(oid)
		a.autoMail(ac, "auto_paid", fmt.Sprintf("#%d  %s  %s", oid, name, amount))
	}
}

// orderText is an order's product and amount for mails, e.g. "9.90 USD (1480 JPY)".
func (a *App) orderText(oid int64) (name, amount string) {
	var v float64
	var minor int64
	var cur, pay string
	a.db.QueryRow(`SELECT product_name,amount_usd,currency,pay_currency,pay_minor FROM orders WHERE id=?`, oid).Scan(&name, &v, &cur, &pay, &minor)
	amount = fmtMoney(v, cur)
	if pay != "" && pay != cur {
		amount += " (" + fmtMinor(minor, currencyDecimals(pay)) + " " + pay + ")"
	}
	return name, amount
}

// autoFailed records a definite failure of an automatic order: try again after 6 and 24 hours,
// then pause. Reasons a retry can't fix pause at once.
func (a *App) autoFailed(oid int64, code string) {
	res, err := a.db.Exec(`UPDATE orders SET status='failed' WHERE id=? AND status='pending' AND auto_kind<>''`, oid)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	var uid int64
	a.db.QueryRow(`SELECT user_id FROM orders WHERE id=?`, oid).Scan(&uid)
	a.audit(&User{ID: uid}, "", "autobuy_failed", strconv.FormatInt(oid, 10), code)
	b := a.autoBuy(uid)
	ac, err := a.account(uid)
	if b == nil || b.Status != "on" || err != nil {
		return
	}
	if code != "declined" || b.Fails >= 2 {
		a.pauseAuto(b, code, ac)
		return
	}
	a.db.Exec(`UPDATE auto_buy SET fails=fails+1, last_error=?, next_try=? WHERE id=?`, code, time.Now().Unix()+[]int64{6 * 3600, 24 * 3600}[min(b.Fails, 1)], b.ID)
	name, amount := a.orderText(oid)
	a.autoMail(ac, "auto_failed", name+"  "+amount)
}

func (a *App) pauseAuto(b *AutoBuy, code string, ac *Account) {
	a.db.Exec(`UPDATE auto_buy SET status='paused', last_error=?, updated_at=? WHERE id=?`, code, time.Now().Unix(), b.ID)
	a.audit(&User{ID: b.UserID}, "", "autobuy_paused", code, nil)
	a.autoMail(ac, "auto_paused", b.TokenLabel)
}

// autoMail tells the customer about an automatic purchase in their language.
func (a *App) autoMail(ac *Account, kind, detail string) {
	pc := a.portal()
	if !pc.mailReady() || ac.Email == "" || !ac.EmailVerified {
		return
	}
	link := strings.TrimRight(pc.PublicURL, "/") + "/#/billing"
	go func() {
		if err := a.sendTemplateMail(ac.Email, ac.Locale, kind, strings.TrimSpace(detail+"\n\n"+link)); err != nil {
			log.Printf("autobuy mail: %v", err)
		}
	}()
}

// ---------- admin ----------

func (a *App) hAutoBuyList(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(`SELECT b.user_id,u.username,b.status,b.channel,COALESCE(p.name,''),b.terms,b.on_expiry,b.on_low,b.threshold_pct,b.cap_usd,b.currency,b.token_label,b.consent_at,b.last_error
		FROM auto_buy b JOIN users u ON u.id=b.user_id LEFT JOIN products p ON p.id=b.product_id WHERE b.status<>'off' ORDER BY b.updated_at DESC LIMIT 500`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var uid, pct, at int64
		var user, st, ch, prod, terms, label, le, cur string
		var ex, low bool
		var limit float64
		rows.Scan(&uid, &user, &st, &ch, &prod, &terms, &ex, &low, &pct, &limit, &cur, &label, &at, &le)
		out = append(out, map[string]any{"user_id": uid, "username": user, "status": st, "channel": ch, "product": prod, "terms": terms, "on_expiry": ex, "on_low": low, "threshold_pct": pct,
			"cap": limit, "currency": cur, "token_label": label, "consent_at": at, "last_error": le})
	}
	writeJSON(w, 200, out)
}

func (a *App) hAutoBuyStop(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.stopAuto(id)
	a.audit(currentUser(r), panelIP(r), "autobuy_stop", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}
