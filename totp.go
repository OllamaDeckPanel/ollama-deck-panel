// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Google Authenticator (TOTP, RFC 6238): 30 s steps, 6 digits, SHA-1.
// Required to create API keys and, for a short window after verification, to view or change them.

const totpFreshFor = 10 * time.Minute

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func newTOTPSecret() string {
	b := make([]byte, 20)
	rand.Read(b)
	return b32.EncodeToString(b)
}

func totpCode(secret string, counter int64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := (binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff) % 1000000
	return fmt.Sprintf("%06d", v), nil
}

// totpCheck returns the matching counter (±1 step for clock drift), refusing counters <= last (replay).
func totpCheck(secret, code string, last int64) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0, false
	}
	now := time.Now().Unix() / 30
	for _, c := range []int64{now - 1, now, now + 1} {
		if c <= last {
			continue
		}
		want, err := totpCode(secret, c)
		if err == nil && hmac.Equal([]byte(want), []byte(code)) {
			return c, true
		}
	}
	return 0, false
}

type totpState struct {
	enabled bool
	secret  string
	last    int64
}

func (a *App) totpState(uid int64) totpState {
	var st totpState
	var enc string
	a.db.QueryRow(`SELECT totp_enabled,totp_secret_enc,totp_last FROM users WHERE id=?`, uid).Scan(&st.enabled, &enc, &st.last)
	if enc != "" {
		st.secret, _ = a.decrypt(enc)
	}
	return st
}

var errTOTPNeedSetup = errors.New("请先绑定谷歌验证器（Google Authenticator）")
var errTOTPBad = errors.New("验证码不正确或已用过，请输入谷歌验证器里最新的 6 位数字")
var errTOTPLimited = errors.New("验证码错误次数过多，请稍后再试")

// totpCode gives the UI a stable error code so it can show the message in the user's language.
func totpErrCode(err error) string {
	switch err {
	case errTOTPNeedSetup:
		return "totp_setup"
	case errTOTPBad:
		return "totp_bad"
	case errTOTPLimited:
		return "rate_limited"
	}
	return ""
}

func totpErrStatus(err error) int {
	switch err {
	case errTOTPNeedSetup:
		return 428
	case errTOTPLimited:
		return 429
	}
	return 400
}

// verifyTOTP checks a code for the user and, on success, marks the current session as verified.
func (a *App) verifyTOTP(r *http.Request, u *User, code string) error {
	st := a.totpState(u.ID)
	if !st.enabled || st.secret == "" {
		return errTOTPNeedSetup
	}
	fk := totpFailKey(u.ID)
	if a.attemptsBlocked(fk) {
		return errTOTPLimited
	}
	c, ok := totpCheck(st.secret, code, st.last)
	replay := false
	if !ok && a.totpFresh(r) {
		// same session just verified with this code (e.g. unlock page, then create key): allow it again
		c, ok = totpCheck(st.secret, code, 0)
		replay = ok
	}
	if !ok {
		a.recordFail(fk, maxFailsTOTP)
		return errTOTPBad
	}
	if !replay {
		// one code opens one session, also when two requests arrive together
		res, err := a.db.Exec(`UPDATE users SET totp_last=? WHERE id=? AND totp_last<?`, c, u.ID, c)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errTOTPBad
		}
	}
	a.clearFails(fk)
	a.markSessionTOTP(r)
	return nil
}

func (a *App) markSessionTOTP(r *http.Request) {
	if ck, err := r.Cookie(sessionCookie); err == nil {
		a.db.Exec(`UPDATE sessions SET totp_at=? WHERE token_hash=?`, time.Now().Unix(), sha256hex(ck.Value))
	}
}

// totpFresh reports whether this session passed TOTP within the last few minutes.
func (a *App) totpFresh(r *http.Request) bool {
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	var at int64
	a.db.QueryRow(`SELECT totp_at FROM sessions WHERE token_hash=?`, sha256hex(ck.Value)).Scan(&at)
	return at > 0 && time.Since(time.Unix(at, 0)) < totpFreshFor
}

// requireTOTP writes 428 with a hint for the UI when the session is not verified.
func (a *App) requireTOTP(w http.ResponseWriter, r *http.Request) bool {
	if a.totpFresh(r) {
		return true
	}
	st := a.totpState(currentUser(r).ID)
	writeJSON(w, 428, map[string]any{"error": "需要谷歌验证器验证", "code": "totp_needed", "need_totp": true, "totp_enabled": st.enabled})
	return false
}

func (a *App) hTOTPStatus(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	st := a.totpState(u.ID)
	writeJSON(w, 200, map[string]any{"enabled": st.enabled, "fresh": a.totpFresh(r)})
}

func (a *App) hTOTPSetup(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	st := a.totpState(u.ID)
	if st.enabled {
		writeErr(w, 400, "已经绑定过谷歌验证器。手机丢失请联系管理员重置")
		return
	}
	secret := newTOTPSecret()
	enc, _ := a.encrypt(secret)
	a.db.Exec(`UPDATE users SET totp_secret_enc=?, totp_enabled=0, totp_last=0 WHERE id=?`, enc, u.ID)
	issuer := "OllamaDeck"
	uri := "otpauth://totp/" + url.PathEscape(issuer+":"+u.Username) + "?secret=" + secret + "&issuer=" + url.QueryEscape(issuer) + "&algorithm=SHA1&digits=6&period=30"
	writeJSON(w, 200, map[string]any{"secret": secret, "uri": uri})
}

func (a *App) hTOTPEnable(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Code string `json:"code"`
	}
	readJSON(r, &in)
	st := a.totpState(u.ID)
	if st.enabled {
		writeErr(w, 400, "已经绑定")
		return
	}
	if st.secret == "" {
		writeErr(w, 400, "请先生成二维码")
		return
	}
	if a.attemptsBlocked(totpFailKey(u.ID)) {
		writeCode(w, 429, "rate_limited", errTOTPLimited.Error())
		return
	}
	c, ok := totpCheck(st.secret, in.Code, 0)
	if !ok {
		a.recordFail(totpFailKey(u.ID), maxFailsTOTP)
		writeCode(w, 400, "totp_bad_setup", "验证码不正确，请确认手机时间准确，并输入最新的 6 位数字")
		return
	}
	a.db.Exec(`UPDATE users SET totp_enabled=1, totp_last=? WHERE id=?`, c, u.ID)
	a.clearFails(totpFailKey(u.ID))
	a.markSessionTOTP(r)
	a.audit(u, panelIP(r), "totp_enable", u.Username, nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) hTOTPVerify(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var in struct {
		Code string `json:"code"`
	}
	readJSON(r, &in)
	if err := a.verifyTOTP(r, u, in.Code); err != nil {
		writeCode(w, totpErrStatus(err), totpErrCode(err), err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "valid_seconds": int(totpFreshFor.Seconds())})
}
