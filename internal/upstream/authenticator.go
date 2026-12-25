package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/reputationly/ticket-hub/internal/model"
)

var ErrSession = errors.New("上游会话已失效")

// JobSearchPath 是已实测的只读列表接口：未登录返回 401、登录后 200，
// 因此既能做采集入口，也能当会话探针（保活），不需要另外抓一个「探活地址」。
const JobSearchPath = "/app/compass/job/search"

// DefaultCheckURL 在管理员没填 check_url 时，用列表接口探活。
func DefaultCheckURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return ""
	}
	return base + JobSearchPath + "?page=1&page_size=1&process=ibn_recovery_link"
}

type Authenticator interface {
	SendCode(context.Context, *Session) (string, error)
	VerifyCode(context.Context, *Session, string, string) error
	Check(context.Context, *Session) error
}
type Session struct {
	Account model.UpstreamAccount
	Client  *http.Client
	Jar     *Jar
	Filters map[string]any
}
type Jar struct {
	base  *cookiejar.Jar
	mu    sync.Mutex
	Saved map[string][]*http.Cookie
}

func NewJar(encoded string) (*Jar, error) {
	base, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	j := &Jar{base: base, Saved: map[string][]*http.Cookie{}}
	if encoded != "" {
		if e := json.Unmarshal([]byte(encoded), &j.Saved); e != nil {
			return nil, errors.New("Cookie 数据损坏")
		}
		for raw, cookies := range j.Saved {
			u, e := url.Parse(raw)
			if e != nil {
				return nil, e
			}
			base.SetCookies(u, cookies)
		}
	}
	return j, nil
}
func (j *Jar) Cookies(u *url.URL) []*http.Cookie { return j.base.Cookies(u) }
func (j *Jar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.base.SetCookies(u, cookies)
	j.mu.Lock()
	defer j.mu.Unlock()
	origin := u.Scheme + "://" + u.Host
	all := j.Saved[origin]
	for _, c := range cookies {
		copy := *c
		if copy.Path == "" || !strings.HasPrefix(copy.Path, "/") {
			copy.Path = "/"
			if i := strings.LastIndex(u.Path, "/"); i > 0 {
				copy.Path = u.Path[:i]
			}
		}
		if copy.MaxAge > 0 {
			copy.Expires = time.Now().Add(time.Duration(copy.MaxAge) * time.Second)
			copy.MaxAge = 0
		}
		found := false
		for i, old := range all {
			if old.Name == copy.Name && old.Path == copy.Path && old.Domain == copy.Domain {
				all[i] = &copy
				found = true
				break
			}
		}
		if !found {
			all = append(all, &copy)
		}
	}
	j.Saved[origin] = all
}
func (j *Jar) Export() (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	data, e := json.Marshal(j.Saved)
	return string(data), e
}
func NewSession(a model.UpstreamAccount, encoded string, client *http.Client) (*Session, error) {
	j, e := NewJar(encoded)
	if e != nil {
		return nil, e
	}
	c := http.Client{Timeout: 20 * time.Second}
	if client != nil {
		c = *client
	}
	c.Jar = j
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return errors.New("跳转过多")
		}
		return nil
	}
	return &Session{Account: a, Client: &c, Jar: j}, nil
}

type Dora struct{}

// postRaw 发一个 JSON 请求，返回原始状态码与响应体。不跟随跳转由外层决定。
func (d Dora) postRaw(ctx context.Context, s *Session, path string, body any) (int, string, []byte, error) {
	data, e := json.Marshal(body)
	if e != nil {
		return 0, "", nil, e
	}
	endpoint := strings.TrimRight(s.Account.IAMBase, "/") + path
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(data))
	if e != nil {
		return 0, "", nil, errors.New("IAM 地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for _, c := range s.Jar.Cookies(req.URL) {
		if c.Name == "csrftoken" {
			req.Header.Set("X-CSRFToken", c.Value)
		}
	}
	resp, e := s.Client.Do(req)
	if e != nil {
		return 0, "", nil, errors.New("IAM 请求失败")
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if e != nil {
		return 0, "", nil, errors.New("IAM 响应读取失败")
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), raw, nil
}

func (d Dora) post(ctx context.Context, s *Session, path string, body any) (map[string]json.RawMessage, error) {
	status, _, raw, e := d.postRaw(ctx, s, path, body)
	if e != nil {
		return nil, e
	}
	if status < 200 || status >= 300 {
		return nil, iamFailure(status, raw)
	}
	var result map[string]json.RawMessage
	if e = json.Unmarshal(raw, &result); e != nil {
		return nil, errors.New("IAM 响应不是 JSON")
	}
	return result, nil
}

// 验证码一般是 4~8 位数字，日志和 last_error 里要抹掉，避免把验证码留存下来。
var codeLike = regexp.MustCompile(`\d{4,}`)

// iamMessage 从 JSON 响应里取平台自报的错误描述。
func iamMessage(body []byte) string {
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	for _, key := range []string{"message", "msg", "detail", "error", "error_description"} {
		if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// iamFailure 只保留状态码和平台自报的错误字段，不回显原始响应体。
func iamFailure(status int, body []byte) error {
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	msg := ""
	for _, key := range []string{"message", "msg", "detail", "error", "err_msg", "error_description"} {
		if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
			msg = strings.TrimSpace(v)
			break
		}
	}
	if msg == "" {
		return fmt.Errorf("IAM 返回 HTTP %d", status)
	}
	return fmt.Errorf("IAM 返回 HTTP %d：%s", status, truncate(codeLike.ReplaceAllString(msg, "****"), 200))
}

// cookieNames 列出响应里 Set-Cookie 的键名（值不落日志）。
func cookieNames(resp *http.Response) string {
	names := make([]string, 0, 4)
	for _, c := range resp.Cookies() {
		names = append(names, c.Name)
	}
	return strings.Join(names, ",")
}

// jarNames 列出某站点当前持有的 Cookie 键名，用来判断会话到底有没有落到业务域。
func jarNames(s *Session, u *url.URL) string {
	if s == nil || s.Jar == nil || u == nil {
		return ""
	}
	names := make([]string, 0, 8)
	for _, c := range s.Jar.Cookies(u) {
		names = append(names, c.Name)
	}
	return strings.Join(names, ",")
}

func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

// SendCode 发邮箱验证码。已于 2026-11-13 用真实账号确认：
// POST {iam_base}/api/v1/login/sms  →  {"expires_in":600,"token":"..."}
// iam_base = https://dora.iam.bytedance.com，无需 CSRF（无 csrftoken Cookie 时不带头）。
func (d Dora) SendCode(ctx context.Context, s *Session) (string, error) {
	result, e := d.post(ctx, s, "/api/v1/login/sms", map[string]string{"account": s.Account.Email, "account_type": "email", "scene": "login"})
	if e != nil {
		return "", e
	}
	var token string
	_ = json.Unmarshal(result["token"], &token)
	if token == "" {
		var nested struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(result["data"], &nested)
		token = nested.Token
	}
	if token == "" {
		return "", errors.New("IAM 响应缺少验证码 token，待抓包确认")
	}
	return token, nil
}

// VerifyCode 校验验证码。已确认 POST {iam_base}/api/v1/login/account/code
// 接受 {code,token,account_type}，错误码 10205 = 验证码无效。
func (d Dora) VerifyCode(ctx context.Context, s *Session, token, code string) error {
	typ := s.Account.AccountType
	if typ == "" {
		typ = "email"
	}
	status, ct, body, e := d.postRaw(ctx, s, "/api/v1/login/account/code", map[string]string{"code": code, "token": token, "account_type": typ})
	if e != nil {
		return e
	}
	// 真实接口在成功时不一定回 JSON（实测可能是空响应或一段跳转页），所以只要 2xx 就算通过，
	// 会话是否真的建立由后续 Check() 判定。响应摘要进日志便于排错，数字已脱敏。
	slog.Info("IAM 验码响应", "status", status, "content_type", ct, "body_len", len(body),
		"body_head", truncate(codeLike.ReplaceAllString(string(body), "****"), 160))
	if status < 200 || status >= 300 {
		return iamFailure(status, body)
	}
	return nil
}

// Bind 用 OIDC 授权码换取业务站会话。IAM 只把 Cookie 发在 dora.iam 域下，
// 业务站（idc-service）必须再走一遍 OIDC 才认：/accounts/login/ → authorize → 回跳带 code。
// 这一段的地址不写死，全部从重定向里推导，换 client_id/域名也不会失效。
func (d Dora) Bind(ctx context.Context, s *Session) error {
	base := strings.TrimRight(s.Account.BusinessBase, "/")
	if base == "" {
		return nil
	}
	authURL, e := d.redirectTarget(ctx, s, base+"/accounts/login/")
	if e != nil {
		return e
	}
	if authURL == "" {
		// 直接 200，说明业务站已经认这个会话，不用兑换
		return d.ensureCompany(ctx, s)
	}
	codeURL, e := d.redirectTarget(ctx, s, authURL)
	if e != nil {
		return e
	}
	if codeURL == "" {
		return errors.New("OIDC 授权未返回回调地址")
	}
	// 跟随回跳，把业务站下发的 Cookie 收进 Jar
	resp, e := s.Client.Get(codeURL)
	if e != nil {
		return errors.New("业务站登录回调失败")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("业务站登录回调返回 HTTP %d", resp.StatusCode)
	}
	u, _ := url.Parse(base)
	slog.Info("OIDC 兑换完成", "business", base, "final_status", resp.StatusCode, "set_cookie", cookieNames(resp), "jar", jarNames(s, u))
	return d.ensureCompany(ctx, s)
}

type doraCompany struct {
	Name  string   `json:"name"`
	Label string   `json:"label"`
	Apps  []string `json:"apps"`
}

type doraTenant struct {
	Relations []json.RawMessage `json:"relations"`
	Companies []doraCompany     `json:"companies"`
}

// ensureCompany 选择当前公司（租户）。邮箱验证码 OIDC 登录后的 session 没有公司上下文，
// relations（内嵌 roles）为空，所有业务接口都会 403“您没有执行该操作的权限”。
// 前端「切换公司」的请求是 PUT /accounts/v2/user_tenant {"company_label": label}。
func (d Dora) ensureCompany(ctx context.Context, s *Session) error {
	base := strings.TrimRight(s.Account.BusinessBase, "/")
	if base == "" {
		return nil
	}
	read := func() (doraTenant, error) {
		var out doraTenant
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+"/accounts/v2/user_tenant", nil)
		if e != nil {
			return out, e
		}
		resp, e := s.Client.Do(req)
		if e != nil {
			return out, errors.New("Dora 租户信息请求失败")
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return out, fmt.Errorf("Dora 租户信息返回 HTTP %d", resp.StatusCode)
		}
		if e = json.Unmarshal(raw, &out); e != nil {
			return out, errors.New("Dora 租户信息不是有效 JSON")
		}
		return out, nil
	}
	tenant, e := read()
	if e != nil {
		return e
	}
	if len(tenant.Relations) > 0 {
		return nil
	}
	label := ""
	for _, c := range tenant.Companies {
		for _, app := range c.Apps {
			if app == "dora" && label == "" {
				label = c.Label
			}
		}
	}
	if label == "" && len(tenant.Companies) > 0 {
		label = tenant.Companies[0].Label
	}
	if label == "" {
		return errors.New("Dora 账号未关联公司，无法选择租户")
	}
	data, _ := json.Marshal(map[string]string{"company_label": label})
	req, e := http.NewRequestWithContext(ctx, http.MethodPut, base+"/accounts/v2/user_tenant", bytes.NewReader(data))
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, e := s.Client.Do(req)
	if e != nil {
		return errors.New("Dora 选择公司请求失败")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Dora 选择公司返回 HTTP %d", resp.StatusCode)
	}
	tenant, e = read()
	if e != nil {
		return e
	}
	if len(tenant.Relations) == 0 {
		return errors.New("Dora 选择公司后仍没有可用权限")
	}
	slog.Info("Dora 已选择公司", "company", label)
	return nil
}

// redirectTarget 发 GET 只看跳转地址；2xx 返回空字符串表示不需要跳转。
func (d Dora) redirectTarget(ctx context.Context, s *Session, raw string) (string, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return "", errors.New("OIDC 地址错误")
	}
	client := *s.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, e := client.Do(req)
	if e != nil {
		return "", errors.New("OIDC 请求失败")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		slog.Info("OIDC 跳转", "from", raw, "status", resp.StatusCode, "location", truncate(loc, 160), "set_cookie", cookieNames(resp))
		if base, e := url.Parse(raw); e == nil && loc != "" {
			if ref, e := url.Parse(loc); e == nil {
				loc = base.ResolveReference(ref).String()
			}
		}
		return loc, nil
	}
	// 业务站没有 OIDC 登录入口（404）时视为不需要兑换，交给后续 Check 判定
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("OIDC 返回 HTTP %d", resp.StatusCode)
	}
	return "", nil
}

func (Dora) Check(ctx context.Context, s *Session) error {
	target := s.Account.CheckURL
	if target == "" {
		// 没配 check_url 就用列表接口探活：它未登录时确定返回 401，不会把业务首页的 200 误判成登录成功。
		target = DefaultCheckURL(s.Account.BusinessBase)
	}
	if target == "" {
		return errors.New("保活地址未配置：请填写 check_url 或 business_base")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", target, nil)
	if e != nil {
		return e
	}
	client := *s.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, e := client.Do(req)
	if e != nil {
		return errors.New("保活请求失败")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == 401 || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		slog.Warn("保活判定为未登录", "url", target, "status", resp.StatusCode,
			"body", truncate(codeLike.ReplaceAllString(string(raw), "****"), 200), "jar", jarNames(s, req.URL))
		return ErrSession
	}
	if resp.StatusCode == 403 {
		// 带着会话还是 403，说明是权限问题而不是会话过期：重新登录也没用，直接把原因带出去。
		detail := truncate(codeLike.ReplaceAllString(iamMessage(raw), "****"), 160)
		slog.Warn("保活被拒绝", "url", target, "status", 403, "detail", detail, "jar", jarNames(s, req.URL))
		if detail == "" {
			return ErrSession
		}
		return fmt.Errorf("上游已登录但无权限访问该接口：%s", detail)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("保活返回非成功状态")
	}
	return nil
}

type Mock struct{}

func (Mock) SendCode(context.Context, *Session) (string, error) { return "mock-token", nil }
func (Mock) VerifyCode(ctx context.Context, s *Session, token, code string) error {
	if token != "mock-token" || code != "123456" {
		return errors.New("模拟验证码错误")
	}
	u, _ := url.Parse("https://mock.invalid")
	s.Jar.SetCookies(u, []*http.Cookie{{Name: "mock_session", Value: "online", Path: "/", Expires: time.Now().Add(time.Hour)}})
	return nil
}
func (Mock) Check(ctx context.Context, s *Session) error {
	u, _ := url.Parse("https://mock.invalid")
	for _, c := range s.Jar.Cookies(u) {
		if c.Name == "mock_session" && c.Value == "online" {
			return nil
		}
	}
	return ErrSession
}
