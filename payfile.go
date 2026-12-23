// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Payment files (支付文件): a JSON description of one payment channel — how to create a payment,
// how to verify the gateway's callback, and optionally how to query an order and charge a saved
// payment method. The format is documented in docs/payment-file.md.
//
// An uploaded file is data, never code. What it can do is limited on purpose:
//   - it only talks HTTPS to the hosts it declares (or the host of a "url" parameter the admin
//     fills in), never to private or loopback addresses, and redirects are not followed
//   - a callback must carry a signature made with a secret the admin entered, and the paid amount
//     must equal the order's amount, before anything is granted
//   - secrets are encrypted at rest and may not appear in anything the customer's browser sees

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	payFormat   = "ollamadeck-payment/1"
	payFileMax  = 128 << 10
	payReplyMax = 1 << 20
)

//go:embed payfiles/*.json
var payTemplates embed.FS

//go:embed docs/payment-file.md
var payDoc string

// payInsecure lets tests use a local http server. Never set outside tests.
var payInsecure = false

// ---------- format ----------

// LText is one string, or one string per language.
type LText map[string]string

func (t *LText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = LText{"": s}
		return nil
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		return errors.New(`应为字符串，或按语言写成 {"zh-CN":"…","en":"…"}`)
	}
	*t = m
	return nil
}

func (t LText) get(lang string) string {
	for _, l := range []string{lang, "", "en", "ja", "zh-CN", "zh-TW", "ko"} {
		if s := t[l]; s != "" {
			return s
		}
	}
	return ""
}

type PayFile struct {
	Schema      string      `json:"$schema,omitempty"`
	Comment     any         `json:"$comment,omitempty"`
	Format      string      `json:"format"`
	ID          string      `json:"id"`
	Name        LText       `json:"name"`
	Description LText       `json:"description,omitempty"`
	Version     string      `json:"version"`
	Homepage    string      `json:"homepage,omitempty"`
	Currency    string      `json:"currency"`              // ISO 4217, or {{param.x}}
	AmountUnit  string      `json:"amount_unit,omitempty"` // decimal (9.90) | minor (990)
	Hosts       []string    `json:"hosts,omitempty"`
	Params      []PayParam  `json:"params,omitempty"`
	Create      *PayRequest `json:"create"`
	CreateSave  *PayRequest `json:"create_save,omitempty"` // first purchase that also saves the payment method
	Notify      *PayNotify  `json:"notify,omitempty"`
	Query       *PayRequest `json:"query,omitempty"`
	Charge      *PayRequest `json:"charge,omitempty"`
}

type PayParam struct {
	Key       string      `json:"key"`
	Label     LText       `json:"label"`
	Type      string      `json:"type"` // text | textarea | url | secret | number | select
	Required  bool        `json:"required,omitempty"`
	Default   string      `json:"default,omitempty"`
	Hint      LText       `json:"hint,omitempty"`
	Multiline bool        `json:"multiline,omitempty"` // secret spanning lines (PEM keys)
	Options   []PayOption `json:"options,omitempty"`
}

type PayOption struct {
	Value string `json:"value"`
	Label LText  `json:"label"`
}

type PayRequest struct {
	Type         string            `json:"type,omitempty"` // create only: request | redirect | form | manual
	Method       string            `json:"method,omitempty"`
	URL          string            `json:"url,omitempty"`
	Query        map[string]string `json:"query,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	BasicAuth    *PayBasic         `json:"basic_auth,omitempty"`
	BodyType     string            `json:"body_type,omitempty"` // json | form
	Body         map[string]any    `json:"body,omitempty"`
	Sign         *PaySign          `json:"sign,omitempty"`
	Instructions LText             `json:"instructions,omitempty"` // manual
	Result       *PayResult        `json:"result,omitempty"`
}

type PayBasic struct {
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
}

type PayMatch struct {
	Path string   `json:"path"`
	In   []string `json:"in"`
}

// PayResult says where to find things in a reply or a callback (dotted paths, numbers index arrays).
type PayResult struct {
	// create
	OK     *PayMatch `json:"ok,omitempty"`
	PayURL string    `json:"pay_url,omitempty"`
	QR     string    `json:"qr,omitempty"`
	// notify, query, charge
	Paid       *PayMatch `json:"paid,omitempty"`
	Failed     *PayMatch `json:"failed,omitempty"`
	Order      string    `json:"order,omitempty"`
	Amount     string    `json:"amount,omitempty"`
	Currency   string    `json:"currency,omitempty"`
	Token      string    `json:"token,omitempty"`
	TokenLabel string    `json:"token_label,omitempty"`
	// all
	Ref   string `json:"ref,omitempty"`
	Error string `json:"error,omitempty"`
}

type PaySign struct {
	Algorithm string   `json:"algorithm"`
	Encoding  string   `json:"encoding,omitempty"` // hex | HEX | base64
	Source    string   `json:"source"`             // sorted | sorted_json | raw | template
	Template  string   `json:"template,omitempty"`
	Prefix    string   `json:"prefix,omitempty"`
	Suffix    string   `json:"suffix,omitempty"`
	Key       string   `json:"key,omitempty"`
	Exclude   []string `json:"exclude,omitempty"`
	KeepEmpty bool     `json:"keep_empty,omitempty"`
	// where the signature goes (request) or is read from (callback): exactly one
	Field        string `json:"field,omitempty"`
	Header       string `json:"header,omitempty"`
	HeaderPrefix string `json:"header_prefix,omitempty"`
	// callback only: a header like "t=…,v1=…", and the replay window
	Parts     *PaySignParts `json:"parts,omitempty"`
	Tolerance int64         `json:"tolerance_seconds,omitempty"`
}

type PaySignParts struct {
	Separator string `json:"separator"`
	Signature string `json:"signature"`
	Timestamp string `json:"timestamp"`
}

type PayNotify struct {
	Method string     `json:"method,omitempty"` // POST | GET
	Format string     `json:"format"`           // json | form | query
	Verify *PaySign   `json:"verify"`
	Result *PayResult `json:"result"`
	Reply  *PayReply  `json:"reply,omitempty"`
}

type PayReply struct {
	Body        string `json:"body"`
	ContentType string `json:"content_type,omitempty"`
}

// ---------- validation ----------

var (
	rePayID    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)
	rePayKey   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	rePayVar   = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.\-\[\]]+)\s*\}\}`)
	rePayHost  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)
	rePayURL   = regexp.MustCompile(`^(?:https://([a-z0-9.-]+)|\{\{\s*param\.([a-z0-9_]+)\s*\}\})(/.*)?$`)
	reCurrency = regexp.MustCompile(`^[A-Z]{3}$`)
	reAmount   = regexp.MustCompile(`^\d{1,12}(\.\d{1,18})?$`)
	reHeader   = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// variables a request template may use
var payVars = []string{"order.no", "order.id", "order.amount", "order.amount_minor", "order.amount_usd", "order.currency", "order.currency_lower",
	"order.product", "order.days", "user.id", "user.email", "user.locale", "user.country", "user.ip",
	"notify_url", "return_url", "cancel_url", "now", "now_ms", "now_iso", "nonce"}

func parsePayFile(raw []byte) (*PayFile, error) {
	if len(raw) > payFileMax {
		return nil, errors.New("文件太大（最多 128 KB）")
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelt key must not silently drop a check
	dec.UseNumber()
	var f PayFile
	if err := dec.Decode(&f); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			line := 1 + bytes.Count(raw[:min(int(se.Offset), len(raw))], []byte("\n"))
			return nil, fmt.Errorf("第 %d 行附近 JSON 语法错误：%s", line, se.Error())
		}
		return nil, fmt.Errorf("文件内容不符合格式：%s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("文件里只能有一个 JSON 对象")
	}
	if err := f.validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

func (f *PayFile) param(key string) *PayParam {
	for i := range f.Params {
		if f.Params[i].Key == key {
			return &f.Params[i]
		}
	}
	return nil
}

// checkTpl: every variable must exist; secrets only where allowed.
func (f *PayFile) checkTpl(where, s string, secretOK bool, extra ...string) error {
	for _, m := range rePayVar.FindAllStringSubmatch(s, -1) {
		v := m[1]
		if k, ok := strings.CutPrefix(v, "param."); ok {
			p := f.param(k)
			if p == nil {
				return fmt.Errorf("%s 用了没有声明的参数 {{%s}}", where, v)
			}
			if p.Type == "secret" && !secretOK {
				return fmt.Errorf("%s 会被客户看到，不能包含密钥参数 {{%s}}", where, v)
			}
			continue
		}
		ok := slices.Contains(payVars, v) || slices.Contains(extra, v)
		for _, e := range extra {
			ok = ok || (strings.HasSuffix(e, ".*") && strings.HasPrefix(v, e[:len(e)-1]))
		}
		if !ok {
			return fmt.Errorf("%s 用了不存在的变量 {{%s}}", where, v)
		}
	}
	if rest := rePayVar.ReplaceAllString(s, ""); strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return fmt.Errorf("%s 的 {{ }} 写法不正确", where)
	}
	return nil
}

func (f *PayFile) checkBody(where string, v any, secretOK bool, extra []string, depth int) error {
	if depth > 8 {
		return fmt.Errorf("%s 嵌套太深", where)
	}
	switch x := v.(type) {
	case string:
		return f.checkTpl(where, x, secretOK, extra...)
	case map[string]any:
		for k, e := range x {
			if err := f.checkBody(where+"."+k, e, secretOK, extra, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for i, e := range x {
			if err := f.checkBody(where+"."+strconv.Itoa(i), e, secretOK, extra, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *PayFile) checkURL(where, u string, secretOK bool, extra []string) error {
	m := rePayURL.FindStringSubmatch(u)
	if m == nil {
		return fmt.Errorf("%s 必须以 https://域名 或 {{param.网关地址参数}} 开头，查询参数写在 query 里", where)
	}
	if strings.ContainsAny(m[3], "?#") {
		return fmt.Errorf("%s 不能带 ? 或 #，查询参数请写在 query 里", where)
	}
	if m[1] != "" && !slices.Contains(f.Hosts, m[1]) {
		return fmt.Errorf("%s 的域名 %s 没有写进 hosts", where, m[1])
	}
	if m[2] != "" {
		if p := f.param(m[2]); p == nil || p.Type != "url" || !p.Required {
			return fmt.Errorf("%s 开头的参数 %s 必须是 type=url 且 required=true", where, m[2])
		}
	}
	return f.checkTpl(where, u, secretOK, extra...)
}

var payAlgos = []string{"md5", "sha1", "sha256", "sha512", "hmac-sha1", "hmac-sha256", "hmac-sha512", "rsa-sha256"}

func (f *PayFile) checkSign(where string, s *PaySign, callback bool, extra []string) error {
	if !slices.Contains(payAlgos, s.Algorithm) {
		return fmt.Errorf("%s.algorithm 只能是 %s", where, strings.Join(payAlgos, " / "))
	}
	if !slices.Contains([]string{"", "hex", "HEX", "base64"}, s.Encoding) {
		return fmt.Errorf("%s.encoding 只能是 hex / HEX / base64", where)
	}
	if !slices.Contains([]string{"sorted", "sorted_json", "raw", "template"}, s.Source) {
		return fmt.Errorf("%s.source 只能是 sorted / sorted_json / raw / template", where)
	}
	if (s.Source == "template") != (s.Template != "") {
		return fmt.Errorf("%s：source=template 时必须写 template，其他情况不要写", where)
	}
	if (s.Field == "") == (s.Header == "") {
		return fmt.Errorf("%s 的 field 和 header 必须且只能写一个（签名放在哪里）", where)
	}
	if s.Header != "" && !reHeader.MatchString(s.Header) {
		return fmt.Errorf("%s.header 不是合法的请求头名称", where)
	}
	vars := []string{"field.*"}
	if callback {
		vars = append(vars, "raw_body", "timestamp")
	} else {
		if s.Parts != nil || s.Tolerance != 0 {
			return fmt.Errorf("%s：parts 和 tolerance_seconds 只用于回调验签", where)
		}
		vars = append(vars, extra...)
	}
	for k, v := range map[string]string{"template": s.Template, "prefix": s.Prefix, "suffix": s.Suffix, "key": s.Key} {
		if err := f.checkTpl(where+"."+k, v, true, vars...); err != nil {
			return err
		}
		// an empty secret would make the signature forgeable
		for _, m := range rePayVar.FindAllStringSubmatch(v, -1) {
			if p := f.param(strings.TrimPrefix(m[1], "param.")); strings.HasPrefix(m[1], "param.") && p != nil && p.Type == "secret" && !p.Required {
				return fmt.Errorf("%s.%s 用到的密钥参数 %s 必须是 required=true", where, k, p.Key)
			}
		}
	}
	keyed := strings.HasPrefix(s.Algorithm, "hmac-") || strings.HasPrefix(s.Algorithm, "rsa-")
	if keyed != (s.Key != "") {
		return fmt.Errorf("%s：hmac / rsa 算法必须写 key，md5 / sha 算法把密钥写在 prefix、suffix 或 template 里", where)
	}
	usesSecret := func(t string) bool {
		for _, m := range rePayVar.FindAllStringSubmatch(t, -1) {
			if k, ok := strings.CutPrefix(m[1], "param."); ok {
				if p := f.param(k); p.Type == "secret" {
					return true
				}
			}
		}
		return false
	}
	switch {
	case s.Algorithm == "rsa-sha256" && callback:
		m := rePayVar.FindStringSubmatch(s.Key)
		if m == nil || m[0] != strings.TrimSpace(s.Key) || !strings.HasPrefix(m[1], "param.") || !f.param(m[1][6:]).Required {
			return fmt.Errorf("%s.key 必须是一个 required=true 的参数（填支付平台的公钥）", where)
		}
	case keyed && !usesSecret(s.Key), !keyed && !usesSecret(s.Prefix+s.Suffix+s.Template):
		return fmt.Errorf("%s 没有用到任何 secret 参数，签名可以被伪造", where)
	}
	if callback && s.Source == "template" && !strings.Contains(s.Template, "raw_body") {
		// the signature must at least cover what we act on
		for _, p := range []string{f.Notify.Result.Order, f.Notify.Result.Amount, f.Notify.Result.Paid.Path, f.Notify.Result.Currency} {
			if p != "" && !slices.ContainsFunc(rePayVar.FindAllStringSubmatch(s.Template, -1), func(m []string) bool { return m[1] == "field."+p }) {
				return fmt.Errorf("%s.template 没有包含 {{field.%s}}，这个字段可以被篡改", where, p)
			}
		}
	}
	if s.Parts != nil && (s.Header == "" || s.Parts.Separator == "" || s.Parts.Signature == "") {
		return fmt.Errorf("%s.parts 需要 header、separator 和 signature", where)
	}
	if s.Tolerance != 0 {
		if s.Tolerance < 0 || s.Tolerance > 3600 || s.Parts == nil || s.Parts.Timestamp == "" || !strings.Contains(s.Template, "timestamp") {
			return fmt.Errorf("%s.tolerance_seconds 需要 parts.timestamp，并且 template 里要包含 {{timestamp}}", where)
		}
	}
	return nil
}

func (f *PayFile) checkRequest(where string, q *PayRequest, extra ...string) error {
	visible := q.Type == "redirect" || q.Type == "form"
	if err := f.checkURL(where+".url", q.URL, !visible, extra); err != nil {
		return err
	}
	if !slices.Contains([]string{"", "GET", "POST"}, q.Method) {
		return fmt.Errorf("%s.method 只能是 GET 或 POST", where)
	}
	if !slices.Contains([]string{"", "json", "form"}, q.BodyType) {
		return fmt.Errorf("%s.body_type 只能是 json 或 form", where)
	}
	if visible && (len(q.Headers) > 0 || q.BasicAuth != nil || q.BodyType == "json" || q.Method != "") {
		return fmt.Errorf("%s：type=%s 由客户的浏览器打开，不能写 method、headers、basic_auth 或 JSON body", where, q.Type)
	}
	if q.Type == "redirect" && len(q.Body) > 0 {
		return fmt.Errorf("%s：type=redirect 的参数写在 query 里", where)
	}
	if q.Method == "GET" && len(q.Body) > 0 {
		return fmt.Errorf("%s：GET 请求不能有 body", where)
	}
	for k, v := range q.Query {
		if err := f.checkTpl(where+".query."+k, v, !visible, extra...); err != nil {
			return err
		}
	}
	for k, v := range q.Headers {
		if !reHeader.MatchString(k) || slices.Contains([]string{"host", "content-length", "transfer-encoding", "connection"}, strings.ToLower(k)) {
			return fmt.Errorf("%s.headers 不能设置 %s", where, k)
		}
		if err := f.checkTpl(where+".headers."+k, v, true, extra...); err != nil {
			return err
		}
	}
	if q.BasicAuth != nil {
		if err := f.checkTpl(where+".basic_auth", q.BasicAuth.Username+q.BasicAuth.Password, true, extra...); err != nil {
			return err
		}
	}
	if q.bodyForm() {
		for k, v := range q.Body {
			switch v.(type) {
			case string, json.Number, bool:
			default:
				return fmt.Errorf("%s.body.%s：表单字段只能是字符串、数字或布尔值", where, k)
			}
		}
	}
	if err := f.checkBody(where+".body", map[string]any(q.Body), !visible, extra, 0); err != nil {
		return err
	}
	if q.Sign != nil {
		if q.Sign.Header != "" && visible {
			return fmt.Errorf("%s.sign：浏览器打开的页面不能带自定义请求头，请用 field", where)
		}
		return f.checkSign(where+".sign", q.Sign, false, extra)
	}
	return nil
}

func (q *PayRequest) bodyForm() bool { return q.Type == "form" || q.BodyType == "form" }

func checkMatch(where string, m *PayMatch) error {
	if m == nil || m.Path == "" || len(m.In) == 0 {
		return fmt.Errorf("%s 需要写 path 和 in", where)
	}
	return nil
}

func checkOutcome(where string, r *PayResult) error {
	if r == nil {
		return fmt.Errorf("缺少 %s", where)
	}
	if err := checkMatch(where+".paid", r.Paid); err != nil {
		return err
	}
	if r.Failed != nil {
		if err := checkMatch(where+".failed", r.Failed); err != nil {
			return err
		}
	}
	if r.Amount == "" {
		return fmt.Errorf("%s 缺少 amount：必须核对实际支付金额", where)
	}
	return nil
}

func (f *PayFile) validate() error {
	if f.Format != payFormat {
		return fmt.Errorf(`format 必须是 "%s"`, payFormat)
	}
	if !rePayID.MatchString(f.ID) || f.ID == "stripe" {
		return errors.New("id 只能用小写字母、数字和 -，2–40 位，且不能是 stripe")
	}
	if f.Name.get("") == "" || f.Version == "" {
		return errors.New("name 和 version 不能为空")
	}
	if f.Homepage != "" && !strings.HasPrefix(f.Homepage, "https://") {
		return errors.New("homepage 必须是 https:// 地址")
	}
	if !slices.Contains([]string{"", "decimal", "minor"}, f.AmountUnit) {
		return errors.New("amount_unit 只能是 decimal 或 minor")
	}
	for _, h := range f.Hosts {
		if !rePayHost.MatchString(h) {
			return fmt.Errorf("hosts 里的 %q 不是合法域名（只写小写域名，不带 https://、端口、路径和通配符）", h)
		}
	}
	if len(f.Params) > 40 {
		return errors.New("params 最多 40 个")
	}
	seen := map[string]bool{}
	for _, p := range f.Params {
		if !rePayKey.MatchString(p.Key) || seen[p.Key] {
			return fmt.Errorf("参数 key %q 不合法或重复（小写字母开头，只用小写字母、数字、下划线）", p.Key)
		}
		seen[p.Key] = true
		if !slices.Contains([]string{"text", "textarea", "url", "secret", "number", "select"}, p.Type) {
			return fmt.Errorf("参数 %s 的 type 只能是 text / textarea / url / secret / number / select", p.Key)
		}
		if p.Label.get("") == "" {
			return fmt.Errorf("参数 %s 缺少 label", p.Key)
		}
		if (p.Type == "select") != (len(p.Options) > 0) {
			return fmt.Errorf("参数 %s：只有 select 类型需要 options", p.Key)
		}
		if p.Type == "secret" && p.Default != "" {
			return fmt.Errorf("参数 %s 是密钥，不能把值写进文件的 default", p.Key)
		}
	}
	if m := rePayVar.FindStringSubmatch(f.Currency); m != nil && m[0] == f.Currency {
		p := f.param(strings.TrimPrefix(m[1], "param."))
		if !strings.HasPrefix(m[1], "param.") || p == nil || p.Type != "select" || !p.Required {
			return errors.New("currency 用参数时，该参数必须是 type=select 且 required=true")
		}
		for _, o := range p.Options {
			if !reCurrency.MatchString(o.Value) {
				return fmt.Errorf("参数 %s 的选项 %q 不是三位大写货币代码", p.Key, o.Value)
			}
		}
	} else if !reCurrency.MatchString(f.Currency) {
		return errors.New("currency 必须是三位大写货币代码，例如 JPY")
	}
	if f.Create == nil {
		return errors.New("缺少 create")
	}
	if f.Create.Type == "manual" {
		if f.Create.Instructions.get("") == "" {
			return errors.New("create.type=manual 需要写 instructions")
		}
		if f.Notify != nil || f.Query != nil || f.Charge != nil || f.CreateSave != nil || f.Create.URL != "" {
			return errors.New("create.type=manual（人工确认到账）不能写 url、notify、query、charge 或 create_save")
		}
		for l, s := range f.Create.Instructions {
			if err := f.checkTpl("create.instructions."+l, s, false); err != nil {
				return err
			}
		}
		return nil
	}
	// the callback comes first: checkSign looks at its result paths
	n := f.Notify
	if n == nil || n.Verify == nil {
		return errors.New("缺少 notify.verify：没有验签的回调不能用来自动开通")
	}
	if !slices.Contains([]string{"json", "form", "query"}, n.Format) || !slices.Contains([]string{"", "GET", "POST"}, n.Method) {
		return errors.New("notify.format 只能是 json / form / query，notify.method 只能是 GET 或 POST")
	}
	if (n.Method == "GET") != (n.Format == "query") {
		return errors.New("notify：GET 回调的 format 必须是 query，POST 回调用 json 或 form")
	}
	if err := checkOutcome("notify.result", n.Result); err != nil {
		return err
	}
	if n.Result.Order == "" {
		return errors.New("notify.result 缺少 order（商户订单号）")
	}
	if n.Format != "json" && n.Verify.Source == "sorted_json" {
		return errors.New("notify.verify.source=sorted_json 只用于 JSON 回调")
	}
	if err := f.checkSign("notify.verify", n.Verify, true, nil); err != nil {
		return err
	}
	for _, c := range []struct {
		n string
		q *PayRequest
	}{{"create", f.Create}, {"create_save", f.CreateSave}} {
		if c.q == nil {
			continue
		}
		switch c.q.Type {
		case "redirect", "form":
			if c.q.Result != nil {
				return fmt.Errorf("%s：type=%s 没有 result", c.n, c.q.Type)
			}
		case "request":
			if c.q.Result == nil || (c.q.Result.PayURL == "" && c.q.Result.QR == "") {
				return fmt.Errorf("%s.result 至少要有 pay_url 或 qr", c.n)
			}
			if c.q.Result.OK != nil {
				if err := checkMatch(c.n+".result.ok", c.q.Result.OK); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("%s.type 只能是 request / redirect / form / manual", c.n)
		}
		if err := f.checkRequest(c.n, c.q); err != nil {
			return err
		}
	}
	if f.Query != nil {
		if f.Query.Type != "" {
			return errors.New("query 不需要写 type")
		}
		if err := f.checkRequest("query", f.Query, "order.ref"); err != nil {
			return err
		}
		if err := checkOutcome("query.result", f.Query.Result); err != nil {
			return err
		}
	}
	if (f.Charge != nil) != (n.Result.Token != "") || (f.Charge != nil) != (f.CreateSave != nil) {
		return errors.New("自动续费需要同时写 create_save、notify.result.token 和 charge")
	}
	if f.Charge != nil {
		if f.Query == nil {
			return errors.New("写了 charge 就必须写 query：扣款超时后要能查到结果，避免重复扣款")
		}
		if f.Charge.Type != "" {
			return errors.New("charge 不需要写 type")
		}
		if err := f.checkRequest("charge", f.Charge, "saved.token"); err != nil {
			return err
		}
		if err := checkOutcome("charge.result", f.Charge.Result); err != nil {
			return err
		}
	}
	return nil
}

// ---------- amounts ----------

func currencyDecimals(cur string) int {
	switch cur {
	case "BIF", "CLP", "DJF", "GNF", "JPY", "KMF", "KRW", "MGA", "PYG", "RWF", "UGX", "VND", "VUV", "XAF", "XOF", "XPF":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	}
	return 2
}

func fmtMinor(n int64, dec int) string {
	if dec == 0 {
		return strconv.FormatInt(n, 10)
	}
	p := int64(math.Pow10(dec))
	return fmt.Sprintf("%d.%0*d", n/p, dec, n%p)
}

// parseMinor reads an amount exactly (no floats): "9.9" → 990, "1000" JPY → 1000.
func parseMinor(s, unit string, dec int) (int64, error) {
	s = strings.TrimSpace(s)
	if !reAmount.MatchString(s) {
		return 0, fmt.Errorf("金额格式不对：%.40q", s)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if unit == "minor" {
		dec = 0
	}
	if len(frac) > dec {
		if strings.Trim(frac[dec:], "0") != "" {
			return 0, fmt.Errorf("金额 %s 的小数位过多", s)
		}
		frac = frac[:dec]
	}
	return strconv.ParseInt(whole+frac+strings.Repeat("0", dec-len(frac)), 10, 64)
}

// ---------- rendering and signing ----------

type payCtx struct {
	file  *PayFile
	vars  map[string]string // everything but params
	param map[string]string
}

func (c *payCtx) render(s string, extra map[string]string) string {
	// one pass only: values (product names, e-mails …) are never expanded again
	return rePayVar.ReplaceAllStringFunc(s, func(m string) string {
		k := rePayVar.FindStringSubmatch(m)[1]
		if p, ok := strings.CutPrefix(k, "param."); ok {
			return c.param[p]
		}
		if v, ok := extra[k]; ok {
			return v
		}
		return c.vars[k]
	})
}

func (c *payCtx) currency() string { return c.render(c.file.Currency, nil) }

// allowedHosts: declared hosts plus the hosts of the admin's "url" parameters.
func (c *payCtx) allowedHosts() []string {
	hs := append([]string{}, c.file.Hosts...)
	for _, p := range c.file.Params {
		if p.Type == "url" {
			if u, err := url.Parse(c.param[p.Key]); err == nil && u.Host != "" && !slices.Contains(hs, u.Host) {
				hs = append(hs, u.Host)
			}
		}
	}
	return hs
}

func (c *payCtx) renderURL(tpl string) (*url.URL, error) {
	m := rePayURL.FindStringSubmatch(tpl)
	if m == nil {
		return nil, errors.New("网关地址不正确")
	}
	base := "https://" + m[1]
	if m[2] != "" {
		base = strings.TrimRight(c.param[m[2]], "/")
	}
	path := rePayVar.ReplaceAllStringFunc(m[3], func(v string) string { return url.PathEscape(c.render(v, nil)) })
	u, err := url.Parse(base + path)
	if err != nil {
		return nil, errors.New("网关地址不正确")
	}
	if u.User != nil || (u.Scheme != "https" && !payInsecure) || !slices.Contains(c.allowedHosts(), u.Host) {
		return nil, errors.New("网关地址不在允许的域名里")
	}
	return u, nil
}

func (c *payCtx) renderBody(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return c.render(x, nil), nil
	case []any:
		out := make([]any, len(x))
		for i := range x {
			r, err := c.renderBody(x[i])
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		if n, ok := x["$number"].(string); ok && len(x) == 1 { // {"$number":"{{…}}"} → a JSON number
			s := c.render(n, nil)
			if !reAmount.MatchString(s) {
				return nil, fmt.Errorf("%q 不是数字", s)
			}
			return json.Number(s), nil
		}
		out := map[string]any{}
		for k, e := range x {
			r, err := c.renderBody(e)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	}
	return v, nil
}

func scalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	return string(compactJSON(v))
}

// compactJSON sorts keys at every level and does not escape HTML characters.
func compactJSON(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func parsePEMKey(s string) (any, error) {
	s = strings.TrimSpace(s)
	var der []byte
	if b, _ := pem.Decode([]byte(s)); b != nil {
		der = b.Bytes
	} else if d, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), "")); err == nil {
		der = d // some consoles show the bare base64
	}
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	return nil, errors.New("RSA 密钥格式不正确")
}

// signInput builds the text to sign. fields are the flat values, tree the JSON body, raw the exact bytes.
func (c *payCtx) signInput(s *PaySign, fields map[string]string, tree any, raw []byte, ts string) string {
	extra := map[string]string{"raw_body": string(raw), "timestamp": ts}
	for k, v := range fields {
		extra["field."+k] = v
	}
	if tree != nil {
		for _, m := range rePayVar.FindAllStringSubmatch(s.Template, -1) {
			if p, ok := strings.CutPrefix(m[1], "field."); ok {
				extra[m[1]], _ = jsonPath(tree, p)
			}
		}
	}
	var text string
	switch s.Source {
	case "raw":
		text = string(raw)
	case "template":
		text = c.render(s.Template, extra)
	case "sorted_json":
		text = string(compactJSON(tree))
	case "sorted":
		keys := []string{}
		for k, v := range fields {
			if k == s.Field || slices.Contains(s.Exclude, k) || (v == "" && !s.KeepEmpty) {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + "=" + fields[k]
		}
		text = strings.Join(parts, "&")
	}
	return c.render(s.Prefix, extra) + text + c.render(s.Suffix, extra)
}

func (c *payCtx) digest(s *PaySign, text string) ([]byte, error) {
	news := map[string]func() hash.Hash{"md5": md5.New, "sha1": sha1.New, "sha256": sha256.New, "sha512": sha512.New}
	if alg, ok := strings.CutPrefix(s.Algorithm, "hmac-"); ok {
		key := c.render(s.Key, nil)
		if key == "" {
			return nil, errors.New("签名密钥为空")
		}
		m := hmac.New(news[alg], []byte(key))
		m.Write([]byte(text))
		return m.Sum(nil), nil
	}
	h := news[s.Algorithm]()
	h.Write([]byte(text))
	return h.Sum(nil), nil
}

func encodeSig(b []byte, enc string) string {
	switch enc {
	case "base64":
		return base64.StdEncoding.EncodeToString(b)
	case "HEX":
		return strings.ToUpper(hex.EncodeToString(b))
	}
	return hex.EncodeToString(b)
}

func (c *payCtx) sign(s *PaySign, fields map[string]string, tree any, raw []byte) (string, error) {
	text := c.signInput(s, fields, tree, raw, "")
	if s.Algorithm == "rsa-sha256" {
		k, err := parsePEMKey(c.render(s.Key, nil))
		if err != nil {
			return "", err
		}
		pk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return "", errors.New("请求签名需要 RSA 私钥")
		}
		d := sha256.Sum256([]byte(text))
		sig, err := rsa.SignPKCS1v15(rand.Reader, pk, crypto.SHA256, d[:])
		return encodeSig(sig, s.Encoding), err
	}
	b, err := c.digest(s, text)
	return encodeSig(b, s.Encoding), err
}

// verify checks a callback's signature.
func (c *payCtx) verify(s *PaySign, fields map[string]string, tree any, raw []byte, hdr http.Header, now time.Time) error {
	for _, p := range c.file.Params {
		if p.Type == "secret" && p.Required && c.param[p.Key] == "" {
			return errors.New("密钥参数还没有填写")
		}
	}
	got, ts := "", ""
	if s.Field != "" {
		if tree != nil {
			got, _ = jsonPath(tree, s.Field)
		} else {
			got = fields[s.Field]
		}
	} else {
		got = strings.TrimSpace(hdr.Get(s.Header))
	}
	got = strings.TrimPrefix(got, s.HeaderPrefix)
	sigs := []string{got}
	if s.Parts != nil {
		sigs = nil
		for _, part := range strings.Split(got, s.Parts.Separator) {
			k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
			switch k {
			case s.Parts.Signature:
				sigs = append(sigs, v)
			case s.Parts.Timestamp:
				ts = v
			}
		}
	}
	if s.Tolerance > 0 {
		t, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || t < now.Unix()-s.Tolerance || t > now.Unix()+s.Tolerance {
			return errors.New("回调时间戳超出允许范围")
		}
	}
	text := c.signInput(s, fields, tree, raw, ts)
	if tree != nil && s.Field != "" && s.Source == "sorted_json" {
		// a signature inside the body is not part of what was signed
		if m, ok := tree.(map[string]any); ok {
			cp := map[string]any{}
			for k, v := range m {
				if k != s.Field && !slices.Contains(s.Exclude, k) {
					cp[k] = v
				}
			}
			text = c.signInput(s, fields, cp, raw, ts)
		}
	}
	dec := func(x string) []byte {
		if s.Encoding == "base64" {
			b, _ := base64.StdEncoding.DecodeString(x)
			return b
		}
		b, _ := hex.DecodeString(x)
		return b
	}
	for _, sig := range sigs {
		b := dec(sig)
		if len(b) == 0 {
			continue
		}
		if s.Algorithm == "rsa-sha256" {
			k, err := parsePEMKey(c.render(s.Key, nil))
			if err != nil {
				return err
			}
			pub, ok := k.(*rsa.PublicKey)
			if !ok {
				return errors.New("回调验签需要 RSA 公钥")
			}
			d := sha256.Sum256([]byte(text))
			if rsa.VerifyPKCS1v15(pub, crypto.SHA256, d[:], b) == nil {
				return nil
			}
			continue
		}
		want, err := c.digest(s, text)
		if err != nil {
			return err
		}
		if hmac.Equal(want, b) {
			return nil
		}
	}
	return errors.New("签名不正确")
}

// ---------- requests ----------

type payBuilt struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Form    map[string]string `json:"form,omitempty"`
	Body    string            `json:"body,omitempty"`
}

func (c *payCtx) build(q *PayRequest) (*payBuilt, error) {
	u, err := c.renderURL(q.URL)
	if err != nil {
		return nil, err
	}
	b := &payBuilt{Method: q.Method, Headers: map[string]string{}}
	query := map[string]string{}
	for k, v := range q.Query {
		if s := c.render(v, nil); s != "" {
			query[k] = s
		}
	}
	for k, v := range q.Headers {
		b.Headers[k] = c.render(v, nil)
	}
	if q.BasicAuth != nil {
		b.Headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(c.render(q.BasicAuth.Username, nil)+":"+c.render(q.BasicAuth.Password, nil)))
	}
	form := map[string]string{}
	var tree any
	fields, inBody := query, false
	if len(q.Body) > 0 {
		t, err := c.renderBody(map[string]any(q.Body))
		if err != nil {
			return nil, err
		}
		inBody = true
		if q.bodyForm() {
			for k, v := range t.(map[string]any) {
				if s := scalar(v); s != "" {
					form[k] = s
				}
			}
			fields = form
		} else {
			tree = t
			fields = map[string]string{}
			for k, v := range t.(map[string]any) {
				fields[k] = scalar(v)
			}
		}
	}
	encodeForm := func() string {
		v := url.Values{}
		for k, s := range form {
			v.Set(k, s)
		}
		return v.Encode()
	}
	raw := func() []byte {
		if tree != nil {
			return compactJSON(tree)
		}
		return []byte(encodeForm())
	}
	if q.Sign != nil {
		sig, err := c.sign(q.Sign, fields, tree, raw())
		if err != nil {
			return nil, err
		}
		sig = q.Sign.HeaderPrefix + sig
		switch {
		case q.Sign.Header != "":
			b.Headers[q.Sign.Header] = sig
		case tree != nil:
			tree.(map[string]any)[q.Sign.Field] = sig
		case inBody:
			form[q.Sign.Field] = sig
		default:
			query[q.Sign.Field] = sig
		}
	}
	if len(query) > 0 {
		v := url.Values{}
		for k, s := range query {
			v.Set(k, s)
		}
		u.RawQuery = v.Encode()
	}
	b.URL = u.String()
	if b.Method == "" {
		b.Method = map[bool]string{true: "POST", false: "GET"}[inBody || q.Type == "form"]
	}
	switch {
	case tree != nil:
		b.Body = string(raw())
		b.Headers["Content-Type"] = "application/json"
	case q.Type == "form":
		b.Form = form
	case inBody:
		b.Body = encodeForm()
		b.Headers["Content-Type"] = "application/x-www-form-urlencoded"
	}
	return b, nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// payDialControl refuses private, loopback and link-local targets after DNS resolution, so a
// payment file can't reach the panel, Ollama or cloud metadata services.
func payDialControl(_, address string, _ syscall.RawConn) error {
	if payInsecure {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || cgnat.Contains(ip) {
		return errors.New("支付网关解析到了内网地址，已拒绝连接")
	}
	return nil
}

var payHTTP = &http.Client{
	Timeout: 25 * time.Second,
	Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, Control: payDialControl}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// send performs a server-side call and returns the status and parsed JSON.
func (c *payCtx) send(ctx context.Context, q *PayRequest) (int, any, error) {
	b, err := c.build(q)
	if err != nil {
		return 0, nil, &payBuildErr{err}
	}
	req, err := http.NewRequestWithContext(ctx, b.Method, b.URL, strings.NewReader(b.Body))
	if err != nil {
		return 0, nil, &payBuildErr{errors.New("请求无法生成")}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OllamaDeck")
	for k, v := range b.Headers {
		req.Header.Set(k, v)
	}
	res, err := payHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // its text has the full URL, which may hold a key
			err = ue.Err
		}
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, payReplyMax))
	if err != nil {
		return res.StatusCode, nil, err
	}
	tree, err := decodeTree(raw)
	if err != nil {
		return res.StatusCode, nil, fmt.Errorf("网关返回 HTTP %d，内容不是 JSON", res.StatusCode)
	}
	return res.StatusCode, tree, nil
}

// payBuildErr: the request never left this server.
type payBuildErr struct{ error }

func decodeTree(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func jsonPath(v any, path string) (string, bool) {
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			e, ok := x[k]
			if !ok {
				return "", false
			}
			v = e
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return "", false
			}
			v = x[i]
		default:
			return "", false
		}
	}
	if v == nil {
		return "", false
	}
	return scalar(v), true
}

type payGet func(path string) (string, bool)

func treeGet(t any) payGet { return func(p string) (string, bool) { return jsonPath(t, p) } }

func (m *PayMatch) match(get payGet) bool {
	if m == nil {
		return false
	}
	v, ok := get(m.Path)
	return ok && slices.Contains(m.In, v)
}

type payOutcome struct {
	State      string // paid | failed | "" (no decision yet)
	Order      string
	Minor      int64
	Currency   string
	Ref        string
	Token      string
	TokenLabel string
	Error      string
}

func (c *payCtx) outcome(r *PayResult, get payGet) (payOutcome, error) {
	val := func(p string) string {
		if p == "" {
			return ""
		}
		s, _ := get(p)
		return s
	}
	o := payOutcome{Order: val(r.Order), Ref: val(r.Ref), Token: val(r.Token), TokenLabel: val(r.TokenLabel), Error: val(r.Error)}
	switch {
	case r.Paid.match(get):
		o.State = "paid"
		var err error
		if o.Minor, err = parseMinor(val(r.Amount), c.file.AmountUnit, currencyDecimals(c.currency())); err != nil {
			return o, err
		}
		if r.Currency != "" {
			if o.Currency = strings.ToUpper(val(r.Currency)); o.Currency == "" {
				return o, errors.New("缺少货币字段")
			}
		}
	case r.Failed.match(get):
		o.State = "failed"
	}
	return o, nil
}
