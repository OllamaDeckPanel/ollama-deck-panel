// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"encoding/json"
	"strings"
	"time"
)

type APIKey struct {
	ID             int64    `json:"id"`
	UserID         int64    `json:"user_id"`
	Username       string   `json:"username"`
	Name           string   `json:"name"`
	Prefix         string   `json:"prefix"`
	Scopes         []string `json:"scopes"`
	AllowedModels  []string `json:"allowed_models"`
	RPMLimit       int      `json:"rpm_limit"`
	MaxConcurrency int      `json:"max_concurrency"`
	ExpiresAt      *int64   `json:"expires_at"`
	RevokedAt      *int64   `json:"revoked_at"`
	LastUsedAt     *int64   `json:"last_used_at"`
	LastUsedIP     *string  `json:"last_used_ip"`
	CreatedAt      int64    `json:"created_at"`
	IPRules        []IPRule `json:"ip_rules"`
	SystemPrompt   string   `json:"system_prompt"`
	// from the owning user
	UserPrompt        string   `json:"user_system_prompt"`
	UserAllowedModels []string `json:"user_allowed_models"`
	UserGroupOrder    []int64  `json:"-"`
	UserModelOrder    []string `json:"-"`
	CanReveal         bool     `json:"can_reveal"`
}

const maxPresetPrompt = 16000

func cleanModels(in []string) []string {
	out := []string{}
	for _, m := range in {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// presetPrompt is what gets appended to calls made with this key: the user's preset, then the key's.
func (k *APIKey) presetPrompt() string {
	var parts []string
	for _, p := range []string{k.UserPrompt, k.SystemPrompt} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}

var validScopes = map[string]bool{"inference": true, "embed": true, "models:write": true}

const keyCols = `k.id,k.user_id,u.username,k.name,k.prefix,k.scopes,k.allowed_models,k.rpm_limit,k.max_concurrency,k.expires_at,k.revoked_at,k.last_used_at,k.last_used_ip,k.created_at,k.system_prompt,u.system_prompt,u.allowed_models,u.group_order,u.model_order,k.key_enc`

func scanKey(row interface{ Scan(...any) error }) (*APIKey, error) {
	var k APIKey
	var scopes, models, umodels, ugroups, uorder, keyEnc string
	err := row.Scan(&k.ID, &k.UserID, &k.Username, &k.Name, &k.Prefix, &scopes, &models, &k.RPMLimit, &k.MaxConcurrency,
		&k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.LastUsedIP, &k.CreatedAt, &k.SystemPrompt, &k.UserPrompt, &umodels, &ugroups, &uorder, &keyEnc)
	if err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(ugroups), &k.UserGroupOrder)
	json.Unmarshal([]byte(uorder), &k.UserModelOrder)
	k.CanReveal = keyEnc != ""
	k.UserAllowedModels = parseModelList(umodels)
	json.Unmarshal([]byte(scopes), &k.Scopes)
	json.Unmarshal([]byte(models), &k.AllowedModels)
	if k.Scopes == nil {
		k.Scopes = []string{}
	}
	if k.AllowedModels == nil {
		k.AllowedModels = []string{}
	}
	return &k, nil
}

func (a *App) listKeys(userID int64) ([]*APIKey, error) {
	q := `SELECT ` + keyCols + ` FROM api_keys k JOIN users u ON u.id=k.user_id`
	var args []any
	if userID > 0 {
		q += ` WHERE k.user_id=?`
		args = append(args, userID)
	}
	rows, err := a.db.Query(q+` ORDER BY k.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIKey
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	rules, _ := a.listRules("key")
	for _, k := range out {
		k.IPRules = []IPRule{}
		for _, r := range rules {
			if r.APIKeyID != nil && *r.APIKeyID == k.ID {
				k.IPRules = append(k.IPRules, r)
			}
		}
	}
	return out, nil
}

func (a *App) getKey(id int64) (*APIKey, error) {
	return scanKey(a.db.QueryRow(`SELECT `+keyCols+` FROM api_keys k JOIN users u ON u.id=k.user_id WHERE k.id=?`, id))
}

func (a *App) lookupKey(plain string) (*APIKey, error) {
	return scanKey(a.db.QueryRow(`SELECT `+keyCols+` FROM api_keys k JOIN users u ON u.id=k.user_id WHERE k.key_hash=? AND u.disabled=0`, sha256hex(plain)))
}

type KeyInput struct {
	Name           string   `json:"name"`
	Scopes         []string `json:"scopes"`
	AllowedModels  []string `json:"allowed_models"`
	RPMLimit       int      `json:"rpm_limit"`
	MaxConcurrency int      `json:"max_concurrency"`
	ExpiresAt      *int64   `json:"expires_at"`
	IPWhitelist    []string `json:"ip_whitelist"`  // CIDRs; empty = no per-key restriction
	IPEntry        string   `json:"ip_entry"`      // entry the whitelist applies to
	SystemPrompt   string   `json:"system_prompt"` // appended to every call made with this key
}

func (in *KeyInput) normalize(isAdmin bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return errf("名称不能为空")
	}
	var sc []string
	for _, s := range in.Scopes {
		if !validScopes[s] {
			return errf("未知权限: " + s)
		}
		if s == "models:write" && !isAdmin {
			return errf("只有管理员能授予模型管理权限")
		}
		sc = append(sc, s)
	}
	if len(sc) == 0 {
		sc = []string{"inference", "embed"}
	}
	in.Scopes = sc
	var models []string
	for _, m := range in.AllowedModels {
		if m = strings.TrimSpace(m); m != "" {
			models = append(models, m)
		}
	}
	in.AllowedModels = models
	in.SystemPrompt = strings.TrimSpace(in.SystemPrompt)
	if len(in.SystemPrompt) > maxPresetPrompt {
		return errf("附加提示词太长")
	}
	if in.RPMLimit < 0 || in.MaxConcurrency < 0 {
		return errf("限流值不能为负")
	}
	if in.IPEntry == "" {
		in.IPEntry = "all"
	}
	for i, c := range in.IPWhitelist {
		p, err := parseCIDR(c)
		if err != nil {
			return err
		}
		in.IPWhitelist[i] = p.String()
	}
	return nil
}

func jsonStr(v any) string {
	if v == nil {
		return "[]"
	}
	b, _ := json.Marshal(v)
	if string(b) == "null" {
		return "[]"
	}
	return string(b)
}

func (a *App) createKey(userID int64, in KeyInput) (*APIKey, string, error) {
	prefix := randString(8)
	plain := "odk_" + prefix + "_" + randString(40)
	tx, err := a.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	keyEnc, _ := a.encrypt(plain) // lets the owner view the key again after TOTP verification
	id, err := tx.Insert(`INSERT INTO api_keys(user_id,name,prefix,key_hash,scopes,allowed_models,rpm_limit,max_concurrency,expires_at,created_at,system_prompt,key_enc) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		userID, in.Name, prefix, sha256hex(plain), jsonStr(in.Scopes), jsonStr(in.AllowedModels), in.RPMLimit, in.MaxConcurrency, in.ExpiresAt, time.Now().Unix(), in.SystemPrompt, keyEnc)
	if err != nil {
		return nil, "", err
	}
	if err := replaceKeyRules(tx, id, in.IPWhitelist, in.IPEntry); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	a.acl.invalidate()
	k, err := a.getKey(id)
	return k, plain, err
}

func replaceKeyRules(tx *Tx, keyID int64, cidrs []string, entry string) error {
	if _, err := tx.Exec(`DELETE FROM ip_rules WHERE scope='key' AND api_key_id=?`, keyID); err != nil {
		return err
	}
	for _, c := range cidrs {
		r := IPRule{CIDR: c, Action: "allow", Entry: entry}
		if err := validateRule(&r); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO ip_rules(scope,api_key_id,cidr,action,entry,note,created_at) VALUES('key',?,?,?,?,'',?)`,
			keyID, r.CIDR, r.Action, r.Entry, time.Now().Unix()); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) updateKey(id int64, in KeyInput) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE api_keys SET name=?,scopes=?,allowed_models=?,rpm_limit=?,max_concurrency=?,expires_at=?,system_prompt=? WHERE id=?`,
		in.Name, jsonStr(in.Scopes), jsonStr(in.AllowedModels), in.RPMLimit, in.MaxConcurrency, in.ExpiresAt, in.SystemPrompt, id)
	if err != nil {
		return err
	}
	if err := replaceKeyRules(tx, id, in.IPWhitelist, in.IPEntry); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.acl.invalidate()
	return nil
}

// modelAllowed matches "qwen2.5" against "qwen2.5:latest" and vice versa.
func modelAllowed(allowed []string, model string) bool {
	if len(allowed) == 0 {
		return true
	}
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if !strings.Contains(s, ":") {
			s += ":latest"
		}
		return s
	}
	m := norm(model)
	for _, a := range allowed {
		if norm(a) == m {
			return true
		}
	}
	return false
}

type apiError struct{ msg string }

func (e apiError) Error() string { return e.msg }
func errf(s string) error        { return apiError{s} }
