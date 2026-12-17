package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Token 是 Bullbat 官方对外接口（《Bullbat 现场代维工单 API 对接-厂商版》）的鉴权方式：
// 请求头带 Authorization: Token <token>，token 由平台方颁发，不需要账号密码登录，也没有图形验证码。
//
//	列表  POST {base}/api/tickethub/external/ticket/list
//	详情  GET  {base}/api/tickethub/ticket/<id>
//
// 注意：该 token 只能访问外部接口；internal 写接口不接受以 external 开头的外部 Token。
type Token struct{}

func (Token) SendCode(context.Context, *Session) (string, error) { return "", nil }

func (Token) VerifyCode(context.Context, *Session, string, string) error { return nil }

// TokenBase 返回 token 模式使用的平台地址（业务地址优先，回落 IAM/平台地址）。
func TokenBase(s *Session) string {
	base := strings.TrimRight(s.Account.BusinessBase, "/")
	if base == "" {
		base = strings.TrimRight(s.Account.IAMBase, "/")
	}
	return base
}

// Check 用外部列表接口探活：200 且 success=true 算在线，401 视为 Token 无效。
func (Token) Check(ctx context.Context, s *Session) error {
	base := TokenBase(s)
	if base == "" {
		return errors.New("未配置平台地址")
	}
	payload, _ := json.Marshal(map[string]any{"page": 1, "size": 1})
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/tickethub/external/ticket/list", bytes.NewReader(payload))
	if e != nil {
		return errors.New("平台地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Token "+s.Account.Token)
	resp, e := s.Client.Do(req)
	if e != nil {
		return errors.New("平台 Token 检查失败")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w：Token 无效或已失效（%s）", ErrSession, truncate(codeLike.ReplaceAllString(out.Message, "****"), 120))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("平台 Token 检查返回 HTTP %d", resp.StatusCode)
	}
	if !out.Success {
		return fmt.Errorf("%w：%s", ErrSession, truncate(codeLike.ReplaceAllString(out.Message, "****"), 120))
	}
	return nil
}
