// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Outgoing mail over SMTP (verification and password reset). Port 465 uses TLS from the start,
// other ports upgrade with STARTTLS when the server offers it.

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

func (a *App) sendMail(to, subject, body string) error {
	c := a.portal().SMTP
	if c.Host == "" || c.From == "" {
		return errors.New("邮件服务未配置")
	}
	from, err := mail.ParseAddress(c.From)
	if err != nil {
		return fmt.Errorf("发件人格式错误: %w", err)
	}
	if strings.ContainsAny(to, "\r\n") {
		return errors.New("bad recipient")
	}
	pass, _ := a.decrypt(c.PassEnc)
	port := c.Port
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if port == 465 {
		conn, err = tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: c.Host})
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if port != 465 {
		if ok, _ := cl.Extension("STARTTLS"); ok {
			if err := cl.StartTLS(&tls.Config{ServerName: c.Host}); err != nil {
				return err
			}
		}
	}
	if c.User != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.User, pass, c.Host)); err != nil {
			return err
		}
	}
	if err := cl.Mail(from.Address); err != nil {
		return err
	}
	if err := cl.Rcpt(to); err != nil {
		return err
	}
	wc, err := cl.Data()
	if err != nil {
		return err
	}
	msg := buildMail(from.String(), to, subject, body)
	if _, err := wc.Write([]byte(msg)); err != nil {
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return cl.Quit()
}

func buildMail(from, to, subject, body string) string {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + mime.BEncoding.Encode("UTF-8", subject) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + randString(24) + "@ollamadeck>\r\n")
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	enc := base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(body, "\n", "\r\n")))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.String()
}

// mail templates: subject and body, %[1]s = brand name, %[2]s = link
var mailTemplates = map[string]map[string][2]string{
	"verify": {
		"ja":    {"【%[1]s】メールアドレスの確認", "%[1]s にご登録いただきありがとうございます。\n\n下のリンクを開いてメールアドレスを確認してください（48 時間有効）。\n\n%[2]s\n\nお心当たりがない場合は、このメールを破棄してください。\n"},
		"en":    {"[%[1]s] Confirm your email address", "Thanks for signing up for %[1]s.\n\nOpen the link below to confirm your email address (valid for 48 hours).\n\n%[2]s\n\nIf you did not sign up, you can ignore this email.\n"},
		"zh-CN": {"【%[1]s】请验证你的邮箱", "感谢注册 %[1]s。\n\n请打开下面的链接验证邮箱（48 小时内有效）。\n\n%[2]s\n\n如果不是你本人操作，请忽略这封邮件。\n"},
		"zh-TW": {"【%[1]s】請驗證你的電子郵件", "感謝註冊 %[1]s。\n\n請開啟下方連結驗證電子郵件（48 小時內有效）。\n\n%[2]s\n\n如果不是你本人操作，請忽略這封郵件。\n"},
		"ko":    {"[%[1]s] 이메일 주소를 확인해 주세요", "%[1]s에 가입해 주셔서 감사합니다.\n\n아래 링크를 열어 이메일 주소를 확인해 주세요 (48시간 유효).\n\n%[2]s\n\n본인이 가입하지 않았다면 이 메일을 무시하셔도 됩니다.\n"},
	},
	"reset": {
		"ja":    {"【%[1]s】パスワードの再設定", "パスワード再設定のリクエストを受け付けました。\n\n下のリンクから新しいパスワードを設定してください（1 時間有効）。\n\n%[2]s\n\nお心当たりがない場合は、このメールを破棄してください。パスワードは変更されません。\n"},
		"en":    {"[%[1]s] Reset your password", "We received a request to reset your password.\n\nOpen the link below to choose a new password (valid for 1 hour).\n\n%[2]s\n\nIf you did not ask for this, ignore this email; your password stays the same.\n"},
		"zh-CN": {"【%[1]s】重置密码", "我们收到了重置密码的请求。\n\n请打开下面的链接设置新密码（1 小时内有效）。\n\n%[2]s\n\n如果不是你本人操作，请忽略这封邮件，密码不会改变。\n"},
		"zh-TW": {"【%[1]s】重設密碼", "我們收到了重設密碼的請求。\n\n請開啟下方連結設定新密碼（1 小時內有效）。\n\n%[2]s\n\n如果不是你本人操作，請忽略這封郵件，密碼不會變更。\n"},
		"ko":    {"[%[1]s] 비밀번호 재설정", "비밀번호 재설정 요청을 받았습니다.\n\n아래 링크에서 새 비밀번호를 설정해 주세요 (1시간 유효).\n\n%[2]s\n\n본인이 요청하지 않았다면 이 메일을 무시하세요. 비밀번호는 바뀌지 않습니다.\n"},
	},
}

func (a *App) sendTemplateMail(to, locale, kind, link string) error {
	t, ok := mailTemplates[kind][locale]
	if !ok {
		t = mailTemplates[kind]["en"]
	}
	name := a.brand().Name
	return a.sendMail(to, fmt.Sprintf(t[0], name), fmt.Sprintf(t[1], name, link))
}
