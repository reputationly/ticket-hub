package sender

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	htmlstd "html"
	"html/template"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
)

type TLSConfig = *tls.Config
type SMTP struct{ TLSConfig *tls.Config }

// 默认邮件 HTML：用 <br> 做换行（不依赖 white-space:pre-wrap，部分邮件客户端会丢掉该 CSS）。
const defaultHTML = "<h3>{{.Title}}</h3><div>{{.ContentHTML}}</div>"

// DefaultCC 邮件渠道未填「抄送邮箱」时的默认抄送地址。
type smtpTemplateData struct {
	model.Delivery
	// ContentHTML 是 Content 转义后把换行变成 <br> 的版本，给默认 HTML 模板用。
	ContentHTML template.HTML
}

// htmlLines 把纯文本内容转成 HTML：先转义，再把换行替换成 <br>。
// 不再依赖 white-space:pre-wrap（部分邮件客户端不支持，会把整封邮件挤成一行）。
func htmlLines(s string) template.HTML {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return template.HTML(strings.ReplaceAll(htmlstd.EscapeString(s), "\n", "<br>\n"))
}

const DefaultCC = "ops@example.com"

// messageID 生成唯一 Message-ID；网易、QQ 等收件侧对缺少 Date/Message-ID 的
// 邮件更容易判为垃圾邮件，取随机失败时退化为纳秒时间戳。
func messageID(domain string) string {
	var b [12]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "<" + strconv.FormatInt(time.Now().UnixNano(), 10) + "@" + domain + ">"
	}
	return "<" + hex.EncodeToString(b[:]) + "@" + domain + ">"
}

// addressDomain 取发件地址的域名部分，用于拼 Message-ID；缺失时用 localhost。
func addressDomain(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 && i < len(addr)-1 {
		return addr[i+1:]
	}
	return "localhost"
}

// loginAuth 实现 AUTH LOGIN（base64 分两轮送用户名和口令）。网易 163/126/yeah、
// Exchange/Outlook、sendcloud 等只宣告 LOGIN 的服务端不支持 AUTH PLAIN。
type loginAuth struct{ user, pass string }

func (a loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) { return "LOGIN", nil, nil }

func (a loginAuth) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	// 服务端质询文案大小写和本地化不一致，按关键字匹配而不是全等。
	p := strings.ToLower(string(prompt))
	switch {
	case strings.Contains(p, "user"), strings.HasPrefix(p, "dn"):
		return []byte(a.user), nil
	case strings.Contains(p, "pass"):
		return []byte(a.pass), nil
	}
	return nil, errors.New("未知的 SMTP 认证质询")
}

// resolveTLS 决定传输加密方式：显式配置优先，留空时 465 走隐式 SSL，其余按 STARTTLS。
func resolveTLS(mode, port string) string {
	switch mode = strings.ToLower(strings.TrimSpace(mode)); mode {
	case "ssl", "starttls", "none":
		return mode
	}
	if strings.TrimSpace(port) == "465" {
		return "ssl"
	}
	return "starttls"
}

// authenticate 按配置选择认证方式；auto 时看服务端宣告的机制，避免只支持 LOGIN 的
// 服务器在 AUTH PLAIN 上失败。
func authenticate(client *smtp.Client, host, user, pass, mode string) error {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plain":
		return client.Auth(smtp.PlainAuth("", user, pass, host))
	case "login":
		return client.Auth(loginAuth{user, pass})
	}
	if ok, mechs := client.Extension("AUTH"); ok {
		advertised := strings.ToUpper(mechs)
		if !strings.Contains(advertised, "PLAIN") && strings.Contains(advertised, "LOGIN") {
			return client.Auth(loginAuth{user, pass})
		}
	}
	return client.Auth(smtp.PlainAuth("", user, pass, host))
}

// parseCC 解析抄送地址：支持英文/中文逗号或分号分隔，留空时用 DefaultCC；
// 与收件人相同的地址自动跳过，避免重复投递。
func parseCC(raw string, tos []*mail.Address) ([]*mail.Address, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultCC
	}
	raw = strings.NewReplacer("；", ",", ";", ",").Replace(raw)
	list, e := mail.ParseAddressList(raw)
	if e != nil {
		return nil, errors.New("抄送地址格式错误")
	}
	out := make([]*mail.Address, 0, len(list))
	seen := map[string]bool{}
	for _, t := range tos {
		seen[strings.ToLower(t.Address)] = true
	}
	for _, a := range list {
		key := strings.ToLower(a.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
	}
	return out, nil
}

func (s *SMTP) Send(ctx context.Context, ch model.Channel, d model.Delivery, _ uint) error {
	user := Text(ch.Config, "username")
	fromRaw := Text(ch.Config, "from")
	if strings.TrimSpace(fromRaw) == "" {
		// 与常见实现一致：未单独配置发件人时用登录账户，网易要求两者同址。
		fromRaw = user
	}
	authMode := strings.ToLower(strings.TrimSpace(Text(ch.Config, "auth")))
	switch authMode {
	case "", "auto", "plain", "login":
	default:
		return errors.New("SMTP 认证模式错误")
	}
	from, e := mail.ParseAddress(fromRaw)
	if e != nil {
		return errors.New("发件人格式错误")
	}
	// 聚合邮件有多个主送（To）地址，用逗号分隔的地址列表。
	tos, e := mail.ParseAddressList(d.Email)
	if e != nil || len(tos) == 0 {
		return errors.New("收件人格式错误")
	}
	cc, e := parseCC(Text(ch.Config, "cc"), tos)
	if e != nil {
		return e
	}
	if d.Test {
		// 手动测试只发本人，不抄送 ops@example.com
		cc = nil
	}
	html := Text(ch.Config, "html_template")
	if html == "" {
		html = defaultHTML
	}
	tpl, e := template.New("邮件").Funcs(template.FuncMap{"br": htmlLines}).Option("missingkey=error").Parse(html)
	if e != nil {
		return errors.New("邮件模板错误")
	}
	var body bytes.Buffer
	if e = tpl.Execute(&body, smtpTemplateData{Delivery: d, ContentHTML: htmlLines(d.Content)}); e != nil {
		return errors.New("邮件模板渲染失败")
	}
	host := Text(ch.Config, "host")
	addr := net.JoinHostPort(host, Text(ch.Config, "port"))
	tc := s.TLSConfig
	if tc == nil {
		tc = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	} else {
		tc = tc.Clone()
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, e := dialer.DialContext(ctx, "tcp", addr)
	if e != nil {
		return errors.New("SMTP 连接失败")
	}
	defer conn.Close()
	deadline := time.Now().Add(15 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	tlsMode := resolveTLS(Text(ch.Config, "tls"), Text(ch.Config, "port"))
	if tlsMode == "ssl" {
		secure := tls.Client(conn, tc)
		if e = secure.HandshakeContext(ctx); e != nil {
			return errors.New("SMTP TLS 握手失败")
		}
		conn = secure
	}
	client, e := smtp.NewClient(conn, host)
	if e != nil {
		return errors.New("SMTP 握手失败")
	}
	defer client.Close()
	if tlsMode == "starttls" {
		if e = client.StartTLS(tc); e != nil {
			return errors.New("SMTP STARTTLS 失败")
		}
	}
	if user != "" {
		if e = authenticate(client, host, user, Text(ch.Config, "password"), authMode); e != nil {
			return errors.New("SMTP 认证失败")
		}
	}
	if e = client.Mail(from.Address); e != nil {
		return errors.New("SMTP 发件人被拒绝")
	}
	for _, t := range tos {
		if e = client.Rcpt(t.Address); e != nil {
			return errors.New("SMTP 收件人被拒绝")
		}
	}
	for _, c := range cc {
		if e = client.Rcpt(c.Address); e != nil {
			return errors.New("SMTP 抄送人被拒绝")
		}
	}
	w, e := client.Data()
	if e != nil {
		return errors.New("SMTP DATA 失败")
	}
	ccHeader := ""
	if len(cc) > 0 {
		parts := make([]string, 0, len(cc))
		for _, c := range cc {
			parts = append(parts, c.String())
		}
		ccHeader = "Cc: " + strings.Join(parts, ", ") + "\r\n"
	}
	toHeader := make([]string, 0, len(tos))
	for _, t := range tos {
		toHeader = append(toHeader, t.String())
	}
	message := "From: " + from.String() + "\r\nTo: " + strings.Join(toHeader, ", ") + "\r\n" + ccHeader + "Subject: " + mime.QEncoding.Encode("UTF-8", strings.ReplaceAll(strings.ReplaceAll(d.Title, "\r", ""), "\n", "")) + "\r\nDate: " + time.Now().Format(time.RFC1123Z) + "\r\nMessage-ID: " + messageID(addressDomain(from.Address)) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	encoded := base64.StdEncoding.EncodeToString(body.Bytes())
	for len(encoded) > 76 {
		message += encoded[:76] + "\r\n"
		encoded = encoded[76:]
	}
	message += encoded + "\r\n"
	if _, e = w.Write([]byte(message)); e != nil {
		return errors.New("SMTP 写入失败")
	}
	if e = w.Close(); e != nil {
		return errors.New("SMTP 投递失败")
	}
	if e = client.Quit(); e != nil {
		return errors.New("SMTP 退出失败")
	}
	return nil
}
