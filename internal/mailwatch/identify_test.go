package mailwatch

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startFakeIMAP 起一个最小 IMAP 服务：可选宣告 RFC 2971 的 ID 能力，
// 记录客户端发来的所有命令，便于断言 ID 是否按顺序在 SELECT 之前发出。
func startFakeIMAP(t *testing.T, withID bool) (string, int, *syncBuffer, chan struct{}) {
	t.Helper()
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = listener.Close() })
	seen := &syncBuffer{}
	idSent := make(chan struct{}, 1)
	go func() {
		conn, e := listener.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = fmt.Fprint(conn, "* OK fake imap ready\r\n")
		reader := bufio.NewReader(conn)
		for {
			line, e := reader.ReadString('\n')
			if e != nil {
				return
			}
			seen.Write([]byte(line))
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			tag, cmd := fields[0], strings.ToUpper(fields[1])
			switch cmd {
			case "CAPABILITY":
				caps := "IMAP4rev1"
				if withID {
					caps += " ID"
				}
				_, _ = fmt.Fprintf(conn, "* CAPABILITY %s\r\n%s OK done\r\n", caps, tag)
			case "LOGIN":
				_, _ = fmt.Fprintf(conn, "%s OK logged in\r\n", tag)
			case "ID":
				select {
				case idSent <- struct{}{}:
				default:
				}
				_, _ = fmt.Fprintf(conn, "* ID (\"name\" \"ticket-hub\")\r\n%s OK done\r\n", tag)
			case "LOGOUT":
				_, _ = fmt.Fprintf(conn, "* BYE bye\r\n%s OK done\r\n", tag)
				return
			default:
				_, _ = fmt.Fprintf(conn, "%s OK done\r\n", tag)
			}
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	number, _ := strconv.Atoi(port)
	return host, number, seen, idSent
}

func TestDialSendsIDWhenAdvertised(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, port, seen, idSent := startFakeIMAP(t, true)
	c, e := Dial(ctx, model.MailAccount{Host: host, Port: port, TLS: "none", Username: "user", Password: "pass"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Terminate()
	select {
	case <-idSent:
	case <-time.After(2 * time.Second):
		t.Fatalf("服务器宣告 ID 能力后未发送 ID：%s", seen.String())
	}
	if got := seen.String(); !strings.Contains(got, "ID (\"name\" \"ticket-hub\"") {
		t.Fatalf("ID 参数不符：%s", got)
	}
}

func TestDialSkipsIDWhenUnsupported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, port, seen, _ := startFakeIMAP(t, false)
	c, e := Dial(ctx, model.MailAccount{Host: host, Port: port, TLS: "none", Username: "user", Password: "pass"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Terminate()
	if got := seen.String(); strings.Contains(got, "\r\nID ") || strings.HasPrefix(got, "ID ") {
		t.Fatalf("服务器未宣告 ID 却发送了 ID：%s", got)
	}
}

// 网易把客户端拦下来时会返回 "Unsafe Login. Please contact kefu@188.com"，
// 这个原因必须原样透到管理员的测试结果里，而不是一句「IMAP 登录失败」。
func TestDialSurfacesServerReason(t *testing.T) {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	go func() {
		conn, e := listener.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = fmt.Fprint(conn, "* OK fake imap ready\r\n")
		reader := bufio.NewReader(conn)
		for {
			line, e := reader.ReadString('\n')
			if e != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if strings.EqualFold(fields[1], "LOGIN") {
				_, _ = fmt.Fprintf(conn, "%s NO [AUTHENTICATIONFAILED] Unsafe Login. Please contact kefu@188.com for help\r\n", fields[0])
				// 不要马上关：客户端可能还没把这一行读走就读到 EOF（CI 上偶发 connection closed）。
				// 等客户端主动断开（或截止时间到）再关闭连接。
				_, _ = io.Copy(io.Discard, reader)
				return
			}
			_, _ = fmt.Fprintf(conn, "* CAPABILITY IMAP4rev1\r\n%s OK done\r\n", fields[0])
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	number, _ := strconv.Atoi(port)
	_, e = Dial(context.Background(), model.MailAccount{Host: host, Port: number, TLS: "none", Username: "u", Password: "p"}, nil)
	if e == nil || !strings.Contains(e.Error(), "Unsafe Login") {
		t.Fatalf("错误未透出服务端原因：%v", e)
	}
}
