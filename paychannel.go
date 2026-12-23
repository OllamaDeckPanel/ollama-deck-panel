// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Payment channels: installed payment files (see payfile.go) with the admin's settings, the
// checkout and callback handlers for them, and the loop that settles orders whose callback
// did not arrive.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type PayChannel struct {
	Slug        string
	Raw         string
	File        *PayFile
	Enabled     bool
	DisplayName string
	Rate        float64 // units of the channel's currency per 1 Base; 0 = market rate
	MinAmount   float64
	MaxAmount   float64
	Base        string // currency of the rate and the limits
	Sort        int
	Params      map[string]string // secrets decrypted
	UpdatedAt   int64
	UpdatedBy   string
}

// how parameters are stored: secrets encrypted with the panel's master key
type payStored struct {
	Plain map[string]string `json:"plain"`
	Enc   map[string]string `json:"enc"`
}

const payChanCols = `slug,file,enabled,display_name,rate,min_usd,max_usd,currency,sort,params,updated_at,updated_by`

func (a *App) scanChannel(row interface{ Scan(...any) error }) (*PayChannel, error) {
	var c PayChannel
	var params string
	if err := row.Scan(&c.Slug, &c.Raw, &c.Enabled, &c.DisplayName, &c.Rate, &c.MinAmount, &c.MaxAmount, &c.Base, &c.Sort, &params, &c.UpdatedAt, &c.UpdatedBy); err != nil {
		return nil, err
	}
	f, err := parsePayFile([]byte(c.Raw))
	if err != nil {
		return nil, fmt.Errorf("支付文件 %s：%w", c.Slug, err)
	}
	c.File = f
	var st payStored
	json.Unmarshal([]byte(params), &st)
	c.Params = map[string]string{}
	for _, p := range f.Params {
		v := st.Plain[p.Key]
		if p.Type == "secret" {
			v, _ = a.decrypt(st.Enc[p.Key])
		}
		if v == "" {
			v = p.Default
		}
		c.Params[p.Key] = v
	}
	return &c, nil
}

func (a *App) payChannel(slug string) (*PayChannel, error) {
	return a.scanChannel(a.db.QueryRow(`SELECT `+payChanCols+` FROM pay_channels WHERE slug=?`, slug))
}

func (a *App) payChannels() []*PayChannel {
	out := []*PayChannel{}
	rows, err := a.db.Query(`SELECT ` + payChanCols + ` FROM pay_channels ORDER BY sort, id`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		if c, err := a.scanChannel(rows); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func (c *PayChannel) ctx(vars map[string]string) *payCtx {
	return &payCtx{file: c.File, vars: vars, param: c.Params}
}

func (c *PayChannel) currency() string { return c.ctx(nil).currency() }

func (c *PayChannel) name(lang string) string {
	if c.DisplayName != "" {
		return c.DisplayName
	}
	return c.File.Name.get(lang)
}

// missing lists what must be filled in before the channel can be switched on.
func (c *PayChannel) missing(publicURL string) []string {
	out := []string{}
	for _, p := range c.File.Params {
		if p.Required && c.Params[p.Key] == "" {
			out = append(out, p.Label.get("zh-CN"))
		}
	}
	if c.File.Create.Type != "manual" && !strings.HasPrefix(publicURL, "https://") && !payInsecure {
		out = append(out, "对外地址（基本设置里填 https:// 开头的地址，用于接收回调）")
	}
	return out
}

// channelMissing also checks that prices can be converted to the channel's currency.
func (a *App) channelMissing(c *PayChannel, publicURL string) []string {
	out := c.missing(publicURL)
	if _, err := a.fx().quoteIn(1e6, a.baseCurrency(), c.currency(), c.Rate, c.Base); err != nil {
		out = append(out, "汇率（还没有获取到，可以改用固定汇率）")
	}
	return out
}

func (a *App) channelLive(c *PayChannel, publicURL string) bool {
	return c.Enabled && len(a.channelMissing(c, publicURL)) == 0
}

// ---------- recent gateway activity, kept in memory for the admin ----------

type payEvent struct {
	At   int64  `json:"at"`
	Kind string `json:"kind"` // create | notify | query | charge
	OK   bool   `json:"ok"`
	No   string `json:"no"`
	IP   string `json:"ip,omitempty"`
	Msg  string `json:"msg"`
}

var payEvents = struct {
	sync.Mutex
	m map[string][]payEvent
}{m: map[string][]payEvent{}}

func payLog(slug, kind string, ok bool, no, ip, msg string) {
	cut := func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:n]) + "…"
		}
		return s
	}
	payEvents.Lock()
	defer payEvents.Unlock()
	l := append([]payEvent{{time.Now().Unix(), kind, ok, cut(no, 60), ip, cut(msg, 300)}}, payEvents.m[slug]...)
	payEvents.m[slug] = l[:min(len(l), 30)]
}

// ---------- checkout ----------

// payStart tells the browser how to pay: open a page, post a form, show a QR code or instructions.
type payStart struct {
	OrderID      int64             `json:"order_id,omitempty"`
	URL          string            `json:"url,omitempty"`
	Form         map[string]string `json:"form,omitempty"` // posted to URL
	QR           string            `json:"qr,omitempty"`
	Instructions string            `json:"instructions,omitempty"`
}

// payLinkTTL: how long an unpaid order can be continued. Bank transfers take days.
func payLinkTTL(data string) int64 {
	if strings.Contains(data, `"instructions"`) {
		return 30 * 86400
	}
	return 23 * 3600
}

// shopChannels lists the payment methods with the exact amount each product costs there. A product
// that a method does not take is left out of its prices.
func (a *App) shopChannels(r *http.Request, list []Product) []map[string]any {
	pc := a.portal()
	lang := ""
	a.db.QueryRow(`SELECT locale FROM users WHERE id=?`, currentUser(r).ID).Scan(&lang)
	if l := normLocale(r.URL.Query().Get("lang")); l != "" {
		lang = l
	}
	out := []map[string]any{}
	prices := func(of func(Product) (quote, error)) map[string]quote {
		m := map[string]quote{}
		for _, p := range list {
			if q, err := of(p); err == nil {
				m[strconv.FormatInt(p.ID, 10)] = q
			}
		}
		return m
	}
	if pc.stripeReady() {
		out = append(out, map[string]any{"id": "stripe", "name": "", "prices": prices(a.stripeQuote), "auto": pc.AutoBuy})
	}
	f := a.fx()
	for _, c := range a.payChannels() {
		if !a.channelLive(c, pc.PublicURL) {
			continue
		}
		out = append(out, map[string]any{"id": c.Slug, "name": c.name(lang), "description": c.File.Description.get(lang),
			"prices": prices(func(p Product) (quote, error) { return c.quote(f, p) }), "manual": c.File.Create.Type == "manual", "auto": pc.AutoBuy && c.File.Charge != nil})
	}
	return out
}

func (a *App) payVarsFor(c *PayChannel, base, no string, oid int64, usd string, minor int64, cur, product string, days int, ac *Account, ip string) map[string]string {
	now := time.Now()
	amount := fmtMinor(minor, currencyDecimals(cur))
	// "&" separates fields in the text many gateways sign; customers must not be able to add one
	clean := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return ' '
			}
			if r == '&' {
				return '＆'
			}
			return r
		}, s))
	}
	return map[string]string{
		"order.no": no, "order.id": strconv.FormatInt(oid, 10), "order.amount": amount, "order.amount_minor": strconv.FormatInt(minor, 10),
		"order.amount_usd": usd, "order.currency": cur, "order.currency_lower": strings.ToLower(cur),
		"order.product": clean(product), "order.days": strconv.Itoa(days),
		"user.id": strconv.FormatInt(ac.ID, 10), "user.email": clean(ac.Email), "user.locale": ac.Locale, "user.country": ac.Country, "user.ip": ip,
		"notify_url": base + "/panel/api/billing/pay/" + c.Slug + "/notify",
		"return_url": base + "/panel/api/billing/return/" + no,
		"cancel_url": base + "/panel/api/billing/return/" + no + "/cancel",
		"now":        strconv.FormatInt(now.Unix(), 10), "now_ms": strconv.FormatInt(now.UnixMilli(), 10), "now_iso": now.UTC().Format(time.RFC3339),
		"nonce": randString(24),
	}
}

func newPayNo() string { return "OD" + time.Now().UTC().Format("060102150405") + randString(8) }

// usdAmount is the order's amount in US dollars for payment files that use {{order.amount_usd}}.
func (a *App) usdAmount(amount float64, cur string, minor int64, payCur string) (string, error) {
	if payCur == "USD" {
		return fmtMinor(minor, 2), nil
	}
	r, err := a.fx().rate(cur, "USD")
	return strconv.FormatFloat(amount*r, 'f', 2, 64), err
}

// newFileOrder records a pending order for a payment-file channel.
func (a *App) newFileOrder(c *PayChannel, base string, ac *Account, pr Product, q quote, ip, auto string, save bool) (int64, map[string]string, error) {
	usd, err := a.usdAmount(pr.Price, pr.Currency, q.Minor, q.Currency)
	if err != nil && strings.Contains(c.Raw, "order.amount_usd") {
		return 0, nil, err
	}
	no := newPayNo()
	oid, err := a.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,currency,fx_rate,status,provider,country,ip,created_at,pay_no,pay_currency,pay_minor,auto_kind,save_method) VALUES(?,?,?,?,?,?,?,'pending',?,?,?,?,?,?,?,?,?)`,
		ac.ID, ac.Username, pr.ID, pr.Name, pr.Price, pr.Currency, q.Rate, "file:"+c.Slug, ac.Country, ip, time.Now().Unix(), no, q.Currency, q.Minor, auto, b2i(save))
	if err != nil {
		return 0, nil, err
	}
	return oid, a.payVarsFor(c, base, no, oid, usd, q.Minor, q.Currency, pr.Name, pr.ValidDays, ac, ip), nil
}

// checkoutFile starts a payment through a payment-file channel.
func (a *App) checkoutFile(w http.ResponseWriter, r *http.Request, u *User, ac *Account, pr Product, slug string, save bool, shown shownAmount) bool {
	c, err := a.payChannel(slug)
	if err != nil || !a.channelLive(c, a.portal().PublicURL) {
		writeCode(w, 503, "pay_off", "该支付方式暂不可用")
		return false
	}
	q, err := c.quote(a.fx(), pr)
	if err != nil {
		writeCode(w, 503, "pay_off", "该支付方式暂不可用")
		return false
	}
	if !shown.matches(q) {
		writeCode(w, 409, "price_changed", "价格已变化，请刷新后重新确认")
		return false
	}
	oid, vars, err := a.newFileOrder(c, a.baseURL(r), ac, pr, q, panelIP(r), "", save)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	no := vars["order.no"]
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	st, ref, err := c.start(ctx, vars, ac.Locale, save)
	if err != nil {
		a.db.Exec(`UPDATE orders SET status='failed' WHERE id=?`, oid)
		payLog(slug, "create", false, no, "", err.Error())
		writeCode(w, 502, "pay_failed", "创建支付失败，请稍后再试或换一种支付方式")
		return false
	}
	payLog(slug, "create", true, no, "", "已创建")
	b, _ := json.Marshal(st)
	a.db.Exec(`UPDATE orders SET provider_ref=?, pay_data=? WHERE id=? AND status='pending'`, ref, string(b), oid)
	a.audit(u, panelIP(r), "checkout", pr.Name, map[string]any{"order": oid, "amount": fmtMoney(pr.Price, pr.Currency), "charged": q, "channel": slug})
	st.OrderID = oid
	writeJSON(w, 200, st)
	return true
}

func (c *PayChannel) start(ctx context.Context, vars map[string]string, lang string, save bool) (*payStart, string, error) {
	pc := c.ctx(vars)
	q := c.File.Create
	if save && c.File.CreateSave != nil {
		q = c.File.CreateSave
	}
	switch q.Type {
	case "manual":
		return &payStart{Instructions: pc.render(q.Instructions.get(lang), nil)}, "", nil
	case "redirect", "form":
		b, err := pc.build(q)
		if err != nil {
			return nil, "", err
		}
		return &payStart{URL: b.URL, Form: b.Form}, "", nil
	}
	code, tree, err := pc.send(ctx, q)
	if err != nil {
		return nil, "", err
	}
	get := treeGet(tree)
	detail := ""
	if q.Result.Error != "" {
		detail, _ = get(q.Result.Error)
	}
	if code >= 300 || (q.Result.OK != nil && !q.Result.OK.match(get)) {
		return nil, "", fmt.Errorf("网关拒绝了请求（HTTP %d）%s", code, detail)
	}
	st := &payStart{}
	if q.Result.PayURL != "" {
		st.URL, _ = get(q.Result.PayURL)
	}
	if q.Result.QR != "" {
		st.QR, _ = get(q.Result.QR)
	}
	if st.URL != "" { // opened by the customer's browser: never javascript: or the like
		if u, err := url.Parse(st.URL); err != nil || u.Host == "" || (u.Scheme != "https" && !payInsecure) {
			return nil, "", errors.New("网关返回的支付地址不是 https:// 地址")
		}
	}
	if st.URL == "" && st.QR == "" {
		return nil, "", errors.New("网关的返回里没有找到支付地址 " + detail)
	}
	ref := ""
	if q.Result.Ref != "" {
		ref, _ = get(q.Result.Ref)
	}
	return st, ref, nil
}

// ---------- settling ----------

// settle applies a verified outcome to an order of this channel.
func (a *App) settle(c *PayChannel, no string, o payOutcome) (string, error) {
	var oid, minor, uid int64
	var status, cur, kind string
	var save bool
	if no == "" || a.db.QueryRow(`SELECT id,user_id,status,pay_currency,pay_minor,auto_kind,save_method FROM orders WHERE pay_no=? AND provider=?`, no, "file:"+c.Slug).Scan(&oid, &uid, &status, &cur, &minor, &kind, &save) != nil {
		return "", errors.New("订单不存在")
	}
	if o.Order != "" && o.Order != no {
		return "", errors.New("订单号不一致")
	}
	switch o.State {
	case "failed":
		if status == "pending" {
			if kind != "" {
				a.autoFailed(oid, "declined")
			} else {
				a.db.Exec(`UPDATE orders SET status='failed' WHERE id=? AND status='pending'`, oid)
			}
		}
		return "支付失败", nil
	case "paid":
	default:
		return "还没有支付", nil
	}
	got := o.Currency
	if got == "" {
		got = c.currency()
	}
	if got != cur || o.Minor != minor {
		return "", fmt.Errorf("金额不符：应付 %s %s，实付 %s %s", fmtMinor(minor, currencyDecimals(cur)), cur, fmtMinor(o.Minor, currencyDecimals(got)), got)
	}
	if status == "paid" || status == "refunded" {
		return "重复通知，已处理过", nil
	}
	if o.Ref != "" {
		a.db.Exec(`UPDATE orders SET provider_ref=? WHERE id=?`, o.Ref, oid)
	}
	if err := a.grantOrder(oid); err != nil {
		return "", err
	}
	if save && o.Token != "" {
		a.autoMethodSaved(uid, c.Slug, no, o.Token, o.TokenLabel)
	}
	return "已支付，已开通", nil
}

// hPayNotify receives a gateway's callback. Nothing in it is trusted before the signature is checked.
func (a *App) hPayNotify(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	c, err := a.payChannel(slug)
	// a switched-off channel still settles orders customers already paid
	if err != nil || c.File.Notify == nil {
		http.Error(w, "not found", 404)
		return
	}
	n := c.File.Notify
	ip := panelIP(r)
	want := n.Method
	if want == "" {
		want = "POST"
	}
	refuse := func(code int, no, msg string) {
		payLog(slug, "notify", false, no, ip, msg)
		http.Error(w, "refused", code)
	}
	if r.Method != want {
		refuse(405, "", "回调方法是 "+r.Method+"，支付文件里写的是 "+want)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, payReplyMax))
	if err != nil {
		refuse(400, "", "读取失败")
		return
	}
	fields := map[string]string{}
	var tree any
	var get payGet
	if n.Format == "json" {
		if tree, err = decodeTree(raw); err != nil {
			refuse(400, "", "内容不是 JSON")
			return
		}
		if m, ok := tree.(map[string]any); ok {
			for k, v := range m {
				fields[k] = scalar(v)
			}
		}
		get = treeGet(tree)
	} else {
		src := string(raw)
		if n.Format == "query" {
			src = r.URL.RawQuery
		}
		q, err := url.ParseQuery(src)
		if err != nil {
			refuse(400, "", "参数格式不对")
			return
		}
		for k, v := range q {
			if len(v) != 1 {
				refuse(400, "", "参数 "+k+" 重复")
				return
			}
			fields[k] = v[0]
		}
		get = func(p string) (string, bool) { v, ok := fields[p]; return v, ok }
	}
	pc := c.ctx(nil)
	no, _ := get(n.Result.Order)
	if err := pc.verify(n.Verify, fields, tree, raw, r.Header, time.Now()); err != nil {
		refuse(400, no, "验签失败："+err.Error())
		return
	}
	o, err := pc.outcome(n.Result, get)
	if err != nil {
		refuse(400, no, err.Error())
		return
	}
	if o.State != "" {
		msg, err := a.settle(c, o.Order, o)
		if err != nil {
			a.audit(nil, ip, "order_fulfil_failed", no, err.Error())
			refuse(422, no, err.Error())
			return
		}
		payLog(slug, "notify", true, no, ip, msg)
	} else {
		payLog(slug, "notify", true, no, ip, "验签通过，不是支付成功的通知")
	}
	body, ct := "OK", "text/plain; charset=utf-8"
	if n.Reply != nil {
		body = n.Reply.Body
		if n.Reply.ContentType == "application/json" {
			ct = n.Reply.ContentType
		}
	}
	w.Header().Set("Content-Type", ct)
	io.WriteString(w, body)
}

// hPayReturn brings the customer back to the billing page. It decides nothing: the page asks for
// the order's real status.
func (a *App) hPayReturn(w http.ResponseWriter, r *http.Request) {
	var oid int64
	a.db.QueryRow(`SELECT id FROM orders WHERE pay_no=? AND pay_no<>''`, r.PathValue("no")).Scan(&oid)
	to := "/#/billing"
	if strings.HasSuffix(r.URL.Path, "/cancel") {
		to += "?cancelled=1"
	} else if oid > 0 {
		to += "?order=" + strconv.FormatInt(oid, 10)
	}
	// a payment started before the domains were separated may come back to the old address
	http.Redirect(w, r, a.customerBase()+to, http.StatusSeeOther)
}

// queryOrder asks the gateway about an order.
func (a *App) queryOrder(ctx context.Context, oid int64) error {
	var provider, no, ref, cur, product, base string
	var minor int64
	var amount float64
	if err := a.db.QueryRow(`SELECT provider,pay_no,provider_ref,pay_currency,pay_minor,amount_usd,currency,product_name FROM orders WHERE id=? AND status='pending'`, oid).Scan(&provider, &no, &ref, &cur, &minor, &amount, &base, &product); err != nil {
		return err
	}
	slug, ok := strings.CutPrefix(provider, "file:")
	if !ok {
		return errors.New("no query")
	}
	c, err := a.payChannel(slug)
	if err != nil || c.File.Query == nil {
		return errors.New("no query")
	}
	a.db.Exec(`UPDATE orders SET checks=checks+1, checked_at=? WHERE id=?`, time.Now().Unix(), oid)
	usd, err := a.usdAmount(amount, base, minor, cur)
	if err != nil && strings.Contains(c.Raw, "order.amount_usd") {
		return err
	}
	vars := a.payVarsFor(c, strings.TrimRight(a.portal().PublicURL, "/"), no, oid, usd, minor, cur, product, 0, &Account{}, "")
	vars["order.ref"] = ref
	pc := c.ctx(vars)
	code, tree, err := pc.send(ctx, c.File.Query)
	if err != nil {
		payLog(slug, "query", false, no, "", err.Error())
		return err
	}
	if code >= 300 {
		return fmt.Errorf("HTTP %d", code)
	}
	o, err := pc.outcome(c.File.Query.Result, treeGet(tree))
	if err == nil && o.State != "" {
		var msg string
		if msg, err = a.settle(c, no, o); err == nil {
			payLog(slug, "query", true, no, "", msg)
		}
	}
	if err != nil {
		payLog(slug, "query", false, no, "", err.Error())
	}
	return err
}

// hMyOrder: one of the customer's orders; asks the gateway when it is still unpaid.
func (a *App) hMyOrder(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	find := func() *Order {
		for _, o := range a.orders(currentUser(r).ID) {
			if o.ID == id {
				return &o
			}
		}
		return nil
	}
	o := find()
	if o != nil && o.Status == "pending" && strings.HasPrefix(o.Provider, "file:") && rateOK(fmt.Sprintf("payquery:%d", id), 1, 15*time.Second) {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		a.queryOrder(ctx, id)
		cancel()
		o = find()
	}
	if o == nil {
		writeJSON(w, 200, map[string]any{"id": id, "status": "failed"})
		return
	}
	writeJSON(w, 200, o)
}

// payLoop settles orders whose callback was lost, expires old ones and runs automatic purchases.
func (a *App) payLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.fxTick(ctx)
		a.payTick(ctx)
		a.autoTick(ctx)
	}
}

func (a *App) payTick(ctx context.Context) {
	now := time.Now().Unix()
	queryable := []string{}
	for _, c := range a.payChannels() {
		if c.File.Create.Type == "manual" {
			continue
		}
		// a late callback can still settle an expired order
		a.db.Exec(`UPDATE orders SET status='failed' WHERE provider=? AND status='pending' AND auto_kind='' AND created_at<?`, "file:"+c.Slug, now-3*86400)
		if c.File.Query != nil {
			queryable = append(queryable, "file:"+c.Slug)
		}
	}
	rows, err := a.db.Query(`SELECT id,provider,checks,checked_at,created_at FROM orders WHERE status='pending' AND pay_no<>'' AND created_at>? ORDER BY checked_at, id LIMIT 500`, now-2*86400)
	if err != nil {
		return
	}
	due := []int64{}
	for rows.Next() {
		var id, checks, at, created int64
		var prov string
		rows.Scan(&id, &prov, &checks, &at, &created)
		wait := min(int64(60)<<min(checks, 6), 3600) // 1, 2, 4 … 60 minutes
		if slices.Contains(queryable, prov) && now-max(at, created) >= wait {
			due = append(due, id)
		}
	}
	rows.Close()
	for _, id := range due[:min(len(due), 20)] {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		a.queryOrder(c, id)
		cancel()
	}
}

// ---------- admin ----------

func (a *App) channelView(c *PayChannel, r *http.Request) map[string]any {
	pub := a.portal().PublicURL
	params := []map[string]any{}
	for _, p := range c.File.Params {
		m := map[string]any{"key": p.Key, "label": p.Label.get("zh-CN"), "type": p.Type, "required": p.Required, "hint": p.Hint.get("zh-CN"), "multiline": p.Multiline, "default": p.Default}
		if p.Type == "secret" {
			m["set"] = c.Params[p.Key] != ""
		} else {
			m["value"] = c.Params[p.Key]
		}
		opts := []map[string]string{}
		for _, o := range p.Options {
			opts = append(opts, map[string]string{"value": o.Value, "label": o.Label.get("zh-CN")})
		}
		m["options"] = opts
		params = append(params, m)
	}
	payEvents.Lock()
	ev := slices.Clone(payEvents.m[c.Slug])
	payEvents.Unlock()
	if ev == nil {
		ev = []payEvent{}
	}
	caps := map[string]bool{"notify": c.File.Notify != nil, "query": c.File.Query != nil, "auto": c.File.Charge != nil, "manual": c.File.Create.Type == "manual"}
	return map[string]any{"slug": c.Slug, "name": c.File.Name.get("zh-CN"), "description": c.File.Description.get("zh-CN"), "version": c.File.Version, "homepage": c.File.Homepage,
		"enabled": c.Enabled, "live": a.channelLive(c, pub), "missing": a.channelMissing(c, pub), "display_name": c.DisplayName, "currency": c.currency(), "base": c.Base, "rate": c.Rate, "min_amount": c.MinAmount, "max_amount": c.MaxAmount,
		"sort": c.Sort, "params": params, "hosts": c.ctx(nil).allowedHosts(), "caps": caps, "events": ev, "updated_at": c.UpdatedAt, "updated_by": c.UpdatedBy,
		"notify_url": a.baseURL(r) + "/panel/api/billing/pay/" + c.Slug + "/notify"}
}

func (a *App) hPayChannels(w http.ResponseWriter, r *http.Request) {
	list := []map[string]any{}
	for _, c := range a.payChannels() {
		list = append(list, a.channelView(c, r))
	}
	tpls := []map[string]string{}
	es, _ := payTemplates.ReadDir("payfiles")
	for _, e := range es {
		b, _ := payTemplates.ReadFile("payfiles/" + e.Name())
		if f, err := parsePayFile(b); err == nil {
			tpls = append(tpls, map[string]string{"id": f.ID, "name": f.Name.get("zh-CN"), "description": f.Description.get("zh-CN"), "file": string(b)})
		}
	}
	writeJSON(w, 200, map[string]any{"channels": list, "templates": tpls})
}

// hPayUpload checks a payment file and installs it. It always starts switched off, so that the
// admin sees which hosts it contacts before any secret is sent there.
func (a *App) hPayUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		File    string `json:"file"`
		Check   bool   `json:"check"`
		Replace bool   `json:"replace"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	f, err := parsePayFile([]byte(in.File))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var oldVer string
	if old, err := a.payChannel(f.ID); err == nil {
		oldVer = old.File.Version
	}
	if in.Check {
		writeJSON(w, 200, map[string]any{"ok": true, "id": f.ID, "name": f.Name.get("zh-CN"), "version": f.Version, "hosts": f.Hosts, "exists": oldVer})
		return
	}
	if oldVer != "" && !in.Replace {
		writeCode(w, 409, "exists", fmt.Sprintf("已经有 id 为 %s 的支付文件（版本 %s）", f.ID, oldVer))
		return
	}
	now := time.Now().Unix()
	me := currentUser(r)
	if _, err := a.db.Exec(`INSERT INTO pay_channels(slug,file,enabled,params,currency,created_at,updated_at,updated_by) VALUES(?,?,0,'{}',?,?,?,?)
		ON CONFLICT(slug) DO UPDATE SET file=excluded.file, enabled=0, updated_at=excluded.updated_at, updated_by=excluded.updated_by`, f.ID, in.File, a.baseCurrency(), now, now, me.Username); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(me, panelIP(r), "payfile_upload", f.ID, map[string]any{"version": f.Version, "replaced": oldVer, "hosts": f.Hosts, "sha256": sha256hex(in.File)})
	c, err := a.payChannel(f.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, a.channelView(c, r))
}

func (a *App) hPaySave(w http.ResponseWriter, r *http.Request) {
	c, err := a.payChannel(r.PathValue("slug"))
	if err != nil {
		writeErr(w, 404, "支付渠道不存在")
		return
	}
	var in struct {
		Enabled     bool              `json:"enabled"`
		DisplayName string            `json:"display_name"`
		Rate        float64           `json:"rate"`
		MinAmount   float64           `json:"min_amount"`
		MaxAmount   float64           `json:"max_amount"`
		Base        string            `json:"base"` // currency of the rate and the limits
		Sort        int               `json:"sort"`
		Params      map[string]string `json:"params"` // a secret left empty stays as it is, "-" clears it
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if in.Base == "" {
		in.Base = "USD"
	}
	if !a.sameBase(w, in.Base) {
		return
	}
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if in.Rate < 0 || in.Rate > 1e7 || in.MinAmount < 0 || in.MaxAmount < 0 || (in.MaxAmount > 0 && in.MaxAmount < in.MinAmount) || len([]rune(in.DisplayName)) > 60 {
		writeErr(w, 400, "汇率、金额范围或显示名称不正确")
		return
	}
	st := payStored{Plain: map[string]string{}, Enc: map[string]string{}}
	for _, p := range c.File.Params {
		v, given := in.Params[p.Key]
		v = strings.TrimSpace(v)
		if len(v) > 16<<10 {
			writeErr(w, 400, p.Label.get("zh-CN")+"：内容太长")
			return
		}
		if p.Type == "secret" {
			switch {
			case v == "-":
				v = ""
			case v == "":
				v = c.Params[p.Key]
			}
			st.Enc[p.Key], _ = a.encrypt(v)
			c.Params[p.Key] = v
			continue
		}
		if !given {
			v = c.Params[p.Key]
		}
		bad := ""
		if v != "" {
			switch p.Type {
			case "url":
				v = strings.TrimRight(v, "/")
				u, err := url.Parse(v)
				if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !payInsecure) {
					bad = "应为 https:// 开头的地址，不带参数"
				}
			case "number":
				if !reAmount.MatchString(v) {
					bad = "应为数字"
				}
			}
		}
		if p.Type == "select" && !slices.ContainsFunc(p.Options, func(o PayOption) bool { return o.Value == v }) && (v != "" || p.Required) {
			bad = "请选择一项"
		}
		if bad != "" {
			writeErr(w, 400, p.Label.get("zh-CN")+"："+bad)
			return
		}
		st.Plain[p.Key] = v
		c.Params[p.Key] = v
	}
	c.Rate, c.Base = in.Rate, in.Base
	if in.Enabled {
		if c.Rate <= 0 {
			a.ensureRates(r.Context(), c.Base, c.currency())
		}
		if m := a.channelMissing(c, a.portal().PublicURL); len(m) > 0 {
			writeErr(w, 400, "还不能启用，缺少："+strings.Join(m, "、"))
			return
		}
	}
	b, _ := json.Marshal(st)
	me := currentUser(r)
	if _, err := a.db.Exec(`UPDATE pay_channels SET enabled=?,display_name=?,rate=?,min_usd=?,max_usd=?,currency=?,sort=?,params=?,updated_at=?,updated_by=? WHERE slug=?`,
		b2i(in.Enabled), in.DisplayName, in.Rate, in.MinAmount, in.MaxAmount, in.Base, in.Sort, string(b), time.Now().Unix(), me.Username, c.Slug); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.audit(me, panelIP(r), "paychannel_save", c.Slug, map[string]any{"enabled": in.Enabled, "rate": in.Rate, "hosts": c.ctx(nil).allowedHosts()})
	c, err = a.payChannel(c.Slug)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, a.channelView(c, r))
}

func (a *App) hPayDelete(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var open, auto int
	a.db.QueryRow(`SELECT COUNT(*) FROM orders WHERE provider=? AND status='pending' AND created_at>?`, "file:"+slug, time.Now().Unix()-3*86400).Scan(&open)
	a.db.QueryRow(`SELECT COUNT(*) FROM auto_buy WHERE channel=? AND status IN ('on','waiting')`, slug).Scan(&auto)
	if (open > 0 || auto > 0) && r.URL.Query().Get("force") != "1" {
		writeCode(w, 409, "in_use", fmt.Sprintf("最近 3 天有 %d 个待支付订单，%d 位客户用它自动购买。删除后收不到这些订单的到账通知，自动购买也会停止。建议先停用，过几天再删除。", open, auto))
		return
	}
	a.db.Exec(`UPDATE auto_buy SET status='paused', last_error='channel_off', token_enc='', token_label='' WHERE channel=?`, slug)
	a.db.Exec(`DELETE FROM pay_channels WHERE slug=?`, slug)
	a.audit(currentUser(r), panelIP(r), "payfile_delete", slug, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hPayFile(w http.ResponseWriter, r *http.Request) {
	var raw string
	if a.db.QueryRow(`SELECT file FROM pay_channels WHERE slug=?`, r.PathValue("slug")).Scan(&raw) != nil {
		writeErr(w, 404, "支付渠道不存在")
		return
	}
	writeJSON(w, 200, map[string]string{"file": raw})
}

// hPayPreview shows the request a checkout would make, without sending it. Secrets are masked.
func (a *App) hPayPreview(w http.ResponseWriter, r *http.Request) {
	c, err := a.payChannel(r.PathValue("slug"))
	if err != nil {
		writeErr(w, 404, "支付渠道不存在")
		return
	}
	for _, p := range c.File.Params {
		if p.Type == "secret" {
			c.Params[p.Key] = "(" + p.Key + ")"
		}
	}
	pr := Product{Price: 9.9, Currency: a.baseCurrency()}
	if currencyDecimals(pr.Currency) == 0 {
		pr.Price = 1500
	}
	if c.currency() != pr.Currency && c.Rate <= 0 {
		a.ensureRates(r.Context(), pr.Currency, c.currency())
	}
	q, err := a.fx().quoteIn(pr.Price, pr.Currency, c.currency(), c.Rate, c.Base)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	usd, _ := a.usdAmount(pr.Price, pr.Currency, q.Minor, q.Currency)
	vars := a.payVarsFor(c, a.baseURL(r), "OD260101000000Example1", 1, usd, q.Minor, q.Currency, "示例商品", 30, &Account{ID: 1, Email: "customer@example.com", Locale: "ja", Country: "JP"}, "203.0.113.1")
	pc := c.ctx(vars)
	if c.File.Create.Type == "manual" {
		writeJSON(w, 200, map[string]any{"instructions": pc.render(c.File.Create.Instructions.get("zh-CN"), nil)})
		return
	}
	req := *c.File.Create
	if req.Sign != nil && strings.HasPrefix(req.Sign.Algorithm, "rsa-") {
		req.Sign = nil // needs the real private key
	}
	b, err := pc.build(&req)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"request": b, "note": "示例：" + fmtMoney(pr.Price, pr.Currency) + " 的订单。密钥用（参数名）代替，所以签名不是真实签名；没有发送任何请求。"})
}

func (a *App) payRoutes(mux *http.ServeMux, api func(string, string, func(http.ResponseWriter, *http.Request))) {
	// public: gateways call these
	mux.HandleFunc("GET /panel/api/billing/pay/{slug}/notify", a.hPayNotify)
	mux.HandleFunc("POST /panel/api/billing/pay/{slug}/notify", a.hPayNotify)
	for _, m := range []string{"GET", "POST"} {
		mux.HandleFunc(m+" /panel/api/billing/return/{no}", a.hPayReturn)
		mux.HandleFunc(m+" /panel/api/billing/return/{no}/cancel", a.hPayReturn)
	}
	// admin
	api("GET /panel/api/admin/pay", "admin", a.hPayChannels)
	api("POST /panel/api/admin/pay", "admin", a.hPayUpload)
	api("PUT /panel/api/admin/pay/{slug}", "admin", a.hPaySave)
	api("DELETE /panel/api/admin/pay/{slug}", "admin", a.hPayDelete)
	api("GET /panel/api/admin/pay/{slug}/file", "admin", a.hPayFile)
	api("GET /panel/api/admin/pay/{slug}/preview", "admin", a.hPayPreview)
	api("GET /panel/api/admin/pay-doc", "admin", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"text": payDoc}) })
	api("GET /panel/api/admin/autobuy", "admin", a.hAutoBuyList)
	api("POST /panel/api/admin/autobuy/{id}/stop", "admin", a.hAutoBuyStop)
}
