package sender

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
)

type fakeOpts struct {
	mode   string // none / ssl / starttls
	mechs  string // 服务端宣告的 AUTH 机制，如 "PLAIN LOGIN"、"LOGIN"
	reject bool
}

type fakeServer struct {
	addr     string
	tls      *tls.Config
	messages <-chan string
	used     <-chan string   // 实际用到的认证机制
	rcpts    <-chan []string // 每封消息的 RCPT 收件人（含抄送）
}

func startFakeSMTP(t *testing.T, o fakeOpts) fakeServer {
	t.Helper()
	certServer := httptest.NewTLSServer(nil)
	cert := certServer.TLS.Certificates[0]
	certServer.Close()
	parsed, e := x509.ParseCertificate(cert.Certificate[0])
	if e != nil {
		t.Fatal(e)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	clientTLS := &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = listener.Close() })
	messages := make(chan string, 1)
	used := make(chan string, 1)
	rcptCh := make(chan []string, 1)
	mark := func(mech string) {
		select {
		case used <- mech:
		default:
		}
	}
	go func() {
		conn, e := listener.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if o.mode == "ssl" {
			conn = tls.Server(conn, serverTLS)
		}
		reader := bufio.NewReader(conn)
		var rcpts []string
		_, _ = fmt.Fprint(conn, "220 local SMTP\r\n")
		for {
			line, e := reader.ReadString('\n')
			if e != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "EHLO"):
				if o.mode == "starttls" {
					_, _ = fmt.Fprintf(conn, "250-local\r\n250-STARTTLS\r\n250 AUTH %s\r\n", o.mechs)
				} else {
					_, _ = fmt.Fprintf(conn, "250-local\r\n250 AUTH %s\r\n", o.mechs)
				}
			case strings.HasPrefix(line, "HELO"):
				_, _ = fmt.Fprint(conn, "250 local\r\n")
			case strings.HasPrefix(line, "STARTTLS"):
				_, _ = fmt.Fprint(conn, "220 ready\r\n")
				secure := tls.Server(conn, serverTLS)
				if e = secure.Handshake(); e != nil {
					return
				}
				conn = secure
				reader = bufio.NewReader(conn)
			case strings.HasPrefix(line, "AUTH LOGIN"):
				mark("LOGIN")
				// Username: / Password: 两轮质询，客户端回 base64
				_, _ = fmt.Fprint(conn, "334 VXNlcm5hbWU6\r\n")
				u, e := reader.ReadString('\n')
				if e != nil {
					return
				}
				_, _ = fmt.Fprint(conn, "334 UGFzc3dvcmQ6\r\n")
				pw, e := reader.ReadString('\n')
				if e != nil {
					return
				}
				user, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(u))
				pass, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pw))
				if o.reject || string(user) != "local-user" || string(pass) != "local-password" {
					_, _ = fmt.Fprint(conn, "535 auth rejected\r\n")
				} else {
					_, _ = fmt.Fprint(conn, "235 auth ok\r\n")
				}
			case strings.HasPrefix(line, "AUTH"):
				mark("PLAIN")
				if o.reject {
					_, _ = fmt.Fprint(conn, "535 auth rejected\r\n")
				} else {
					_, _ = fmt.Fprint(conn, "235 auth ok\r\n")
				}
			case strings.HasPrefix(line, "MAIL FROM"):
				rcpts = nil
				if o.reject {
					_, _ = fmt.Fprint(conn, "550 rejected\r\n")
				} else {
					_, _ = fmt.Fprint(conn, "250 ok\r\n")
				}
			case strings.HasPrefix(line, "RCPT TO"):
				rcpts = append(rcpts, strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "RCPT TO:"), "RCPT TO: ")))
				if o.reject {
					_, _ = fmt.Fprint(conn, "550 rejected\r\n")
				} else {
					_, _ = fmt.Fprint(conn, "250 ok\r\n")
				}
			case strings.HasPrefix(line, "DATA"):
				_, _ = fmt.Fprint(conn, "354 data\r\n")
				var data strings.Builder
				for {
					line, e = reader.ReadString('\n')
					if e != nil {
						return
					}
					if line == ".\r\n" {
						break
					}
					data.WriteString(line)
				}
				messages <- data.String()
				select {
				case rcptCh <- append([]string(nil), rcpts...):
				default:
				}
				_, _ = fmt.Fprint(conn, "250 queued\r\n")
			case strings.HasPrefix(line, "QUIT"):
				_, _ = fmt.Fprint(conn, "221 bye\r\n")
				return
			default:
				_, _ = fmt.Fprint(conn, "250 ok\r\n")
			}
		}
	}()
	return fakeServer{addr: listener.Addr().String(), tls: clientTLS, messages: messages, used: used, rcpts: rcptCh}
}

func fakeSMTP(t *testing.T, mode string, reject bool) (string, *tls.Config, <-chan string) {
	t.Helper()
	f := startFakeSMTP(t, fakeOpts{mode: mode, mechs: "PLAIN LOGIN", reject: reject})
	return f.addr, f.tls, f.messages
}

func TestSMTP(t *testing.T) {
	for _, mode := range []string{"none", "ssl", "starttls"} {
		t.Run(mode, func(t *testing.T) {
			addr, tc, messages := fakeSMTP(t, mode, false)
			host, port, _ := net.SplitHostPort(addr)
			cfg := map[string]any{"host": host, "port": port, "from": "工单中心 <from@example.com>", "tls": mode}
			if mode != "none" {
				cfg["username"] = "local-user"
				cfg["password"] = "local-password"
			}
			s := &SMTP{tc}
			if e := s.Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "工单提醒", Content: "<script>不能执行</script>"}, 0); e != nil {
				t.Fatal(e)
			}
			select {
			case data := <-messages:
				if !strings.Contains(data, "To: <to@example.com>") || !strings.Contains(data, "Content-Type: text/html") {
					t.Fatal(data)
				}
				if !strings.Contains(data, "\r\nDate: ") || !strings.Contains(data, "\r\nMessage-ID: <") || !strings.Contains(data, "@example.com>") {
					t.Fatalf("缺少 Date/Message-ID: %s", data)
				}
				parts := strings.SplitN(data, "\r\n\r\n", 2)
				if len(parts) != 2 {
					t.Fatal(data)
				}
				decoded, e := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(parts[1])))
				if e != nil || !strings.Contains(string(decoded), "&lt;script&gt;") {
					t.Fatal(string(decoded), e)
				}
			case <-time.After(time.Second):
				t.Fatal("未收到邮件")
			}
		})
	}
	t.Run("拒绝", func(t *testing.T) {
		addr, tc, _ := fakeSMTP(t, "none", true)
		host, port, _ := net.SplitHostPort(addr)
		s := &SMTP{tc}
		if e := s.Send(context.Background(), model.Channel{Config: map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none"}}, model.Delivery{Email: "to@example.com"}, 0); e == nil {
			t.Fatal("SMTP 拒绝未传播")
		}
	})
	s := &SMTP{}
	if e := s.Send(context.Background(), model.Channel{}, model.Delivery{}, 0); e == nil {
		t.Fatal("空地址未拒绝")
	}
	if e := s.Send(context.Background(), model.Channel{Config: map[string]any{"from": "from@example.com", "html_template": "{{.Missing}}"}}, model.Delivery{Email: "to@example.com"}, 0); e == nil {
		t.Fatal("模板错误未拒绝")
	}
}

// 网易 163/126/yeah 等只宣告 AUTH LOGIN；auto 必须自动切换，而不是硬发 PLAIN。
func TestSMTPAuthFallback(t *testing.T) {
	for _, tc := range []struct {
		name, mechs, auth, wantMech string
	}{
		{"auto 只给 LOGIN", "LOGIN", "", "LOGIN"},
		{"auto 同时宣告", "PLAIN LOGIN", "", "PLAIN"},
		{"强制 LOGIN", "PLAIN LOGIN", "login", "LOGIN"},
		{"强制 PLAIN", "PLAIN LOGIN", "plain", "PLAIN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startFakeSMTP(t, fakeOpts{mode: "ssl", mechs: tc.mechs})
			host, port, _ := net.SplitHostPort(f.addr)
			cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "ssl", "username": "local-user", "password": "local-password"}
			if tc.auth != "" {
				cfg["auth"] = tc.auth
			}
			if e := (&SMTP{f.tls}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "t"}, 0); e != nil {
				t.Fatal(e)
			}
			select {
			case got := <-f.used:
				if got != tc.wantMech {
					t.Fatalf("认证机制=%s，期望 %s", got, tc.wantMech)
				}
			case <-time.After(time.Second):
				t.Fatal("未发生认证")
			}
		})
	}
}

func TestSMTPAuthLoginRejected(t *testing.T) {
	f := startFakeSMTP(t, fakeOpts{mode: "ssl", mechs: "LOGIN", reject: true})
	host, port, _ := net.SplitHostPort(f.addr)
	cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "ssl", "username": "local-user", "password": "wrong"}
	if e := (&SMTP{f.tls}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com"}, 0); e == nil || !strings.Contains(e.Error(), "认证失败") {
		t.Fatalf("认证失败未传播：%v", e)
	}
}

func TestSMTPFromFallbackToUsername(t *testing.T) {
	f := startFakeSMTP(t, fakeOpts{mode: "ssl", mechs: "PLAIN LOGIN"})
	host, port, _ := net.SplitHostPort(f.addr)
	// 只填账户，不填发件人：应回落到登录账户（网易要求两者同址）
	cfg := map[string]any{"host": host, "port": port, "tls": "ssl", "username": "local-user@example.com", "password": "local-password"}
	if e := (&SMTP{f.tls}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com"}, 0); e != nil {
		t.Fatal(e)
	}
	select {
	case data := <-f.messages:
		if !strings.Contains(data, "From: <local-user@example.com>") {
			t.Fatalf("From 未回落到账户：%s", data)
		}
	case <-time.After(time.Second):
		t.Fatal("未收到邮件")
	}
}

func TestResolveTLS(t *testing.T) {
	for _, tc := range []struct{ mode, port, want string }{
		{"ssl", "465", "ssl"},
		{"starttls", "465", "starttls"},
		{"none", "25", "none"},
		{"", "465", "ssl"},
		{"", "587", "starttls"},
		{"", "25", "starttls"},
		{"  SSL  ", "587", "ssl"},
	} {
		if got := resolveTLS(tc.mode, tc.port); got != tc.want {
			t.Fatalf("mode=%q port=%q => %q，期望 %q", tc.mode, tc.port, got, tc.want)
		}
	}
}

// 邮件渠道抄送：默认抄到 ops@example.com，可配置多个（逗号/分号分隔），
// 收件人自己、重复地址不重复投递。
func TestSMTPCC(t *testing.T) {
	ctx := context.Background()
	t.Run("默认抄送", func(t *testing.T) {
		f := startFakeSMTP(t, fakeOpts{mode: "none", mechs: "PLAIN LOGIN"})
		host, port, _ := net.SplitHostPort(f.addr)
		cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none"}
		if e := (&SMTP{f.tls}).Send(ctx, model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "工单提醒", Content: "内容"}, 0); e != nil {
			t.Fatal(e)
		}
		msg := <-f.messages
		if !strings.Contains(msg, "Cc: <ops@example.com>") {
			t.Fatalf("邮件头缺默认抄送：%s", msg)
		}
		rcpts := <-f.rcpts
		if len(rcpts) != 2 || !strings.Contains(strings.Join(rcpts, ","), "ops@example.com") {
			t.Fatalf("RCPT 缺抄送：%v", rcpts)
		}
	})

	t.Run("可配置多个", func(t *testing.T) {
		f := startFakeSMTP(t, fakeOpts{mode: "none", mechs: "PLAIN LOGIN"})
		host, port, _ := net.SplitHostPort(f.addr)
		cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none",
			"cc": "a@example.com, b@example.com；A@example.com; to@example.com"}
		if e := (&SMTP{f.tls}).Send(ctx, model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "工单提醒", Content: "内容"}, 0); e != nil {
			t.Fatal(e)
		}
		msg := <-f.messages
		rcpts := <-f.rcpts
		if len(rcpts) != 3 {
			t.Fatalf("应投递给 to+a+b（去重、跳过收件人），实际=%v", rcpts)
		}
		if strings.Contains(msg, "Cc: <to@example.com>") || !strings.Contains(msg, "a@example.com") || !strings.Contains(msg, "b@example.com") {
			t.Fatalf("Cc 头不符：%s", msg)
		}
	})

	t.Run("地址非法要报错", func(t *testing.T) {
		s := &SMTP{}
		cfg := map[string]any{"host": "127.0.0.1", "port": "1", "from": "from@example.com", "cc": "not-an-email"}
		if e := s.Send(ctx, model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com"}, 0); e == nil || !strings.Contains(e.Error(), "抄送") {
			t.Fatalf("错误=%v", e)
		}
	})
}

// 手动测试通知（Delivery.Test=true）不抄送；真实告警才 CC。
func TestSMTPTestDeliverySkipsCC(t *testing.T) {
	f := startFakeSMTP(t, fakeOpts{mode: "none", mechs: "PLAIN LOGIN"})
	host, port, _ := net.SplitHostPort(f.addr)
	cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none", "cc": "ops@example.com"}
	if e := (&SMTP{f.tls}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "测试", Content: "c", Test: true}, 0); e != nil {
		t.Fatal(e)
	}
	msg := <-f.messages
	rcpts := <-f.rcpts
	if strings.Contains(msg, "Cc:") || len(rcpts) != 1 {
		t.Fatalf("测试通知不应抄送：rcpts=%v\n%s", rcpts, msg)
	}
}

// 聚合邮件：多个 To 地址（逗号分隔）→ 每个都 RCPT，To 头合并；CC 按渠道配置（去重已覆盖）。
func TestSMTPMultiTo(t *testing.T) {
	f := startFakeSMTP(t, fakeOpts{mode: "none", mechs: "PLAIN LOGIN"})
	host, port, _ := net.SplitHostPort(f.addr)
	cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none", "cc": "ops@example.com"}
	if e := (&SMTP{f.tls}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "a@example.com, b@example.com", Title: "T", Content: "c"}, 0); e != nil {
		t.Fatal(e)
	}
	msg := <-f.messages
	rcpts := <-f.rcpts
	if len(rcpts) != 3 {
		t.Fatalf("应发给 a、b、support_e 三人：%v", rcpts)
	}
	if !strings.Contains(msg, "To: <a@example.com>, <b@example.com>") || !strings.Contains(msg, "Cc: <ops@example.com>") {
		t.Fatalf("To/Cc 头不对：%s", msg)
	}
}

// 默认 HTML 模板要把换行变成 <br>，不能只依赖 white-space:pre-wrap（部分客户端会丢掉 CSS）。
func TestSMTPMultilineContentUsesBR(t *testing.T) {
	addr, tc, messages := fakeSMTP(t, "none", false)
	host, port, _ := net.SplitHostPort(addr)
	cfg := map[string]any{"host": host, "port": port, "from": "from@example.com", "tls": "none"}
	if e := (&SMTP{tc}).Send(context.Background(), model.Channel{Config: cfg}, model.Delivery{Email: "to@example.com", Title: "标题", Content: "第一行\n第二行\n\n第四行 <x>"}, 0); e != nil {
		t.Fatal(e)
	}
	data := <-messages
	parts := strings.SplitN(data, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatal(data)
	}
	decoded, e := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(parts[1])))
	if e != nil {
		t.Fatal(e)
	}
	body := string(decoded)
	if !strings.Contains(body, "第一行<br>") || !strings.Contains(body, "第二行<br>") || !strings.Contains(body, "第四行 &lt;x&gt;") {
		t.Fatalf("换行没有转成 <br>：%s", body)
	}
	if strings.Contains(body, "white-space") {
		t.Fatalf("默认模板不应再依赖 white-space:pre-wrap：%s", body)
	}
}
