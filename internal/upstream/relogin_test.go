package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/crypto"
	"github.com/reputationly/ticket-hub/internal/db"
	"github.com/reputationly/ticket-hub/internal/mailwatch"
	"github.com/reputationly/ticket-hub/internal/model"
)

// 覆盖「Cookie 失效 → 自动重新登录 → 点邮箱验证 → 从邮箱取码 → 恢复」这条链路。
// 同一个 fake 服务同时扮演 IAM 和业务站：host-only Cookie 跨端口共享，等价于同域会话。
func TestAutoReloginAfterExpiry(t *testing.T) {
	d, e := db.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	sql, _ := d.DB()
	defer sql.Close()
	store := cache.NewMemory()
	defer store.Close()
	cipher, _ := crypto.New(strings.Repeat("s", 32))

	var sends, verifies int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/login/sms":
			atomic.AddInt32(&sends, 1)
			_, _ = w.Write([]byte(`{"data":{"token":"challenge"}}`))
		case r.URL.Path == "/api/v1/login/account/code":
			atomic.AddInt32(&verifies, 1)
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "246810" || body["token"] != "challenge" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"验证码错误"}`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/", MaxAge: 3600})
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/accounts/v2/user_tenant":
			if c, e := r.Cookie("sid"); e != nil || c.Value != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"relations":[{}],"companies":[]}`))
		case strings.HasPrefix(r.URL.Path, JobSearchPath):
			if c, e := r.Cookie("sid"); e != nil || c.Value != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"msg":"Unauthorized","data":"https://onenet.bytedance.net/login"}`))
				return
			}
			_, _ = w.Write([]byte(`{"results":[],"count":0,"next":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// 不填 check_url，走 DefaultCheckURL 的列表探针。
	account := model.UpstreamAccount{Name: "IBN", Type: "dora", Email: "tickets@example.com", Enabled: true, State: LoggedOut,
		IAMBase: server.URL, BusinessBase: server.URL, AccountType: "email", MailAccountID: 7,
		Filter: model.CodeFilter{From: "onenet", Subject: "验证码", Code: `\b(\d{6})\b`}}
	if e = d.Create(&account).Error; e != nil {
		t.Fatal(e)
	}
	svc := &Service{DB: d, Cache: store, Cipher: cipher, Authenticators: map[string]Authenticator{"dora": Dora{}},
		Waiter: codeWaiter(func(ctx context.Context, id uint, f mailwatch.Filter) (string, error) {
			var current model.UpstreamAccount
			d.First(&current, account.ID)
			if current.State != Waiting {
				t.Errorf("等待验证码时状态=%s", current.State)
			}
			if id != 7 || f.From != "onenet" || f.Code != `\b(\d{6})\b` || f.Since.IsZero() {
				t.Errorf("提码参数不符：id=%d filter=%+v", id, f)
			}
			return "246810", nil
		})}
	ctx := context.Background()

	// 1) 首次没有任何 Cookie：Ensure 应自己完成发码 → 提码 → 验码。
	session, e := svc.Ensure(ctx, account.ID)
	if e != nil {
		t.Fatal(e)
	}
	u, _ := url.Parse(server.URL)
	if len(session.Jar.Cookies(u)) == 0 {
		t.Fatal("登录后没有 Cookie")
	}
	if got := atomic.LoadInt32(&sends); got != 1 {
		t.Fatalf("发码次数=%d", got)
	}

	// 2) 模拟 Cookie 失效：库里换成空会话，但状态仍是「在线」。
	fresh, e := NewSession(account, "", server.Client())
	if e != nil {
		t.Fatal(e)
	}
	if e = svc.save(ctx, fresh, map[string]any{"state": Online}); e != nil {
		t.Fatal(e)
	}

	// 3) 再次 Ensure：探针 401 → 标记过期 → 自动重登 → 恢复在线。
	session, e = svc.Ensure(ctx, account.ID)
	if e != nil {
		t.Fatal(e)
	}
	if len(session.Jar.Cookies(u)) == 0 {
		t.Fatal("自动重登后没有 Cookie")
	}
	if got := atomic.LoadInt32(&sends); got != 2 {
		t.Fatalf("Cookie 失效后没有自动重发验证码，发码次数=%d", got)
	}
	if got := atomic.LoadInt32(&verifies); got != 2 {
		t.Fatalf("验码次数=%d", got)
	}
	var saved model.UpstreamAccount
	d.First(&saved, account.ID)
	if saved.State != Online || saved.Failures != 0 || saved.CookieJar == "" {
		t.Fatalf("账号状态=%s failures=%d jar=%q", saved.State, saved.Failures, saved.CookieJar)
	}
}

// 验证码错误时，原因要能进 last_error，但不能把验证码本身留存下来。
func TestLoginFailureReasonIsSanitized(t *testing.T) {
	d, e := db.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	sql, _ := d.DB()
	defer sql.Close()
	store := cache.NewMemory()
	defer store.Close()
	cipher, _ := crypto.New(strings.Repeat("s", 32))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/login/sms" {
			_, _ = w.Write([]byte(`{"token":"challenge"}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"验证码 135790 已过期"}`))
	}))
	defer server.Close()
	account := model.UpstreamAccount{Name: "IBN", Type: "dora", Email: "tickets@example.com", Enabled: true, State: LoggedOut, IAMBase: server.URL, BusinessBase: server.URL}
	if e = d.Create(&account).Error; e != nil {
		t.Fatal(e)
	}
	svc := &Service{DB: d, Cache: store, Cipher: cipher, Authenticators: map[string]Authenticator{"dora": Dora{}},
		Waiter: codeWaiter(func(context.Context, uint, mailwatch.Filter) (string, error) { return "135790", nil })}
	if e = svc.Login(context.Background(), account.ID, true); e == nil {
		t.Fatal("验码失败未传播")
	}
	var saved model.UpstreamAccount
	d.First(&saved, account.ID)
	if saved.Failures != 1 || saved.State != Failed {
		t.Fatalf("state=%s failures=%d", saved.State, saved.Failures)
	}
	if !strings.Contains(saved.LastError, "HTTP 400") {
		t.Fatalf("last_error 没有保留状态码：%q", saved.LastError)
	}
	if strings.Contains(saved.LastError, "135790") {
		t.Fatalf("last_error 泄漏了验证码：%q", saved.LastError)
	}
}

func TestIAMFailureAndProbe(t *testing.T) {
	e := iamFailure(http.StatusBadRequest, []byte(`{"message":"验证码 123456 不正确","token":"secret-value"}`))
	if e == nil || !strings.Contains(e.Error(), "HTTP 400") {
		t.Fatalf("错误=%v", e)
	}
	if strings.Contains(e.Error(), "123456") || strings.Contains(e.Error(), "secret-value") {
		t.Fatalf("错误信息未脱敏：%v", e)
	}
	if got := iamFailure(http.StatusBadGateway, []byte(`<html>bad gateway</html>`)); !strings.Contains(got.Error(), "HTTP 502") || strings.Contains(got.Error(), "html") {
		t.Fatalf("非 JSON 错误=%v", got)
	}
	if e := iamFailure(http.StatusUnauthorized, []byte(`{"msg":"`+strings.Repeat("长", 400)+`"}`)); len([]rune(e.Error())) > 220 {
		t.Fatalf("错误信息未截断：%d", len([]rune(e.Error())))
	}
	if got := DefaultCheckURL("https://idc-service.bytedance.com/"); got != "https://idc-service.bytedance.com/app/compass/job/search?page=1&page_size=1&process=ibn_recovery_link" {
		t.Fatalf("探针地址=%q", got)
	}
	if got := DefaultCheckURL("  "); got != "" {
		t.Fatalf("空地址应返回空：%q", got)
	}
}

func TestCheckUsesDerivedProbe(t *testing.T) {
	var hit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = r.URL.String()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	// 登录态未知时探针返回 401，必须判定为会话失效，而不是「业务首页 200 就算登录成功」。
	s, e := NewSession(model.UpstreamAccount{BusinessBase: server.URL}, "", server.Client())
	if e != nil {
		t.Fatal(e)
	}
	if e = (Dora{}).Check(context.Background(), s); e != ErrSession {
		t.Fatalf("错误=%v", e)
	}
	if !strings.HasPrefix(hit, JobSearchPath) {
		t.Fatalf("探针未走列表接口：%s", hit)
	}
	empty, _ := NewSession(model.UpstreamAccount{}, "", nil)
	if e = (Dora{}).Check(context.Background(), empty); e == nil || !strings.Contains(e.Error(), "保活地址未配置") {
		t.Fatalf("缺地址未拒绝：%v", e)
	}
}

// OIDC 兑换：业务站的会话必须走一遍 authorize 回跳才建立。
func TestDoraBindExchange(t *testing.T) {
	var sawAuthorize, sawCallback, sawSwitch bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/v2/user_tenant":
			if c, e := r.Cookie("business_session"); e != nil || c.Value != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPut {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["company_label"] != "syscloud53" {
					t.Errorf("company_label=%q", body["company_label"])
				}
				sawSwitch = true
				_, _ = w.Write([]byte(`{}`))
				return
			}
			if sawSwitch {
				_, _ = w.Write([]byte(`{"relations":[{"roles":[{"code":"dc_netop_member"}]}],"companies":[]}`))
			} else {
				_, _ = w.Write([]byte(`{"relations":[],"companies":[{"label":"syscloud53","name":"syscloud53","apps":["dora"]}]}`))
			}
		case "/accounts/login/":
			if r.URL.Query().Get("code") == "" {
				// 未登录时把浏览器送到 IAM 的 authorize
				http.Redirect(w, r, "/oidc/v1/authorize?client_id=abc&state=%2F", http.StatusFound)
				return
			}
			sawCallback = true
			http.SetCookie(w, &http.Cookie{Name: "business_session", Value: "ok", Path: "/"})
			_, _ = w.Write([]byte(`{}`))
		case "/oidc/v1/authorize":
			sawAuthorize = true
			if c, e := r.Cookie("iam_session"); e != nil || c.Value != "yes" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/accounts/login/?code=authcode&state=/", http.StatusFound)
		case strings.TrimSuffix(JobSearchPath, ""):
			if c, e := r.Cookie("business_session"); e != nil || c.Value != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"results":[],"next":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	acc := model.UpstreamAccount{Type: "dora", IAMBase: srv.URL, BusinessBase: srv.URL}
	s, e := NewSession(acc, "", srv.Client())
	if e != nil {
		t.Fatal(e)
	}
	// 模拟验码后 IAM 下发的会话
	s.Jar.SetCookies(mustURL(t, srv.URL), []*http.Cookie{{Name: "iam_session", Value: "yes", Path: "/"}})

	if e = (Dora{}).Bind(context.Background(), s); e != nil {
		t.Fatal(e)
	}
	if !sawAuthorize || !sawCallback {
		t.Fatalf("授权流程未走完：authorize=%v callback=%v", sawAuthorize, sawCallback)
	}
	if !sawSwitch {
		t.Fatal("OIDC 登录后没有选择公司（session 没有 roles，业务接口会 403）")
	}
	// 兑换后业务站探活应通过
	if e = (Dora{}).Check(context.Background(), s); e != nil {
		t.Fatalf("兑换后探活失败：%v", e)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, e := url.Parse(raw)
	if e != nil {
		t.Fatal(e)
	}
	return u
}
