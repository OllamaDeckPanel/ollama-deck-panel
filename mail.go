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
	"auto_soon": {
		"ja":    {"【%[1]s】まもなく自動購入が行われます", "クレジットの有効期限が近づいています。期限の約 1 時間前に、保存済みのお支払い方法で次の内容を自動購入します。\n\n%[2]s\n\n不要な場合は、それまでに上のページで自動購入をオフにしてください。\n"},
		"en":    {"[%[1]s] Automatic purchase coming up", "Your credits expire soon. About one hour before that, we will buy the following with your saved payment method.\n\n%[2]s\n\nIf you do not want this, turn automatic purchase off on the page above before then.\n"},
		"zh-CN": {"【%[1]s】即将自动购买", "你的额度快到期了。到期前约 1 小时，我们会用你保存的支付方式自动购买以下内容。\n\n%[2]s\n\n如果不需要，请在此之前到上面的页面关闭自动购买。\n"},
		"zh-TW": {"【%[1]s】即將自動購買", "你的額度快到期了。到期前約 1 小時，我們會用你儲存的付款方式自動購買以下內容。\n\n%[2]s\n\n如果不需要，請在此之前到上面的頁面關閉自動購買。\n"},
		"ko":    {"[%[1]s] 곧 자동 구매가 진행됩니다", "크레딧 만료가 가까워졌습니다. 만료 약 1시간 전에 저장된 결제 수단으로 다음을 자동 구매합니다.\n\n%[2]s\n\n원하지 않으시면 그 전에 위 페이지에서 자동 구매를 꺼 주세요.\n"},
	},
	"auto_paid": {
		"ja":    {"【%[1]s】自動購入が完了しました", "保存済みのお支払い方法で次の内容を購入し、クレジットを追加しました。\n\n%[2]s\n\n自動購入は上のページでいつでもオフにできます。\n"},
		"en":    {"[%[1]s] Automatic purchase completed", "We bought the following with your saved payment method and added the credits to your account.\n\n%[2]s\n\nYou can turn automatic purchase off on the page above at any time.\n"},
		"zh-CN": {"【%[1]s】自动购买成功", "已用你保存的支付方式购买以下内容，额度已到账。\n\n%[2]s\n\n你可以随时在上面的页面关闭自动购买。\n"},
		"zh-TW": {"【%[1]s】自動購買成功", "已用你儲存的付款方式購買以下內容，額度已入帳。\n\n%[2]s\n\n你可以隨時在上面的頁面關閉自動購買。\n"},
		"ko":    {"[%[1]s] 자동 구매 완료", "저장된 결제 수단으로 다음을 구매하고 크레딧을 추가했습니다.\n\n%[2]s\n\n위 페이지에서 언제든지 자동 구매를 끌 수 있습니다.\n"},
	},
	"auto_failed": {
		"ja":    {"【%[1]s】自動購入に失敗しました", "次の自動購入の決済ができませんでした。後ほど再試行します。お急ぎの場合は、下のページから購入してください。\n\n%[2]s\n"},
		"en":    {"[%[1]s] Automatic purchase failed", "The payment for the following automatic purchase did not go through. We will try again later. If it is urgent, please buy on the page below.\n\n%[2]s\n"},
		"zh-CN": {"【%[1]s】自动购买失败", "以下自动购买扣款没有成功，我们稍后会再试。如果着急，请到下面的页面手动购买。\n\n%[2]s\n"},
		"zh-TW": {"【%[1]s】自動購買失敗", "以下自動購買扣款沒有成功，我們稍後會再試。如果著急，請到下面的頁面手動購買。\n\n%[2]s\n"},
		"ko":    {"[%[1]s] 자동 구매 실패", "다음 자동 구매의 결제가 완료되지 않았습니다. 나중에 다시 시도합니다. 급하시면 아래 페이지에서 직접 구매해 주세요.\n\n%[2]s\n"},
	},
	"auto_paused": {
		"ja":    {"【%[1]s】自動購入を一時停止しました", "自動購入を一時停止しました。今後は自動で請求されません。理由の確認と再開は下のページで行えます。\n\n%[2]s\n"},
		"en":    {"[%[1]s] Automatic purchase paused", "Automatic purchase is paused and will not charge you. See the reason and turn it back on at the page below.\n\n%[2]s\n"},
		"zh-CN": {"【%[1]s】自动购买已暂停", "自动购买已暂停，不会再自动扣款。请到下面的页面查看原因，需要时重新开启。\n\n%[2]s\n"},
		"zh-TW": {"【%[1]s】自動購買已暫停", "自動購買已暫停，不會再自動扣款。請到下面的頁面查看原因，需要時重新開啟。\n\n%[2]s\n"},
		"ko":    {"[%[1]s] 자동 구매 일시 중지", "자동 구매가 일시 중지되어 더 이상 자동으로 결제되지 않습니다. 아래 페이지에서 이유를 확인하고 다시 켤 수 있습니다.\n\n%[2]s\n"},
	},
	"auto_cap": {
		"ja":    {"【%[1]s】自動購入が今月の上限に達しました", "次の自動購入は、設定した今月の上限を超えるため行いませんでした。上限の変更や購入は下のページで行えます。\n\n%[2]s\n"},
		"en":    {"[%[1]s] Automatic purchase reached this month's cap", "We did not make the following automatic purchase because it would exceed the monthly cap you set. Change the cap or buy on the page below.\n\n%[2]s\n"},
		"zh-CN": {"【%[1]s】自动购买已达到本月上限", "以下自动购买会超过你设置的每月上限，所以没有扣款。可以到下面的页面修改上限或手动购买。\n\n%[2]s\n"},
		"zh-TW": {"【%[1]s】自動購買已達到本月上限", "以下自動購買會超過你設定的每月上限，所以沒有扣款。可以到下面的頁面修改上限或手動購買。\n\n%[2]s\n"},
		"ko":    {"[%[1]s] 자동 구매가 이번 달 한도에 도달했습니다", "다음 자동 구매는 설정한 월 한도를 초과하므로 결제하지 않았습니다. 아래 페이지에서 한도를 바꾸거나 직접 구매해 주세요.\n\n%[2]s\n"},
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
