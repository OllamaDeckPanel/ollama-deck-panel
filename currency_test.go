package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeRates serves both rate sources: 1 EUR = 1.25 USD = 187.5 JPY, so 1 USD = 150 JPY; TWD only from the second.
type fakeRates struct {
	jpy     string
	ecbDown bool
	ecb, er int
}

func newFakeRates(t *testing.T) *fakeRates {
	f := &fakeRates{jpy: "187.5"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ecb" {
			f.ecb++
			if f.ecbDown {
				w.WriteHeader(503)
				return
			}
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01" xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref"><gesmes:subject>Reference rates</gesmes:subject><gesmes:Sender><gesmes:name>European Central Bank</gesmes:name></gesmes:Sender><Cube><Cube time='%s'><Cube currency='USD' rate='1.25'/><Cube currency='JPY' rate='%s'/></Cube></Cube></gesmes:Envelope>`, time.Now().UTC().Format("2006-01-02"), f.jpy)
			return
		}
		f.er++
		fmt.Fprintf(w, `{"result":"success","time_last_update_unix":%d,"base_code":"USD","rates":{"USD":1,"JPY":151,"TWD":32}}`, time.Now().Unix())
	}))
	oldE, oldR := fxECB, fxER
	fxECB, fxER = srv.URL+"/ecb", srv.URL+"/er"
	fxState.tried, fxState.err = time.Time{}, ""
	t.Cleanup(func() { fxECB, fxER = oldE, oldR; srv.Close() })
	return f
}

func TestMarketRates(t *testing.T) {
	f := newFakeRates(t)
	app := newTestApp(t)
	ctx := context.Background()
	app.fxTick(ctx)
	if f.ecb+f.er != 0 {
		t.Fatal("contacted a rate service although only one currency is used")
	}
	near := func(from, to string, want float64) {
		t.Helper()
		if v, err := app.fx().rate(from, to); err != nil || v < want*0.9999 || v > want*1.0001 {
			t.Fatal(from, to, v, err, want)
		}
	}
	if err := app.refreshRates(ctx, []string{"USD", "JPY"}, false); err != nil || f.er != 0 {
		t.Fatal(err, f.er)
	}
	near("USD", "JPY", 150)
	near("JPY", "EUR", 1/187.5)
	if err := app.refreshRates(ctx, []string{"USD", "TWD"}, false); err != nil || f.er != 1 {
		t.Fatal(err, f.er)
	}
	near("USD", "TWD", 32)
	near("USD", "JPY", 150) // the first source wins
	// a jump is held back until the admin confirms it
	f.jpy = "300"
	app.refreshRates(ctx, nil, false)
	near("USD", "JPY", 150)
	if h := app.fx().Held; len(h) != 1 || h[0] != "JPY" {
		t.Fatal(h)
	}
	app.refreshRates(ctx, nil, true)
	near("USD", "JPY", 240)
	f.ecbDown = true
	if err := app.refreshRates(ctx, []string{"USD", "JPY"}, true); err != nil {
		t.Fatal(err)
	}
	near("USD", "JPY", 151)
	for _, bad := range []string{"", "<a/>", "<html>no</html>"} {
		if _, err := parseECB([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	for _, bad := range []string{"", "{}", `{"result":"error"}`, `{"result":"success","base_code":"EUR","rates":{"USD":1}}`} {
		if _, err := parseER([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestQuote(t *testing.T) {
	f := fxRates{Rates: map[string]fxRate{"USD": {PerUSD: 1, Src: "ecb"}, "JPY": {PerUSD: 150, Src: "ecb"}, "TWD": {PerUSD: 32, Src: "er"}}}
	for _, c := range []struct {
		price      float64
		from, to   string
		fixed      float64
		base       string
		minor      int64
		src, error string
	}{
		{9.9, "USD", "USD", 0, "USD", 990, "", ""},
		{9.9, "USD", "JPY", 0, "USD", 1485, "ecb", ""},
		{1480, "JPY", "JPY", 0, "JPY", 1480, "", ""},
		{1480, "JPY", "USD", 0, "JPY", 987, "ecb", ""}, // 9.8667
		{1500, "JPY", "TWD", 0, "JPY", 32000, "er", ""},
		{10, "USD", "JPY", 160, "USD", 1600, "fixed", ""},
		{1500, "JPY", "TWD", 5, "USD", 32000, "er", ""}, // a fixed rate per USD says nothing about yen
		{10, "USD", "KRW", 0, "USD", 0, "", "no rate"},
		{0.001, "USD", "JPY", 0, "USD", 0, "ecb", "too small"},
	} {
		q, err := f.quoteIn(c.price, c.from, c.to, c.fixed, c.base)
		if (err != nil) != (c.error != "") || q.Minor != c.minor || err == nil && q.Source != c.src {
			t.Errorf("%+v: %+v %v", c, q, err)
		}
	}
	if validMoney(9.9, "JPY") == nil || validMoney(9.9, "USD") != nil || validMoney(9.999, "USD") == nil || validMoney(-1, "USD") == nil {
		t.Fatal("validMoney")
	}
	if s := productTerms(Product{Price: 9.9, Currency: "USD", TokenQuota: 1, ValidDays: 30}); s != "9.90 USD / 1 tokens / 0 monthly / 30 days" {
		t.Fatal("existing consents would be lost: ", s)
	}
}

func manualFile(id, cur string) string {
	return fmt.Sprintf(`{"format":"ollamadeck-payment/1","id":"%s","name":"%s","version":"1","currency":"%s","create":{"type":"manual","instructions":"pay {{order.amount}} {{order.currency}} ({{order.amount_usd}})"}}`, id, id, cur)
}

func TestSwitchBaseCurrency(t *testing.T) {
	for name, open := range backupApps(t) {
		t.Run(name, func(t *testing.T) { testSwitchBase(t, open(t)) })
	}
}

func testSwitchBase(t *testing.T, app *App) {
	newFakeRates(t)
	admin, cust, uid, pid := payTestSetup(t, app)
	pc := app.portal()
	pc.PostpaidPrice = 0.15
	app.setSettingJSON("portal", pc)
	mustExec(t, app, `INSERT INTO billing_accounts(user_id,company,country,status,credit_limit_usd,price_per_mtok,created_at,updated_at) VALUES(?,'ACME','JP','approved',100,0.2,1,1)`, uid)
	mustExec(t, app, `INSERT INTO products(name,valid_days,price_usd,enabled,created_at) VALUES('free',30,0,1,1)`)
	for id, cur := range map[string]string{"jp": "JPY", "us": "USD"} {
		admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": manualFile(id, cur)})
	}
	admin.must("PUT", "/panel/api/admin/pay/jp", map[string]any{"enabled": true, "rate": 160, "min_amount": 5, "base": "USD"})
	admin.must("PUT", "/panel/api/admin/pay/us", map[string]any{"enabled": true, "base": "USD"})
	buy := func(ch string) (string, float64) {
		t.Helper()
		m := cust.must("POST", "/panel/api/billing/checkout", map[string]any{"product_id": pid, "channel": ch})
		return fmt.Sprint(m["instructions"]), m["order_id"].(float64)
	}
	if s, _ := buy("jp"); s != "pay 1584 JPY (9.90)" { // the fixed rate of existing channels stays
		t.Fatal(s)
	}
	mustExec(t, app, `INSERT INTO auto_buy(user_id,status,channel,product_id,terms,on_expiry,cap_usd,token_enc) VALUES(?,'on','stripe',?,'9.90 USD / 1000000 tokens / 0 monthly / 30 days',1,30,'x')`, uid, pid)
	mustExec(t, app, `INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,status,auto_kind,created_at) VALUES(?,'c',?,'1M',9.9,'paid','low',?)`, uid, pid, time.Now().Unix())

	p := admin.must("POST", "/panel/api/admin/currency/preview", map[string]any{"to": "JPY"})
	got := map[string]float64{}
	items := p["items"].([]any)
	for _, x := range items {
		m := x.(map[string]any)
		got[m["name"].(string)+"/"+m["field"].(string)] = m["new"].(float64)
	}
	want := map[string]float64{"1M/价格": 1485, "jp/单笔最低": 750, "ACME/单价 / 100 万 tokens": 30, "ACME/每月上限": 15000, "月结默认单价/单价 / 100 万 tokens": 22.5}
	if fmt.Sprint(got) != fmt.Sprint(want) || p["auto_buy"].(float64) != 1 {
		t.Fatalf("%v %v", got, p)
	}
	if app.baseCurrency() != "USD" {
		t.Fatal("a preview must not change anything")
	}
	body := map[string]any{"from": "USD", "to": "JPY", "items": items}
	items[0].(map[string]any)["new"] = 1480.5
	if st, m, _ := admin.do("PUT", "/panel/api/admin/currency", body); st != 400 {
		t.Fatal("fractions of a yen", st, m)
	}
	items[0].(map[string]any)["new"] = 1480
	mustExec(t, app, `UPDATE products SET price_usd=10 WHERE id=?`, pid)
	if st, m, _ := admin.do("PUT", "/panel/api/admin/currency", body); st != 409 || app.baseCurrency() != "USD" {
		t.Fatal("stale preview accepted", st, m)
	}
	mustExec(t, app, `UPDATE products SET price_usd=9.9 WHERE id=?`, pid)
	if st, m, _ := admin.do("PUT", "/panel/api/admin/currency", map[string]any{"from": "USD", "to": "JPY", "items": items[1:]}); st != 409 {
		t.Fatal("a price was left out", st, m)
	}
	if st, _, _ := cust.do("PUT", "/panel/api/admin/currency", body); st != 403 {
		t.Fatal("customer switched the currency", st)
	}
	if m := admin.must("PUT", "/panel/api/admin/currency", body); m["base"] != "JPY" || m["misaligned"].(float64) != 0 {
		t.Fatal(m)
	}
	pr, _ := app.productByID(pid)
	if pr.Price != 1480 || pr.Currency != "JPY" {
		t.Fatalf("%+v", pr)
	}
	if ba := app.billingAccount(uid); ba.CreditLimit != 15000 || ba.PricePerMTok != 30 || ba.Currency != "JPY" {
		t.Fatalf("%+v", ba)
	}
	if c := app.portal(); c.PostpaidPrice != 22.5 || c.PostpaidCurrency != "JPY" || !c.AutoBuy || c.PublicURL == "" {
		t.Fatalf("%+v", c)
	}
	if c, _ := app.payChannel("jp"); c.Rate != 0 || c.MinAmount != 750 || c.Base != "JPY" {
		t.Fatalf("%+v", c)
	}
	// earlier orders keep their amount; new ones are converted the other way
	if o := app.orders(uid); o[1].Amount != 9.9 || o[1].Currency != "USD" || o[1].PayAmount != "1584 JPY" {
		t.Fatalf("%+v", o[1])
	}
	if s, _ := buy("jp"); s != "pay 1480 JPY (9.87)" {
		t.Fatal(s)
	}
	if s, id := buy("us"); s != "pay 9.87 USD (9.87)" {
		t.Fatal(s)
	} else {
		admin.must("POST", fmt.Sprintf("/panel/api/admin/orders/%d/paid", int(id)), nil)
	}
	if up := app.currentPlan(uid); up.Price != 1480 || up.Currency != "JPY" {
		t.Fatalf("%+v", up)
	}
	// spending before the change still counts towards a cap in the new currency
	if s, err := app.autoSpent(uid, "JPY"); err != nil || s != 1485 {
		t.Fatal(s, err)
	}
	// the consent was for US dollars: nothing is charged until the customer agrees again
	mustExec(t, app, `UPDATE billing_accounts SET status='rejected'`)
	app.autoTick(context.Background())
	if b := app.autoBuy(uid); b.Status != "paused" || b.LastError != "price_changed" || b.Cap != 30 || b.Currency != "USD" {
		t.Fatalf("%+v", b)
	}
	// a page opened before the change can't save dollars as yen
	if st, m, _ := admin.do("PUT", fmt.Sprintf("/panel/api/products/%d", pid), map[string]any{"name": "1M", "price": 9.9, "currency": "USD", "valid_days": 30}); st != 409 {
		t.Fatal(st, m)
	}
	pc = app.portal()
	pc.PostpaidCurrency = "USD"
	if st, m, _ := admin.do("PUT", "/panel/api/admin/portal", pc); st != 409 {
		t.Fatal(st, m)
	}
	// rows in another currency (an old backup) are found and can be converted
	mustExec(t, app, `UPDATE products SET price_usd=20,currency='USD' WHERE id=?`, pid)
	if s, _ := buy("jp"); !strings.HasPrefix(s, "pay 3000 JPY") {
		t.Fatal(s)
	}
	p = admin.must("POST", "/panel/api/admin/currency/preview", map[string]any{"to": "JPY"})
	admin.must("PUT", "/panel/api/admin/currency", map[string]any{"from": "JPY", "to": "JPY", "items": p["items"]})
	if pr, _ := app.productByID(pid); pr.Price != 3000 || pr.Currency != "JPY" {
		t.Fatalf("%+v", pr)
	}
}

func TestStripeCurrency(t *testing.T) {
	newFakeRates(t)
	app, admin, cust, uid, pid := payTestApp(t)
	var amount, cur string
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		n++
		amount, cur = r.Form.Get("line_items[0][price_data][unit_amount]"), r.Form.Get("line_items[0][price_data][currency]")
		fmt.Fprintf(w, `{"id":"cs_%d","url":"https://checkout.stripe.com/x"}`, n)
	}))
	defer srv.Close()
	old := stripeAPI
	stripeAPI = srv.URL
	defer func() { stripeAPI = old }()
	sk, _ := app.encrypt("sk_test")
	wh, _ := app.encrypt("whsec")
	pc := app.portal()
	pc.Stripe = StripeConfig{Enabled: true, SecretEnc: sk, WebhookSecretEnc: wh}
	app.setSettingJSON("portal", pc)
	buy := func(extra map[string]any) (int, map[string]any) {
		in := map[string]any{"product_id": pid, "channel": "stripe"}
		for k, v := range extra {
			in[k] = v
		}
		st, m, _ := cust.do("POST", "/panel/api/billing/checkout", in)
		return st, m
	}
	if st, m := buy(nil); st != 200 || amount != "990" || cur != "usd" {
		t.Fatal(st, m, amount, cur)
	}
	pc.Stripe.Currency = "JPY"
	admin.must("PUT", "/panel/api/admin/portal", pc) // fetches the rate it needs
	shop := cust.must("GET", "/panel/api/billing/shop", nil)
	q := shop["channels"].([]any)[0].(map[string]any)["prices"].(map[string]any)[fmt.Sprint(pid)].(map[string]any)
	if q["minor"].(float64) != 1485 || q["currency"] != "JPY" {
		t.Fatal(q)
	}
	if st, m := buy(map[string]any{"pay_minor": 1400, "pay_currency": "JPY"}); st != 409 || m["code"] != "price_changed" {
		t.Fatal("charged another amount than shown", st, m)
	}
	if st, m := buy(map[string]any{"pay_minor": 1485, "pay_currency": "JPY"}); st != 200 || amount != "1485" || cur != "jpy" {
		t.Fatal(st, m, amount, cur)
	}
	var oid int64
	app.db.QueryRow(`SELECT MAX(id) FROM orders`).Scan(&oid)
	// the rate moves before the customer pays: the order keeps its amount
	f := app.fx()
	f.Rates["JPY"] = fxRate{PerUSD: 170, Src: "ecb", At: time.Now().Unix()}
	app.setSettingJSON("fx_rates", f)
	hook := func(amount int, cur string) int {
		body := fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_%d","payment_status":"paid","client_reference_id":"%d","amount_total":%d,"currency":"%s"}}}`, n, oid, amount, cur)
		ts := fmt.Sprint(time.Now().Unix())
		m := hmac.New(sha256.New, []byte("whsec"))
		io.WriteString(m, ts+"."+body)
		st, _ := call(app, "POST", "/panel/api/billing/stripe/webhook", body, map[string]string{"Stripe-Signature": "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))})
		return st
	}
	if hook(1485, "krw") == 200 || hook(990, "usd") == 200 || app.currentPlan(uid) != nil {
		t.Fatal("wrong amount or currency accepted")
	}
	if hook(1485, "jpy") != 200 {
		t.Fatal("payment refused")
	}
	if p := app.currentPlan(uid); p == nil || p.Price != 9.9 || p.Currency != "USD" {
		t.Fatalf("%+v", p)
	}
	// a Stripe order from an older version has no recorded charge: it is in dollars
	id, _ := app.db.Insert(`INSERT INTO orders(user_id,username,product_id,product_name,amount_usd,provider_ref,created_at) VALUES(?,'c',?,'1M',9.9,'cs_old',1)`, uid, pid)
	if app.fulfilOrder(id, "cs_old", 990, "jpy") == nil {
		t.Fatal("990 yen for 9.90 dollars")
	}
	if err := app.fulfilOrder(id, "cs_old", 990, "usd"); err != nil {
		t.Fatal(err)
	}
}
