package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reputationly/ticket-hub/internal/model"
)

// 带来源地址与代理头的请求：模拟 Caddy 反代（回环连接 + X-Forwarded-For）。
func requestFrom(t *testing.T, r http.Handler, method, path, body, remoteAddr, xff string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ticket-hub-test/1.0")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func lastAudit(t *testing.T, f *fixture, action string) model.AuditLog {
	t.Helper()
	var row model.AuditLog
	if err := f.db.Where("action = ?", action).Order("id DESC").First(&row).Error; err != nil {
		t.Fatalf("没有找到 %q 的审计记录：%v", action, err)
	}
	return row
}

func TestLoginSuccessWritesAuditAndLastIP(t *testing.T) {
	f := setup(t)
	// 客户端从 Caddy 后面来：回环地址 + X-Forwarded-For
	w := requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"admin","password":"`+testPassword+`"}`, "127.0.0.1:50000", "203.0.113.9", nil)
	status(t, w, 200)

	row := lastAudit(t, f, "登录成功")
	if row.Username != "admin" || row.UserID == 0 {
		t.Fatalf("审计账号=%q user_id=%d", row.Username, row.UserID)
	}
	// 关键：反代后必须记录真实客户端 IP，而不是 127.0.0.1
	if row.IP != "203.0.113.9" {
		t.Fatalf("审计 IP=%q，期望取 X-Forwarded-For", row.IP)
	}
	if row.UserAgent != "ticket-hub-test/1.0" {
		t.Fatalf("user_agent=%q", row.UserAgent)
	}

	var u model.User
	f.db.First(&u, row.UserID)
	if u.LastLoginIP != "203.0.113.9" || u.LastLoginAt == nil {
		t.Fatalf("用户最后登录未更新：ip=%q at=%v", u.LastLoginIP, u.LastLoginAt)
	}
}

func TestLoginFailureWritesAudit(t *testing.T) {
	f := setup(t)
	w := requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"admin","password":"错误密码12345"}`, "127.0.0.1:50001", "198.51.100.7", nil)
	status(t, w, 401)

	row := lastAudit(t, f, "登录失败")
	if row.Username != "admin" || row.IP != "198.51.100.7" {
		t.Fatalf("审计=%+v", row)
	}
	if row.UserID != 0 {
		t.Fatalf("失败登录不该关联到用户：%d", row.UserID)
	}
}

// 同一个 IP 换着用户名扫：用户名维度限次拦不住，必须靠 IP 维度。
func TestLoginRateLimitedPerIP(t *testing.T) {
	f := setup(t)
	body := func(i int) string {
		return `{"username":"scan-` + string(rune('a'+i%26)) + `-` + itoaSmall(i) + `","password":"wrong-password"}`
	}
	limited := false
	for i := 0; i < 25; i++ {
		w := requestFrom(t, f.router, "POST", "/api/auth/login", body(i), "127.0.0.1:50002", "198.51.100.66", nil)
		if w.Code == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("同一 IP 连续失败未触发限流")
	}
	// 换一个 IP 应不受影响（限流按来源隔离）
	w := requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"admin","password":"`+testPassword+`"}`, "127.0.0.1:50003", "198.51.100.77", nil)
	status(t, w, 200)
}

// 审计必须能按账号/IP/动作筛选，否则出事后无法定位。
func TestAuditLogFilters(t *testing.T) {
	f := setup(t)
	cookie := loginAs(t, f.router, "admin", testPassword)
	requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"ghost","password":"wrong-password"}`, "127.0.0.1:50004", "198.51.100.99", nil)

	for _, tc := range []struct{ query, wantIn string }{
		{"?action=" + "登录成功", "登录成功"},
		{"?ip=198.51.100.99", "198.51.100.99"},
		{"?username=ghost", "ghost"},
	} {
		w := request(t, f.router, "GET", "/api/admin/audit-logs"+tc.query, "", cookie)
		status(t, w, 200)
		if !bytes.Contains(w.Body.Bytes(), []byte(tc.wantIn)) {
			t.Fatalf("筛选 %s 未命中 %q：%s", tc.query, tc.wantIn, w.Body.String())
		}
	}
	if w := request(t, f.router, "GET", "/api/admin/audit-logs?from=bad-time", "", cookie); w.Code != 400 {
		t.Fatalf("非法时间未拒绝：%d", w.Code)
	}
}

// 应用不信任任意代理，只有回环转发（Caddy）的 X-Forwarded-For 才生效。
func TestForwardedForOnlyFromLoopback(t *testing.T) {
	f := setup(t)
	w := requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"admin","password":"错误密码12345"}`, "192.0.2.50:40000", "203.0.113.250", nil)
	status(t, w, 401)
	row := lastAudit(t, f, "登录失败")
	if row.IP != "192.0.2.50" {
		t.Fatalf("非回环来源不应采信 XFF，实际 IP=%q", row.IP)
	}
}

// 容器部署时请求从 Docker 网关进来，必须采信 Caddy 写入的 X-Forwarded-For。
func TestForwardedForFromDockerGateway(t *testing.T) {
	f := setup(t)
	w := requestFrom(t, f.router, "POST", "/api/auth/login",
		`{"username":"admin","password":"错误密码12345"}`, "172.18.0.1:52222", "223.76.198.138", nil)
	status(t, w, 401)
	row := lastAudit(t, f, "登录失败")
	if row.IP != "223.76.198.138" {
		t.Fatalf("Docker 网关来源应采信 XFF，实际 IP=%q", row.IP)
	}
}

func itoaSmall(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// 创建用户：首尾空格自动去掉；密码长度不足要明确报出实际字节数。
func TestCreateUserValidation(t *testing.T) {
	f := setup(t)
	admin := loginAs(t, f.router, "admin", testPassword)

	// 12 字节密码 + 用户名带尾部空格：应成功，且库里存的是 trim 后的用户名
	w := request(t, f.router, "POST", "/api/admin/users",
		`{"username":"liyi ","password":"74123T@@@@@@","display_name":"liyi","role":"user","enabled":true}`, admin)
	status(t, w, 200)
	var created model.User
	if err := f.db.Where("username = ?", "liyi").First(&created).Error; err != nil {
		t.Fatalf("用户名未按预期落库：%v", err)
	}

	// 11 字节密码：报错要说明当前长度，而不是笼统的"需为 12~72 字节"
	w = request(t, f.router, "POST", "/api/admin/users",
		`{"username":"shortpw","password":"74123T@@@@@","display_name":"x","role":"user"}`, admin)
	status(t, w, 400)
	if !strings.Contains(w.Body.String(), "当前 11 字节") {
		t.Fatalf("错误信息未说明实际长度：%s", w.Body.String())
	}

	// 空用户名（全是空格）要被拒绝
	w = request(t, f.router, "POST", "/api/admin/users",
		`{"username":"   ","password":"74123T@@@@@@","display_name":"x","role":"user"}`, admin)
	status(t, w, 400)
}
