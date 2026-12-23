// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Base currency and conversion.
//
// The admin prices products (and business accounts) in one base currency. Every stored amount
// also carries its own currency, so an amount never changes its meaning when the base changes:
// switching the base rewrites the prices with values the admin has seen and confirmed.
// The columns are still called *_usd because released versions read them; the currency column
// next to them says what they hold.
//
// At checkout the price is converted to the currency the chosen payment method charges in, either
// with a rate fixed by the admin or with a market rate, and the order keeps the result.

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// baseCurrencies can be chosen as the base currency and for Stripe. All of them have 0 or 2
// decimals and are sent to Stripe the way currencyDecimals says (UGX and ISK are not).
var baseCurrencies = []string{"USD", "JPY", "EUR", "CNY", "HKD", "TWD", "KRW", "SGD", "GBP", "AUD", "CAD", "NZD", "CHF", "THB", "MYR", "IDR", "PHP", "VND", "INR",
	"BRL", "MXN", "SEK", "NOK", "DKK", "PLN", "TRY", "ZAR"}

var errNoRate = errors.New("暂时没有汇率")

func (a *App) baseCurrency() string {
	var c struct{ Base string }
	if a.getSettingJSON("currency", &c); c.Base == "" {
		return "USD"
	}
	return c.Base
}

func roundMoney(v float64, cur string) float64 {
	p := math.Pow10(currencyDecimals(cur))
	return math.Round(v*p) / p
}

func fmtMoney(v float64, cur string) string {
	return strconv.FormatFloat(v, 'f', currencyDecimals(cur), 64) + " " + cur
}

// validMoney: a price the currency can express, e.g. no 9.90 yen.
func validMoney(v float64, cur string) error {
	if v < 0 || v > 1e12 || math.IsNaN(v) {
		return errors.New("金额不正确")
	}
	if math.Abs(roundMoney(v, cur)-v) > 1e-6 {
		return fmt.Errorf("%s 的金额最多 %d 位小数", cur, currencyDecimals(cur))
	}
	return nil
}

// sameBase refuses a form that was filled in for another base currency than the current one.
func (a *App) sameBase(w http.ResponseWriter, cur string) bool {
	if base := a.baseCurrency(); cur != base {
		writeCode(w, 409, "base_changed", "金额的货币和当前的基础货币（"+base+"）不一致，请刷新页面。如果刷新后仍然这样，请先到「货币与汇率」换算")
		return false
	}
	return true
}

// ---------- market rates ----------

type fxRate struct {
	PerUSD float64 `json:"per_usd"`
	Src    string  `json:"src"` // ecb | er
	At     int64   `json:"at"`  // when the source published it
}

type fxRates struct {
	Fetched int64             `json:"fetched"`
	Rates   map[string]fxRate `json:"rates"`
	Held    []string          `json:"held,omitempty"` // currencies whose new rate looked wrong
}

// The European Central Bank publishes about 30 currencies on working days. ExchangeRate-API's open
// endpoint has the others (such as TWD) and asks for a link where its rates are shown.
var (
	fxECB = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"
	fxER  = "https://open.er-api.com/v6/latest/USD"
)

var fxState = struct {
	sync.Mutex
	tried time.Time
	err   string
}{}

func (a *App) fx() fxRates {
	var f fxRates
	a.getSettingJSON("fx_rates", &f)
	return f
}

// rate is how many units of `to` one unit of `from` is worth.
func (f fxRates) rate(from, to string) (float64, error) {
	if from == to {
		return 1, nil
	}
	x, y := f.Rates[from], f.Rates[to]
	if x.PerUSD <= 0 || y.PerUSD <= 0 {
		return 0, fmt.Errorf("%w：%s → %s", errNoRate, from, to)
	}
	return y.PerUSD / x.PerUSD, nil
}

func fxGet(ctx context.Context, u string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 1<<20))
}

func saneRate(v float64) bool { return v > 1e-9 && v < 1e9 }

func parseECB(b []byte) (map[string]fxRate, error) {
	var x struct {
		Day struct {
			Time string `xml:"time,attr"`
			Rows []struct {
				Currency string  `xml:"currency,attr"`
				Rate     float64 `xml:"rate,attr"` // per euro
			} `xml:"Cube"`
		} `xml:"Cube>Cube"`
	}
	if err := xml.Unmarshal(b, &x); err != nil {
		return nil, err
	}
	at, err := time.Parse("2006-01-02", x.Day.Time)
	if err != nil {
		return nil, err
	}
	per := map[string]float64{"EUR": 1}
	for _, r := range x.Day.Rows {
		per[r.Currency] = r.Rate
	}
	if !saneRate(per["USD"]) {
		return nil, errors.New("no USD rate")
	}
	out := map[string]fxRate{}
	for c, v := range per {
		if reCurrency.MatchString(c) && saneRate(v/per["USD"]) {
			out[c] = fxRate{v / per["USD"], "ecb", at.Unix()}
		}
	}
	return out, nil
}

func parseER(b []byte) (map[string]fxRate, error) {
	var x struct {
		Result  string             `json:"result"`
		Base    string             `json:"base_code"`
		Updated int64              `json:"time_last_update_unix"`
		Rates   map[string]float64 `json:"rates"`
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, err
	}
	if x.Result != "success" || x.Base != "USD" || len(x.Rates) == 0 {
		return nil, errors.New("unexpected answer")
	}
	out := map[string]fxRate{}
	for c, v := range x.Rates {
		if reCurrency.MatchString(c) && saneRate(v) {
			out[c] = fxRate{v, "er", x.Updated}
		}
	}
	return out, nil
}

// refreshRates fetches market rates. `need` lists the currencies that must be covered; the second
// source is asked only when the first one can't. A rate that moved by more than 20% within 10 days
// is not used until the admin presses "update" (force).
func (a *App) refreshRates(ctx context.Context, need []string, force bool) error {
	fxState.Lock()
	defer fxState.Unlock()
	fxState.tried = time.Now()
	got := map[string]fxRate{}
	var errs []string
	if b, err := fxGet(ctx, fxECB); err != nil {
		errs = append(errs, "ECB: "+err.Error())
	} else if m, err := parseECB(b); err != nil {
		errs = append(errs, "ECB: "+err.Error())
	} else {
		got = m
	}
	if slices.ContainsFunc(need, func(c string) bool { return got[c].PerUSD == 0 }) || len(got) == 0 {
		if b, err := fxGet(ctx, fxER); err != nil {
			errs = append(errs, "ExchangeRate-API: "+err.Error())
		} else if m, err := parseER(b); err != nil {
			errs = append(errs, "ExchangeRate-API: "+err.Error())
		} else {
			for c, r := range m {
				if got[c].PerUSD == 0 {
					got[c] = r
				}
			}
		}
	}
	if len(got) == 0 {
		fxState.err = strings.Join(errs, "；")
		return errors.New("获取汇率失败：" + fxState.err)
	}
	f := a.fx()
	if f.Rates == nil {
		f.Rates = map[string]fxRate{}
	}
	now := time.Now().Unix()
	f.Fetched, f.Held = now, nil
	for c, r := range got {
		if old := f.Rates[c]; !force && old.PerUSD > 0 && now-old.At < 10*86400 && math.Abs(r.PerUSD/old.PerUSD-1) > 0.2 {
			f.Held = append(f.Held, c)
			continue
		}
		f.Rates[c] = r
	}
	slices.Sort(f.Held)
	fxState.err = ""
	for _, c := range need {
		if f.Rates[c].PerUSD == 0 {
			fxState.err = strings.Join(append(errs, "没有 "+c+" 的汇率"), "；")
		}
	}
	return a.setSettingJSON("fx_rates", f)
}

// ensureRates fetches rates when one of these currencies has none yet.
func (a *App) ensureRates(ctx context.Context, need ...string) error {
	f := a.fx()
	same := !slices.ContainsFunc(need, func(c string) bool { return c != need[0] })
	if same || !slices.ContainsFunc(need, func(c string) bool { return f.Rates[c].PerUSD == 0 }) {
		return nil
	}
	return a.refreshRates(ctx, need, false)
}

// fxNeeded lists the currencies in use. With a single one, the rate services are never contacted.
func (a *App) fxNeeded() []string {
	base := a.baseCurrency()
	out := []string{base}
	add := func(c string) {
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if pc := a.portal(); pc.stripeReady() {
		add(pc.Stripe.currency(base))
	}
	for _, c := range a.payChannels() {
		if c.Rate <= 0 || c.Base != base {
			add(c.currency())
			add(c.Base)
		}
		if strings.Contains(c.Raw, "order.amount_usd") {
			add("USD")
		}
	}
	rows, err := a.db.Query(`SELECT currency FROM products UNION SELECT currency FROM billing_accounts UNION SELECT currency FROM auto_buy WHERE status='on' UNION SELECT currency FROM orders WHERE auto_kind<>''`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		rows.Scan(&c)
		add(c)
	}
	return out
}

func (a *App) fxTick(ctx context.Context) {
	need := a.fxNeeded()
	if len(need) < 2 {
		return
	}
	f := a.fx()
	fresh := time.Now().Unix()-f.Fetched < 6*3600 && !slices.ContainsFunc(need, func(c string) bool { return f.Rates[c].PerUSD == 0 })
	fxState.Lock()
	wait := time.Since(fxState.tried) < time.Hour
	fxState.Unlock()
	if fresh || wait {
		return
	}
	if err := a.refreshRates(ctx, need, false); err != nil {
		log.Printf("exchange rates: %v", err)
	}
}

// ---------- quotes ----------

// quote is what a customer pays for a price with one payment method.
type quote struct {
	Minor    int64   `json:"minor"`
	Currency string  `json:"currency"`
	Decimals int     `json:"decimals"`
	Rate     float64 `json:"rate"`             // units of Currency per unit of the price's currency
	Source   string  `json:"source,omitempty"` // fixed | ecb | er; empty without conversion
}

// quoteIn converts a price. fixed is the admin's rate per unit of fixedBase, 0 = market rate.
func (f fxRates) quoteIn(price float64, from, to string, fixed float64, fixedBase string) (quote, error) {
	q := quote{Currency: to, Decimals: currencyDecimals(to), Rate: 1}
	switch {
	case from == to:
	case fixed > 0 && fixedBase == from:
		q.Rate, q.Source = fixed, "fixed"
	default:
		var err error
		if q.Rate, err = f.rate(from, to); err != nil {
			return q, err
		}
		q.Source = "ecb"
		if f.Rates[from].Src == "er" || f.Rates[to].Src == "er" {
			q.Source = "er"
		}
	}
	q.Minor = int64(math.Round(price * q.Rate * math.Pow10(q.Decimals)))
	if q.Minor <= 0 {
		return q, errors.New("金额太小")
	}
	return q, nil
}

func (s StripeConfig) currency(base string) string {
	if s.Currency == "" {
		return base
	}
	return s.Currency
}

func (a *App) stripeQuote(pr Product) (quote, error) {
	return a.fx().quoteIn(pr.Price, pr.Currency, a.portal().Stripe.currency(a.baseCurrency()), 0, "")
}

// quote is an error when the channel does not take this amount.
func (c *PayChannel) quote(f fxRates, pr Product) (quote, error) {
	if c.MinAmount > 0 || c.MaxAmount > 0 {
		r, err := f.rate(pr.Currency, c.Base)
		if err != nil {
			return quote{}, err
		}
		if v := pr.Price * r; v < c.MinAmount-1e-9 || (c.MaxAmount > 0 && v > c.MaxAmount+1e-9) {
			return quote{}, errors.New("金额不在这个渠道的限额内")
		}
	}
	return f.quoteIn(pr.Price, pr.Currency, c.currency(), c.Rate, c.Base)
}

// shownAmount is the amount the customer saw and agreed to. An empty one (older pages) is not checked.
type shownAmount struct {
	PayMinor    int64  `json:"pay_minor"`
	PayCurrency string `json:"pay_currency"`
}

func (s shownAmount) matches(q quote) bool {
	return s.PayCurrency == "" || s.PayCurrency == q.Currency && s.PayMinor == q.Minor
}

// ---------- switching the base currency ----------

// baseItem is one stored amount that has to be rewritten for a new base currency.
type baseItem struct {
	Key   string  `json:"key"`
	Kind  string  `json:"kind"` // product | channel | rate | company | default
	Name  string  `json:"name"`
	Field string  `json:"field"`
	From  string  `json:"from"`
	Unit  string  `json:"unit,omitempty"` // what a channel rate counts
	Old   float64 `json:"old"`
	New   float64 `json:"new"`

	table, col string
	id         int64
	digits     int // decimals; -1 = a rate
}

func (i *baseItem) round(v float64) float64 {
	if i.digits < 0 {
		if v <= 0 {
			return 0
		}
		p := math.Pow10(6 - int(math.Ceil(math.Log10(v))))
		return math.Round(v*p) / p
	}
	p := math.Pow10(i.digits)
	return math.Round(v*p) / p
}

type baseRow struct {
	table, cur string
	id         int64
	items      []*baseItem
}

// baseRows collects every row that holds amounts in another currency than `to`.
func (a *App) baseRows(to string) ([]baseRow, error) {
	out := []baseRow{}
	dec := currencyDecimals(to)
	read := func(table, q string, make func(row *baseRow, name string, v []float64)) error {
		rows, err := a.db.Query(q, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r := baseRow{table: table}
			var name string
			v := []float64{0, 0, 0}
			if err := rows.Scan(&r.id, &r.cur, &name, &v[0], &v[1], &v[2]); err != nil {
				return err
			}
			make(&r, name, v)
			out = append(out, r)
		}
		return rows.Err()
	}
	add := func(r *baseRow, kind, name, field, col string, old float64, digits int) {
		r.items = append(r.items, &baseItem{Key: fmt.Sprintf("%s:%d:%s", r.table, r.id, col), Kind: kind, Name: name, Field: field, From: r.cur, Old: old, table: r.table, col: col, id: r.id, digits: digits})
	}
	chans := map[string]*PayChannel{}
	for _, c := range a.payChannels() {
		chans[c.Slug] = c
	}
	if err := read("products", `SELECT id,currency,name,price_usd,0,0 FROM products WHERE currency<>? ORDER BY sort,id`, func(r *baseRow, name string, v []float64) {
		add(r, "product", name, "价格", "price_usd", v[0], dec)
	}); err != nil {
		return nil, err
	}
	if err := read("pay_channels", `SELECT id,currency,slug,rate,min_usd,max_usd FROM pay_channels WHERE currency<>? ORDER BY sort,id`, func(r *baseRow, name string, v []float64) {
		label, cur := name, ""
		if c := chans[name]; c != nil {
			label, cur = c.name("zh-CN"), c.currency()
		}
		add(r, "rate", label, "固定汇率", "rate", v[0], -1)
		r.items[0].Unit = cur
		add(r, "channel", label, "单笔最低", "min_usd", v[1], dec)
		add(r, "channel", label, "单笔最高", "max_usd", v[2], dec)
	}); err != nil {
		return nil, err
	}
	if err := read("billing_accounts", `SELECT id,currency,company,price_per_mtok,credit_limit_usd,0 FROM billing_accounts WHERE currency<>? ORDER BY company`, func(r *baseRow, name string, v []float64) {
		add(r, "company", name, "单价 / 100 万 tokens", "price_per_mtok", v[0], dec+4)
		add(r, "company", name, "每月上限", "credit_limit_usd", v[1], dec)
	}); err != nil {
		return nil, err
	}
	if pc := a.portal(); pc.PostpaidCurrency != to {
		r := baseRow{table: "portal", cur: pc.PostpaidCurrency}
		add(&r, "default", "月结默认单价", "单价 / 100 万 tokens", "postpaid_price", pc.PostpaidPrice, dec+4)
		out = append(out, r)
	}
	return out, nil
}

func (a *App) hCurrency(w http.ResponseWriter, r *http.Request) {
	base := a.baseCurrency()
	f := a.fx()
	fxState.Lock()
	ferr := fxState.err
	fxState.Unlock()
	pc := a.portal()
	per := map[string]map[string]any{}
	for c, x := range f.Rates {
		if v, err := f.rate(base, c); err == nil {
			per[c] = map[string]any{"rate": v, "src": x.Src, "at": x.At}
		}
	}
	list := []map[string]any{}
	for _, c := range baseCurrencies {
		list = append(list, map[string]any{"code": c, "decimals": currencyDecimals(c)})
	}
	type use struct {
		Name     string  `json:"name"`
		Currency string  `json:"currency"`
		Fixed    float64 `json:"fixed"` // 0 = market rate
		On       bool    `json:"on"`
	}
	uses := []use{{"Stripe", pc.Stripe.currency(base), 0, pc.stripeReady()}}
	for _, c := range a.payChannels() {
		uses = append(uses, use{c.name("zh-CN"), c.currency(), c.Rate, a.channelLive(c, pc.PublicURL)})
	}
	rows, err := a.baseRows(base)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"base": base, "currencies": list, "rates": per, "fetched": f.Fetched, "held": f.Held, "error": ferr, "uses": uses, "misaligned": len(rows)})
}

func (a *App) hRatesRefresh(w http.ResponseWriter, r *http.Request) {
	if !rateOK("fx", 10, 10*time.Minute) {
		writeErr(w, 429, "操作太频繁，请稍后再试")
		return
	}
	if err := a.refreshRates(r.Context(), a.fxNeeded(), true); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	a.audit(currentUser(r), panelIP(r), "fx_refresh", "", nil)
	a.hCurrency(w, r)
}

// hBasePreview shows what every price becomes in another base currency. Nothing is saved.
func (a *App) hBasePreview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To   string  `json:"to"`
		Rate float64 `json:"rate"` // units of To per unit of the current base; 0 = market rate
	}
	if err := readJSON(r, &in); err != nil || !slices.Contains(baseCurrencies, in.To) || in.Rate < 0 || (in.Rate > 0 && !saneRate(in.Rate)) {
		writeErr(w, 400, "货币或汇率不正确")
		return
	}
	base := a.baseCurrency()
	rows, err := a.baseRows(in.To)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	need := []string{in.To}
	for _, x := range rows {
		if x.cur != base || in.Rate == 0 {
			need = append(need, x.cur)
		}
	}
	if in.Rate == 0 {
		need = append(need, base)
	}
	ferr := a.ensureRates(r.Context(), need...)
	f := a.fx()
	rate := func(from string) (float64, error) {
		if from == base && in.Rate > 0 {
			return in.Rate, nil
		}
		return f.rate(from, in.To)
	}
	top, err := rate(base)
	if err != nil {
		msg := "没有 " + base + " → " + in.To + " 的汇率，请手动填写"
		if ferr != nil {
			msg += "（" + ferr.Error() + "）"
		}
		writeCode(w, 502, "no_rate", msg)
		return
	}
	items := []*baseItem{}
	for _, x := range rows {
		v, err := rate(x.cur)
		if err != nil {
			writeCode(w, 502, "no_rate", err.Error())
			return
		}
		for _, it := range x.items {
			switch {
			case it.Kind == "rate" && it.Unit == in.To:
				it.New = 0 // same currency from now on
			case it.Kind == "rate":
				it.New = it.round(it.Old / v)
			default:
				it.New = it.round(it.Old * v)
			}
			if it.Old != 0 && (it.Kind != "rate" || it.New != 0) {
				items = append(items, it)
			}
		}
	}
	var auto int
	a.db.QueryRow(`SELECT COUNT(*) FROM auto_buy WHERE status='on' AND currency<>?`, in.To).Scan(&auto)
	stripe := ""
	if pc := a.portal(); pc.stripeReady() {
		stripe = pc.Stripe.currency(in.To)
	}
	writeJSON(w, 200, map[string]any{"from": base, "to": in.To, "rate": top, "items": items, "auto_buy": auto, "stripe": stripe})
}

// hBaseSwitch changes the base currency together with every price, all or nothing. The admin sends
// the new value of each amount; if anything changed since the preview, nothing is saved.
func (a *App) hBaseSwitch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Items []struct {
			Key string  `json:"key"`
			Old float64 `json:"old"`
			New float64 `json:"new"`
		} `json:"items"`
	}
	if err := readJSON(r, &in); err != nil || !slices.Contains(baseCurrencies, in.To) {
		writeErr(w, 400, "货币不正确")
		return
	}
	stale := func() { writeCode(w, 409, "stale", "价格或基础货币在预览之后有变化，请重新预览") }
	if in.From != a.baseCurrency() {
		stale()
		return
	}
	rows, err := a.baseRows(in.To)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sent := map[string]int{}
	for i, x := range in.Items {
		sent[x.Key] = i
	}
	used := 0
	for _, x := range rows {
		for _, it := range x.items {
			i, ok := sent[it.Key]
			if it.Old == 0 || (!ok && it.Kind == "rate" && it.Unit == in.To) {
				it.New = 0
				continue
			}
			if !ok || in.Items[i].Old != it.Old {
				stale()
				return
			}
			used++
			v := in.Items[i].New
			if v <= 0 || v > 1e12 || (it.Kind != "rate" && math.Abs(it.round(v)-v) > 1e-9) {
				writeErr(w, 400, fmt.Sprintf("%s的%s不正确：必须大于 0，%s 金额最多 %d 位小数", it.Name, it.Field, in.To, max(it.digits, 0)))
				return
			}
			it.New = v
		}
		if x.table == "pay_channels" && x.items[2].New > 0 && x.items[1].New > x.items[2].New {
			writeErr(w, 400, x.items[1].Name+"：单笔最低不能大于单笔最高")
			return
		}
	}
	if used != len(in.Items) {
		stale()
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	const upsert = `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`
	b, _ := json.Marshal(map[string]any{"base": in.To, "changed_at": time.Now().Unix()})
	if _, err := tx.Exec(upsert, "currency", string(b)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, x := range rows {
		if x.table == "portal" {
			if err := switchPortal(tx, upsert, x.items[0], in.To); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			continue
		}
		// the old values are part of the condition, so an amount edited meanwhile is never overwritten
		set, where := []string{"currency=?"}, []string{"id=?", "currency=?"}
		vals, conds := []any{in.To}, []any{x.id, x.cur}
		for _, it := range x.items {
			set, vals = append(set, it.col+"=?"), append(vals, it.New)
			where, conds = append(where, it.col+"=?"), append(conds, it.Old)
		}
		res, err := tx.Exec("UPDATE "+x.table+" SET "+strings.Join(set, ",")+" WHERE "+strings.Join(where, " AND "), append(vals, conds...)...)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			stale()
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	planCache.Lock()
	planCache.m = map[int64]planVerdict{}
	planCache.Unlock()
	a.audit(currentUser(r), panelIP(r), "base_currency", in.From+" → "+in.To, in.Items)
	a.hCurrency(w, r)
}

// switchPortal rewrites the default postpaid price and leaves the other portal settings alone.
func switchPortal(tx *Tx, upsert string, it *baseItem, to string) error {
	m := map[string]json.RawMessage{}
	var raw string
	if tx.QueryRow(`SELECT value FROM settings WHERE key='portal'`).Scan(&raw) == nil {
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return err
		}
	}
	m["postpaid_price"], _ = json.Marshal(it.New)
	m["postpaid_currency"], _ = json.Marshal(to)
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = tx.Exec(upsert, "portal", string(b))
	return err
}

func (a *App) currencyRoutes(api func(string, string, func(http.ResponseWriter, *http.Request))) {
	api("GET /panel/api/admin/currency", "admin", a.hCurrency)
	api("POST /panel/api/admin/currency/refresh", "admin", a.hRatesRefresh)
	api("POST /panel/api/admin/currency/preview", "admin", a.hBasePreview)
	api("PUT /panel/api/admin/currency", "admin", a.hBaseSwitch)
}
