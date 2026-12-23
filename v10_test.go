package main

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

func tplFile(t *testing.T, name string) string {
	t.Helper()
	b, err := payTemplates.ReadFile("payfiles/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func insecurePay(t *testing.T) {
	payInsecure = true
	t.Cleanup(func() { payInsecure = false })
}

// payTestApp has an admin, a verified customer and a $9.90 product.
func payTestApp(t *testing.T) (app *App, admin, cust *tclient, uid, pid int64) {
	app = newTestApp(t)
	admin, cust, uid, pid = payTestSetup(t, app)
	return
}

func payTestSetup(t *testing.T, app *App) (admin, cust *tclient, uid, pid int64) {
	insecurePay(t)
	app.setSettingJSON("portal", PortalConfig{TermsVersion: "1", PublicURL: "https://panel.example.com", AutoBuy: true})
	aid, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at) VALUES('root','x','admin',1)`)
	uid, _ = app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,email_verified,signup_source,terms_at,terms_version,country,locale) VALUES('c@x.io','x','user',1,'c@x.io',1,'email',1,'1','JP','ja')`)
	pid, _ = app.db.Insert(`INSERT INTO products(name,token_quota,monthly_quota,valid_days,price_usd,enabled,sort,created_at) VALUES('1M',1000000,0,30,9.9,1,0,1)`)
	login := func(id int64) *tclient {
		w := httptest.NewRecorder()
		app.newSession(w, httptest.NewRequest("GET", "/", nil), id)
		c := newClient(t, app)
		for _, ck := range w.Result().Cookies() {
			c.cookies[ck.Name] = ck
		}
		return c
	}
	return login(aid), login(uid), uid, pid
}

func (c *tclient) must(method, path string, body any) map[string]any {
	c.t.Helper()
	st, m, _ := c.do(method, path, body)
	if st != 200 {
		c.t.Fatal(method, path, st, m)
	}
	return m
}

func call(app *App, method, target, body string, hdr map[string]string) (int, string) {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	app.panelHandler().ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func epaySign(v url.Values, key string) string {
	ks := []string{}
	for k := range v {
		if k != "sign" && k != "sign_type" && v.Get(k) != "" {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	for i, k := range ks {
		ks[i] = k + "=" + v.Get(k)
	}
	h := md5.Sum([]byte(strings.Join(ks, "&") + key))
	return hex.EncodeToString(h[:])
}

func TestPayTemplatesValid(t *testing.T) {
	es, _ := payTemplates.ReadDir("payfiles")
	if len(es) != 4 {
		t.Fatal(len(es))
	}
	for _, e := range es {
		if _, err := parsePayFile([]byte(tplFile(t, strings.TrimSuffix(e.Name(), ".json")))); err != nil {
			t.Error(e.Name(), err)
		}
	}
	// every complete example in the document must be accepted too
	n := 0
	for _, part := range strings.Split(payDoc, "```json\n")[1:] {
		js, _, _ := strings.Cut(part, "```")
		if strings.Contains(js, `"format"`) {
			n++
			if _, err := parsePayFile([]byte(js)); err != nil {
				t.Error("doc example", n, err)
			}
		}
	}
	if n == 0 {
		t.Error("no complete example in the document")
	}
}

func TestPayFileRejected(t *testing.T) {
	ep, ko := tplFile(t, "epay"), tplFile(t, "komoju")
	for name, c := range map[string][3]string{
		"unknown key":            {ep, `"exclude": ["sign_type"], "suffix"`, `"excludes": ["sign_type"], "suffix"`},
		"undeclared host":        {ko, `"hosts": ["komoju.com"]`, `"hosts": ["example.com"]`},
		"ip as host":             {ko, `"hosts": ["komoju.com"]`, `"hosts": ["komoju.com", "127.0.0.1"]`},
		"http url":               {ko, `"url": "https://komoju.com/api/v1/sessions"`, `"url": "http://komoju.com/api/v1/sessions"`},
		"host by user@":          {ko, `"url": "https://komoju.com/api/v1/sessions"`, `"url": "https://komoju.com@evil.com/"`},
		"secret in browser form": {ep, `"name": "{{order.product}}"`, `"name": "{{param.key}}"`},
		"signature without secret": {ep, `"suffix": "{{param.key}}", "field": "sign" },
    "result"`, `"field": "sign" },
    "result"`},
		"optional signing secret": {ep, `"label": "商户密钥（key）", "type": "secret", "required": true`, `"label": "商户密钥（key）", "type": "secret"`},
		"unknown variable":        {ep, `{{order.no}}`, `{{order.nope}}`},
		"no amount check":         {ep, `"amount": "money",`, ``},
		"secret default":          {ko, `"label": "Secret key（sk_…）",`, `"label": "x", "default": "sk_live",`},
		"id stripe":               {ep, `"id": "epay"`, `"id": "stripe"`},
	} {
		s := strings.Replace(c[0], c[1], c[2], 1)
		if s == c[0] {
			t.Fatal(name, "test did not change the file")
		}
		if _, err := parsePayFile([]byte(s)); err == nil {
			t.Error(name, "was accepted")
		}
	}
	if err := payDialControl("tcp", "93.184.216.34:443", nil); err != nil {
		t.Error(err)
	}
	for _, ip := range []string{"127.0.0.1:443", "10.0.0.5:443", "169.254.169.254:80", "[::1]:443", "[::ffff:127.0.0.1]:443", "[fd00::1]:443", "100.64.0.1:443", "0.0.0.0:443"} {
		if payDialControl("tcp", ip, nil) == nil {
			t.Error("private address allowed:", ip)
		}
	}
}

func TestParseMinor(t *testing.T) {
	for _, c := range []struct {
		s, unit string
		dec     int
		want    int64
	}{{"9.9", "", 2, 990}, {"9.90", "decimal", 2, 990}, {"10", "", 2, 1000}, {"9.9000", "", 2, 990}, {"1480", "", 0, 1480}, {"1480", "minor", 0, 1480}, {"990", "minor", 2, 990}} {
		if got, err := parseMinor(c.s, c.unit, c.dec); err != nil || got != c.want {
			t.Error(c, got, err)
		}
	}
	for _, s := range []string{"", "-1", "1e3", "9.901", "0x10", "1,000", "NaN"} {
		if _, err := parseMinor(s, "", 2); err == nil {
			t.Error("accepted", s)
		}
	}
}

func TestEpayFlow(t *testing.T) {
	app, admin, cust, uid, pid := payTestApp(t)
	status := 0
	var no string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.php" || r.URL.Query().Get("key") != "K3Y" {
			w.WriteHeader(404)
			return
		}
		fmt.Fprintf(w, `{"code":1,"status":%d,"out_trade_no":"%s","money":"71.28","trade_no":"T9"}`, status, r.URL.Query().Get("out_trade_no"))
	}))
	defer gw.Close()

	if st, _, _ := cust.do("POST", "/panel/api/admin/pay", map[string]any{"file": tplFile(t, "epay")}); st != 403 {
		t.Fatal("customers must not upload payment files", st)
	}
	v := admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": tplFile(t, "epay")})
	if v["enabled"] != false {
		t.Fatal("an uploaded file must start switched off")
	}
	set := map[string]any{"enabled": true, "rate": 7.2, "params": map[string]string{"gateway": gw.URL, "pid": "1001", "type": "alipay"}}
	if st, _, _ := admin.do("PUT", "/panel/api/admin/pay/epay", set); st != 400 {
		t.Fatal("enabled without its key", st)
	}
	set["params"].(map[string]string)["key"] = "K3Y"
	admin.must("PUT", "/panel/api/admin/pay/epay", set)
	list := admin.must("GET", "/panel/api/admin/pay", nil)
	js, _ := json.Marshal(list["channels"])
	if strings.Contains(string(js), "K3Y") {
		t.Fatal("secret returned to the browser")
	}
	var stored string
	app.db.QueryRow(`SELECT params FROM pay_channels`).Scan(&stored)
	if strings.Contains(stored, "K3Y") {
		t.Fatal("secret stored in plain text")
	}

	buy := func() url.Values {
		m := cust.must("POST", "/panel/api/billing/checkout", map[string]any{"product_id": pid, "channel": "epay"})
		f := url.Values{}
		for k, x := range m["form"].(map[string]any) {
			f.Set(k, x.(string))
		}
		if m["url"] != gw.URL+"/submit.php" || f.Get("money") != "71.28" || f.Get("sign") != epaySign(f, "K3Y") {
			t.Fatal(m)
		}
		no = f.Get("out_trade_no")
		return f
	}
	form := buy()
	notify := func(q url.Values) (int, string) {
		return call(app, "GET", "/panel/api/billing/pay/epay/notify?"+q.Encode(), "", nil)
	}
	good := url.Values{"pid": {"1001"}, "trade_no": {"T1"}, "out_trade_no": {no}, "type": {"alipay"}, "name": {"1M"}, "money": {"71.28"}, "trade_status": {"TRADE_SUCCESS"}, "sign_type": {"MD5"}}
	resign := func(q url.Values, key string) url.Values {
		n, _ := url.ParseQuery(q.Encode())
		n.Set("sign", epaySign(n, key))
		return n
	}
	if st, _ := notify(resign(good, "wrong")); st != 400 {
		t.Fatal("forged callback", st)
	}
	if st, _ := notify(form); st == 200 && app.currentPlan(uid) != nil {
		t.Fatal("our own signed form was accepted as a payment")
	}
	cheap, _ := url.ParseQuery(good.Encode())
	cheap.Set("money", "0.01")
	if st, _ := notify(resign(cheap, "K3Y")); st != 422 || app.currentPlan(uid) != nil {
		t.Fatal("wrong amount", st)
	}
	dup := resign(good, "K3Y")
	if st, _ := call(app, "GET", "/panel/api/billing/pay/epay/notify?"+dup.Encode()+"&money=1", "", nil); st != 400 {
		t.Fatal("duplicate parameter", st)
	}
	for range 2 {
		if st, b := notify(resign(good, "K3Y")); st != 200 || b != "success" {
			t.Fatal(st, b)
		}
	}
	if p := app.currentPlan(uid); p == nil || p.TokenQuota != 1000000 {
		t.Fatal("must be granted exactly once", p)
	}
	// the callback of the next order is lost: the query settles it
	buy()
	var oid int64
	app.db.QueryRow(`SELECT id FROM orders WHERE pay_no=?`, no).Scan(&oid)
	path := fmt.Sprintf("/panel/api/billing/orders/%d", oid)
	if m := cust.must("GET", path, nil); m["status"] != "pending" || m["pay"] == nil {
		t.Fatal(m)
	}
	status = 1
	app.db.Exec(`UPDATE orders SET created_at=created_at-120, checked_at=0`)
	app.payTick(context.Background())
	if m := cust.must("GET", path, nil); m["status"] != "paid" {
		t.Fatal(m)
	}
	if p := app.currentPlan(uid); p.TokenQuota != 2000000 {
		t.Fatal(p)
	}
	st, _, res := cust.do("GET", "/panel/api/billing/return/"+no, nil)
	if st != 303 || res.Header.Get("Location") != fmt.Sprintf("/#/billing?order=%d", oid) {
		t.Fatal(st, res.Header)
	}
	// replacing the file switches the channel off; paid orders of a disabled channel still settle
	if st, m, _ := admin.do("POST", "/panel/api/admin/pay", map[string]any{"file": tplFile(t, "epay")}); st != 409 || m["code"] != "exists" {
		t.Fatal(st, m)
	}
	form = buy()
	admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": tplFile(t, "epay"), "replace": true})
	if st, _, _ := cust.do("POST", "/panel/api/billing/checkout", map[string]any{"product_id": pid, "channel": "epay"}); st != 503 {
		t.Fatal(st)
	}
	good.Set("out_trade_no", no)
	if st, b := notify(resign(good, "K3Y")); st != 200 || app.currentPlan(uid).TokenQuota != 3000000 {
		t.Fatal(st, b)
	}
}

func TestSortedJSONAndRSA(t *testing.T) {
	app, admin, cust, uid, pid := payTestApp(t)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("x-api-key") != "AK" || !strings.Contains(string(b), `"price_amount":9.90`) {
			w.WriteHeader(400)
		}
		io.WriteString(w, `{"id":"i1","invoice_url":"https://nowpayments.io/payment/?iid=1"}`)
	}))
	defer gw.Close()
	file := strings.Replace(tplFile(t, "nowpayments"), "https://api.nowpayments.io", "{{param.gateway}}", 1)
	file = strings.Replace(file, `"params": [`, `"params": [{"key":"gateway","label":"g","type":"url","required":true},`, 1)
	admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": file})
	admin.must("PUT", "/panel/api/admin/pay/nowpayments", map[string]any{"enabled": true, "params": map[string]string{"gateway": gw.URL, "api_key": "AK", "ipn_secret": "S"}})
	m := cust.must("POST", "/panel/api/billing/checkout", map[string]any{"product_id": pid, "channel": "nowpayments"})
	if !strings.HasPrefix(m["url"].(string), "https://nowpayments.io/") {
		t.Fatal(m)
	}
	var no string
	app.db.QueryRow(`SELECT pay_no FROM orders`).Scan(&no)
	send := func(state string) int {
		// keys unsorted on the wire, nested object, a URL that Go would HTML-escape
		sorted := fmt.Sprintf(`{"fee":{"a":1,"b":"x&y"},"order_id":"%s","payment_id":5,"payment_status":"%s","price_amount":9.9,"price_currency":"usd"}`, no, state)
		wire := fmt.Sprintf(`{"payment_status":"%s", "payment_id":5, "order_id":"%s", "price_currency":"usd","price_amount":9.9,"fee":{"b":"x&y","a":1}}`, state, no)
		h := hmac.New(sha512.New, []byte("S"))
		h.Write([]byte(sorted))
		st, _ := call(app, "POST", "/panel/api/billing/pay/nowpayments/notify", wire, map[string]string{"x-nowpayments-sig": hex.EncodeToString(h.Sum(nil))})
		return st
	}
	if send("partially_paid") != 200 || app.currentPlan(uid) != nil {
		t.Fatal("partial payment must not grant")
	}
	if send("finished") != 200 || app.currentPlan(uid) == nil {
		t.Fatal("not granted")
	}

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	c := &payCtx{file: &PayFile{}, param: map[string]string{"pub": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}}
	s := &PaySign{Algorithm: "rsa-sha256", Encoding: "base64", Source: "template", Template: "{{timestamp}}.{{raw_body}}", Key: "{{param.pub}}", Header: "X-Sig", Tolerance: 300, Parts: &PaySignParts{";", "h1", "ts"}}
	now := time.Now()
	body := []byte(`{"a":1}`)
	sign := func(ts int64) http.Header {
		d := sha256.Sum256([]byte(fmt.Sprintf("%d.%s", ts, body)))
		b, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
		return http.Header{"X-Sig": {fmt.Sprintf("ts=%d;h1=%s", ts, base64.StdEncoding.EncodeToString(b))}}
	}
	if err := c.verify(s, nil, nil, body, sign(now.Unix()), now); err != nil {
		t.Fatal(err)
	}
	if c.verify(s, nil, nil, []byte(`{"a":2}`), sign(now.Unix()), now) == nil || c.verify(s, nil, nil, body, sign(now.Unix()-900), now) == nil {
		t.Fatal("tampered or old callback accepted")
	}
}

func TestBankTransfer(t *testing.T) {
	app, admin, cust, uid, pid := payTestApp(t)
	admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": tplFile(t, "bank-transfer")})
	admin.must("PUT", "/panel/api/admin/pay/bank-transfer", map[string]any{"enabled": true, "rate": 150, "params": map[string]string{"account": "みずほ {{order.id}}", "currency": "JPY"}})
	m := cust.must("POST", "/panel/api/billing/checkout", map[string]any{"product_id": pid, "channel": "bank-transfer"})
	// parameter values are inserted as they are, never expanded again
	if s := m["instructions"].(string); !strings.Contains(s, "1485 JPY") || !strings.Contains(s, "みずほ {{order.id}}") {
		t.Fatal(s)
	}
	if st, _ := call(app, "POST", "/panel/api/billing/pay/bank-transfer/notify", "{}", nil); st != 404 {
		t.Fatal(st)
	}
	admin.must("POST", fmt.Sprintf("/panel/api/admin/orders/%.0f/paid", m["order_id"]), nil)
	if app.currentPlan(uid) == nil {
		t.Fatal("not granted")
	}
}

// KOMOJU-style channel: the first purchase saves the card, later purchases charge it.
func TestAutoBuyPayFile(t *testing.T) {
	app, admin, cust, uid, pid := payTestApp(t)
	charges, mode, captured := 0, "ok", map[string]bool{}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _, _ := r.BasicAuth(); u != "sk" {
			w.WriteHeader(401)
			return
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		switch {
		case r.URL.Path == "/api/v1/sessions":
			if in["mode"] != "customer_payment" {
				t.Error("mode", in["mode"])
			}
			io.WriteString(w, `{"id":"s1","session_url":"https://komoju.com/sessions/s1"}`)
		case r.Method == "POST":
			charges++
			no := in["external_order_num"].(string)
			if in["customer"] != "cus_1" {
				t.Error("customer", in["customer"])
			}
			if mode == "declined" {
				w.WriteHeader(402)
				io.WriteString(w, `{"error":{"message":"card declined"}}`)
				return
			}
			captured[no] = true
			if mode == "drop" { // charged, but the answer is lost
				w.WriteHeader(502)
				return
			}
			fmt.Fprintf(w, `{"id":"p","status":"captured","total":1485,"currency":"JPY","external_order_num":"%s"}`, no)
		default:
			no := r.URL.Query().Get("external_order_num")
			if !captured[no] {
				io.WriteString(w, `{"data":[]}`)
				return
			}
			fmt.Fprintf(w, `{"data":[{"id":"p","status":"captured","total":1485,"currency":"JPY","external_order_num":"%s","customer":"cus_1"}]}`, no)
		}
	}))
	defer gw.Close()
	file := strings.ReplaceAll(tplFile(t, "komoju"), "https://komoju.com/api", "{{param.gateway}}/api")
	file = strings.Replace(file, `"params": [`, `"params": [{"key":"gateway","label":"g","type":"url","required":true},`, 1)
	admin.must("POST", "/panel/api/admin/pay", map[string]any{"file": file})
	admin.must("PUT", "/panel/api/admin/pay/komoju", map[string]any{"enabled": true, "rate": 150, "params": map[string]string{"gateway": gw.URL, "secret_key": "sk", "webhook_secret": "wh"}})
	want := map[string]any{"product_id": pid, "channel": "komoju", "on_expiry": true, "on_low": true, "threshold_pct": 10, "cap": 40, "price": 9.9, "currency": "USD"}
	if st, m, _ := cust.do("POST", "/panel/api/billing/autobuy", want); st != 400 || m["code"] != "auto_consent" {
		t.Fatal("no consent", st, m)
	}
	want["accept"] = true
	if m := cust.must("POST", "/panel/api/billing/autobuy", want); m["url"] == nil {
		t.Fatal(m)
	}
	var no string
	app.db.QueryRow(`SELECT pay_no FROM orders`).Scan(&no)
	body := fmt.Sprintf(`{"type":"payment.captured","data":{"id":"p0","status":"captured","total":1485,"currency":"JPY","external_order_num":"%s","customer":"cus_1"}}`, no)
	h := hmac.New(sha256.New, []byte("wh"))
	h.Write([]byte(body))
	if st, b := call(app, "POST", "/panel/api/billing/pay/komoju/notify", body, map[string]string{"X-Komoju-Signature": hex.EncodeToString(h.Sum(nil))}); st != 200 {
		t.Fatal(st, b)
	}
	b := app.autoBuy(uid)
	if b.Status != "on" || strings.Contains(b.TokenEnc, "cus_1") {
		t.Fatalf("%+v", b)
	}
	tick := func() {
		app.db.Exec(`UPDATE auto_buy SET next_try=0`)
		app.autoTick(context.Background())
	}
	tick()
	if charges != 0 {
		t.Fatal("charged with a full plan")
	}
	use := func(n int64) {
		app.db.Exec(`INSERT INTO usage_user_daily(date,user_id,source,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,?,?,1,?,0)`, time.Now().Format("2006-01-02"), uid, "web", fmt.Sprint(n), n)
	}
	use(950000)
	tick()
	if p := app.currentPlan(uid); charges != 1 || p.TokenQuota != 2000000 {
		t.Fatal("low top-up", charges, p)
	}
	// the answer gets lost: no second charge, the query settles the order
	mode = "drop"
	use(1000000)
	tick()
	tick()
	if charges != 2 || app.currentPlan(uid).TokenQuota != 2000000 {
		t.Fatal("charged again without knowing the result", charges)
	}
	app.db.Exec(`UPDATE orders SET created_at=created_at-120 WHERE status='pending'`)
	app.payTick(context.Background())
	if app.currentPlan(uid).TokenQuota != 3000000 {
		t.Fatal("query did not settle the charge")
	}
	mode = "ok"
	use(1000001)
	tick()
	if charges != 3 {
		t.Fatal(charges)
	}
	// 3 × $9.90 are used; a $30 cap stops the next one
	app.db.Exec(`UPDATE auto_buy SET cap_usd=30`)
	use(1000002)
	tick()
	if charges != 3 || app.autoBuy(uid).LastError != "cap" {
		t.Fatal("cap ignored", charges)
	}
	app.db.Exec(`UPDATE auto_buy SET cap_usd=100`)
	mode = "declined"
	for range 5 {
		tick()
	}
	if b := app.autoBuy(uid); charges != 6 || b.Status != "paused" || b.LastError != "declined" {
		t.Fatalf("should pause after three declined payments: %d %+v", charges, b)
	}
	cust.must("POST", "/panel/api/billing/autobuy/off", nil)
	if b := app.autoBuy(uid); b.Status != "off" || b.TokenEnc != "" {
		t.Fatalf("%+v", b)
	}
}

func TestAutoBuyStripe(t *testing.T) {
	app, _, cust, uid, pid := payTestApp(t)
	idem := map[string]int{}
	fail, detached := false, make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch {
		case r.URL.Path == "/v1/checkout/sessions":
			if r.Form.Get("mode") != "setup" || r.Form.Get("customer_creation") != "always" {
				t.Error(r.Form)
			}
			io.WriteString(w, `{"id":"cs_setup","url":"https://checkout.stripe.com/x"}`)
		case strings.HasPrefix(r.URL.Path, "/v1/setup_intents/"):
			io.WriteString(w, `{"status":"succeeded","payment_method":{"id":"pm_1","card":{"brand":"visa","last4":"4242"}}}`)
		case r.URL.Path == "/v1/payment_intents":
			idem[r.Header.Get("Idempotency-Key")]++
			if r.Form.Get("customer") != "cus_1" || r.Form.Get("payment_method") != "pm_1" || r.Form.Get("off_session") != "true" || r.Form.Get("amount") != "990" {
				t.Error(r.Form)
			}
			if fail {
				w.WriteHeader(500)
				io.WriteString(w, `{}`)
				return
			}
			io.WriteString(w, `{"id":"pi_1","status":"succeeded","amount_received":990,"currency":"usd"}`)
		case strings.HasSuffix(r.URL.Path, "/detach"):
			detached <- r.URL.Path
			io.WriteString(w, `{}`)
		}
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
	in := map[string]any{"product_id": pid, "channel": "stripe", "on_expiry": true, "cap": 50, "price": 9.9, "currency": "USD", "accept": true}
	cust.must("POST", "/panel/api/billing/autobuy", in)
	hook := func(body string) {
		ts := fmt.Sprint(time.Now().Unix())
		m := hmac.New(sha256.New, []byte("whsec"))
		m.Write([]byte(ts + "." + body))
		if st, b := call(app, "POST", "/panel/api/billing/stripe/webhook", body, map[string]string{"Stripe-Signature": "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))}); st != 200 {
			t.Fatal(st, b)
		}
	}
	hook(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_setup","mode":"setup","payment_status":"no_payment_required","customer":"cus_1","setup_intent":"seti_1"}}}`)
	if b := app.autoBuy(uid); b.Status != "on" || b.TokenLabel != "visa •••• 4242" {
		t.Fatalf("%+v", b)
	}
	pr, _ := app.productByID(pid)
	app.grantPlan(uid, pr, "replace", "")
	tick := func() {
		app.db.Exec(`UPDATE auto_buy SET next_try=0`)
		app.autoTick(context.Background())
	}
	tick()
	if len(idem) != 0 {
		t.Fatal("charged 30 days early")
	}
	// renewal an hour before expiry: a fresh plan, usage of earlier today not counted, no roll-over
	app.db.Exec(`INSERT INTO usage_user_daily(date,user_id,source,model,requests,prompt_tokens,completion_tokens) VALUES(?,?,'web','m',1,600000,0)`, time.Now().Format("2006-01-02"), uid)
	app.db.Exec(`UPDATE user_plans SET expires_at=?`, time.Now().Unix()+1800)
	fail = true
	tick()
	app.db.Exec(`UPDATE orders SET created_at=created_at-300, checked_at=0`)
	fail = false
	tick()
	if len(idem) != 1 {
		t.Fatal("a retry must reuse the idempotency key", idem)
	}
	p := app.currentPlan(uid)
	if p.TokenQuota != 1000000 || p.Used != 0 || p.UsedMonth != 0 || p.DaysLeft != 30 {
		t.Fatalf("%+v", p)
	}
	hook(`{"type":"payment_intent.succeeded","data":{"object":{"id":"pi_1","amount_received":990,"currency":"usd","metadata":{"order_id":"1"}}}}`)
	if q := app.currentPlan(uid); q.ID != p.ID || q.TokenQuota != 1000000 {
		t.Fatal("granted twice")
	}
	// a price change needs new consent
	app.db.Exec(`UPDATE products SET price_usd=19.9`)
	app.db.Exec(`UPDATE user_plans SET expires_at=?`, time.Now().Unix()+1800)
	tick()
	if b := app.autoBuy(uid); len(idem) != 1 || b.Status != "paused" || b.LastError != "price_changed" {
		t.Fatalf("%v %+v", idem, b)
	}
	if st, m, _ := cust.do("POST", "/panel/api/billing/autobuy", in); st != 409 || m["code"] != "price_changed" {
		t.Fatal(st, m)
	}
	cust.must("POST", "/panel/api/billing/autobuy/off", nil)
	select {
	case p := <-detached:
		if p != "/v1/payment_methods/pm_1/detach" {
			t.Fatal(p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("card not removed at Stripe")
	}
}

func TestTrialTokens(t *testing.T) {
	app, admin, _, _, _ := payTestApp(t)
	set := func(tokens, days int, adminUsers bool) int {
		c := app.portal()
		c.TrialTokens, c.TrialDays, c.TrialAdminUsers = int64(tokens), days, adminUsers
		st, _, _ := admin.do("PUT", "/panel/api/admin/portal", c)
		return st
	}
	if set(1000, 0, false) != 400 || set(1000, 181, false) != 400 || set(-1, 30, false) != 400 {
		t.Fatal("bad trial settings accepted")
	}
	mk := func(name string) int64 {
		admin.must("POST", "/panel/api/users", map[string]any{"username": name, "password": "password1", "role": "user"})
		var id int64
		app.db.QueryRow(`SELECT id FROM users WHERE username=?`, name).Scan(&id)
		return id
	}
	if set(50000, 14, false) != 200 || app.currentPlan(mk("u1")) != nil {
		t.Fatal("admin-created users get no trial unless chosen")
	}
	set(50000, 14, true)
	if p := app.currentPlan(mk("u2")); p == nil || p.TokenQuota != 50000 || p.DaysLeft != 14 || p.ProductName != "测试额度" {
		t.Fatalf("%+v", p)
	}
	id, _ := app.db.Insert(`INSERT INTO users(username,password_hash,role,created_at,email,signup_source,locale) VALUES('n@x.io','x','user',1,'n@x.io','email','ja')`)
	app.markVerified(id)
	app.db.Exec(`UPDATE users SET email_verified=0 WHERE id=?`, id)
	app.markVerified(id) // verifying again must not add another trial
	var n int
	app.db.QueryRow(`SELECT COUNT(*) FROM user_plans WHERE user_id=?`, id).Scan(&n)
	if p := app.currentPlan(id); n != 1 || p.TokenQuota != 50000 || p.ProductName != "お試しクレジット" {
		t.Fatal(n, p)
	}
}
