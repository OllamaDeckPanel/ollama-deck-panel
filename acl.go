// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	EntryTunnel = "tunnel"
	EntryLAN    = "lan"
)

type IPRule struct {
	ID       int64  `json:"id"`
	Scope    string `json:"scope"`
	APIKeyID *int64 `json:"api_key_id,omitempty"`
	CIDR     string `json:"cidr"`
	Action   string `json:"action"`
	Entry    string `json:"entry"`
	Note     string `json:"note"`
	Created  int64  `json:"created_at"`
	prefix   netip.Prefix
}

// parseCIDR accepts "1.2.3.4", "1.2.3.0/24", "2001:db8::/32".
func parseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, errors.New("CIDR 不能为空")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return p, errors.New("CIDR 格式错误: " + s)
		}
		return p.Masked(), nil
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, errors.New("IP 格式错误: " + s)
	}
	ip = ip.Unmap()
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

func parseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return ip, false
	}
	return ip.Unmap(), true
}

var LANPresets = []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7"}

// ACLCache caches IP rules in memory; invalidate() after any change.
type ACLCache struct {
	app     *App
	mu      sync.RWMutex
	loaded  bool
	global  []IPRule
	perKey  map[int64][]IPRule
	keyless []netip.Prefix
}

func (c *ACLCache) invalidate() {
	c.mu.Lock()
	c.loaded = false
	c.mu.Unlock()
}

func (c *ACLCache) load() {
	c.mu.RLock()
	ok := c.loaded
	c.mu.RUnlock()
	if ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded {
		return
	}
	rules, _ := c.app.listRules("")
	c.global = nil
	c.perKey = map[int64][]IPRule{}
	for _, r := range rules {
		if r.Scope == "global" {
			c.global = append(c.global, r)
		} else if r.APIKeyID != nil {
			c.perKey[*r.APIKeyID] = append(c.perKey[*r.APIKeyID], r)
		}
	}
	var cidrs []string
	c.app.getSettingJSON("lan_keyless_cidrs", &cidrs)
	c.keyless = nil
	for _, s := range cidrs {
		if p, err := parseCIDR(s); err == nil {
			c.keyless = append(c.keyless, p)
		}
	}
	c.loaded = true
}

// evalRules: deny wins; if any allow rule applies to this entry, IP must match one.
func evalRules(rules []IPRule, ip netip.Addr, entry string) (bool, string) {
	hasAllow := false
	allowed := false
	for _, r := range rules {
		if r.Entry != "all" && r.Entry != entry {
			continue
		}
		match := r.prefix.Contains(ip)
		if r.Action == "deny" && match {
			return false, "IP 命中拒绝规则 " + r.CIDR
		}
		if r.Action == "allow" {
			hasAllow = true
			if match {
				allowed = true
			}
		}
	}
	if hasAllow && !allowed {
		return false, "IP 不在白名单内"
	}
	return true, ""
}

func (c *ACLCache) checkGlobal(ip netip.Addr, entry string) (bool, string) {
	c.load()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return evalRules(c.global, ip, entry)
}

func (c *ACLCache) checkKey(keyID int64, ip netip.Addr, entry string) (bool, string) {
	c.load()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return evalRules(c.perKey[keyID], ip, entry)
}

func (c *ACLCache) keylessAllowed(ip netip.Addr) bool {
	c.load()
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, p := range c.keyless {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (a *App) listRules(scope string) ([]IPRule, error) {
	q := `SELECT id,scope,api_key_id,cidr,action,entry,note,created_at FROM ip_rules`
	var args []any
	if scope != "" {
		q += ` WHERE scope=?`
		args = append(args, scope)
	}
	rows, err := a.db.Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IPRule
	for rows.Next() {
		var r IPRule
		if err := rows.Scan(&r.ID, &r.Scope, &r.APIKeyID, &r.CIDR, &r.Action, &r.Entry, &r.Note, &r.Created); err != nil {
			return nil, err
		}
		p, err := parseCIDR(r.CIDR)
		if err != nil {
			continue
		}
		r.prefix = p
		out = append(out, r)
	}
	return out, nil
}

func validateRule(r *IPRule) error {
	p, err := parseCIDR(r.CIDR)
	if err != nil {
		return err
	}
	r.CIDR = p.String()
	if r.Action != "allow" && r.Action != "deny" {
		return errors.New("action 只能是 allow 或 deny")
	}
	if r.Entry == "" {
		r.Entry = "all"
	}
	if r.Entry != "all" && r.Entry != EntryTunnel && r.Entry != EntryLAN {
		return errors.New("entry 只能是 all / tunnel / lan")
	}
	return nil
}

// ---------- rate limiting ----------

type bucket struct {
	tokens float64
	last   time.Time
	inUse  int
}

type Limiter struct {
	mu sync.Mutex
	m  map[int64]*bucket
}

func NewLimiter() *Limiter { return &Limiter{m: map[int64]*bucket{}} }

// acquire returns a release func, or an error message when limited.
func (l *Limiter) acquire(keyID int64, rpm, maxConc int) (func(), string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.m[keyID]
	now := time.Now()
	if b == nil {
		b = &bucket{tokens: float64(rpm), last: now}
		l.m[keyID] = b
	}
	if rpm > 0 {
		b.tokens += now.Sub(b.last).Minutes() * float64(rpm)
		if b.tokens > float64(rpm) {
			b.tokens = float64(rpm)
		}
		b.last = now
		if b.tokens < 1 {
			return nil, "超过每分钟请求数限制"
		}
	}
	if maxConc > 0 && b.inUse >= maxConc {
		return nil, "超过最大并发数限制"
	}
	if rpm > 0 {
		b.tokens--
	}
	b.inUse++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			b.inUse--
			l.mu.Unlock()
		})
	}, ""
}

// keyAllowsEntry reports whether the key has an allow rule covering this entry (strict whitelist mode).
func (c *ACLCache) keyAllowsEntry(id int64, entry string) bool {
	c.load()
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, r := range c.perKey[id] {
		if r.Action == "allow" && (r.Entry == "all" || r.Entry == entry) {
			return true
		}
	}
	return false
}
