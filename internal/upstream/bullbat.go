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
	"strings"
	"sync"
	"time"
)

// Password 是「账号密码 + 图形验证码」型平台（Bullbat 代维工单平台）的认证实现。
//
// 流程：
//
//	SendCode   → GET  {iam_base}/api/gateway/captcha  拿到 {id, img}，把图片暂存起来给管理员看
//	VerifyCode → POST {iam_base}/api/gateway/login    {username,password,captcha:{id,code}}，登录成功后平台下发 Token Cookie
//	Check      → GET  {iam_base}/api/gateway/getUserInfo  200 在线 / 401 失效
//
// 图形验证码是强干扰图片，不做 OCR，改为「登录时把图片给管理员看、由人输入」，
// 因此这个实现必须配合手填验证码（Service 里对 password 类型跳过邮箱等待）。
type Password struct{}

// captchaCache 暂存最近一次拉到的验证码图片（base64 data URI），只用于界面展示。
var captchaCache sync.Map // accountID -> captchaEntry

type captchaEntry struct {
	image string
	at    time.Time
}

const captchaTTL = 5 * time.Minute

// ErrCaptcha 表示图形验证码不正确：可以换一张重试，不该计入账号登录失败次数之外的处理。
var ErrCaptcha = errors.New("验证码不正确")

// Captcha 返回某账号最近一次验证码图片，供管理端展示；过期或不存在时 ok=false。
func Captcha(accountID uint) (string, bool) {
	v, ok := captchaCache.Load(accountID)
	if !ok {
		return "", false
	}
	e := v.(captchaEntry)
	if time.Since(e.at) > captchaTTL {
		captchaCache.Delete(accountID)
		return "", false
	}
	return e.image, true
}

func (Password) Kind() string { return "password" }

func (Password) SendCode(ctx context.Context, s *Session) (string, error) {
	base := strings.TrimRight(s.Account.IAMBase, "/")
	if base == "" {
		return "", errors.New("未配置平台地址 iam_base")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/gateway/captcha", nil)
	if e != nil {
		return "", errors.New("平台地址错误")
	}
	req.Header.Set("Accept", "application/json")
	resp, e := s.Client.Do(req)
	if e != nil {
		return "", errors.New("获取验证码失败")
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if e != nil {
		return "", errors.New("读取验证码响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("获取验证码失败：HTTP %d", resp.StatusCode)
	}
	var out struct {
		Success bool `json:"success"`
		Result  struct {
			ID  string `json:"id"`
			Img string `json:"img"`
		} `json:"result"`
	}
	if e = json.Unmarshal(raw, &out); e != nil || out.Result.ID == "" {
		return "", errors.New("验证码响应格式不正确")
	}
	captchaCache.Store(s.Account.ID, captchaEntry{image: out.Result.Img, at: time.Now()})
	return out.Result.ID, nil
}

func (Password) VerifyCode(ctx context.Context, s *Session, captchaID, code string) error {
	base := strings.TrimRight(s.Account.IAMBase, "/")
	body, e := json.Marshal(map[string]any{
		"username": s.Account.Username,
		"password": s.Account.Password,
		"captcha":  map[string]string{"id": captchaID, "code": strings.TrimSpace(code)},
	})
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/gateway/login", bytes.NewReader(body))
	if e != nil {
		return errors.New("平台地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, e := s.Client.Do(req)
	if e != nil {
		return errors.New("平台登录请求失败")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || !out.Success {
		msg := strings.TrimSpace(out.Msg)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if strings.Contains(strings.ToLower(msg), "code") {
			return ErrCaptcha
		}
		return fmt.Errorf("平台登录失败：%s", truncate(codeLike.ReplaceAllString(msg, "****"), 120))
	}
	captchaCache.Delete(s.Account.ID)
	return nil
}

// SolveCaptcha 用配置的视觉模型识别验证码。
// 未配置 API Key / 模型时返回 ok=false，调用方退回人工输入；识别失败也返回 ok=false。
func (Password) SolveCaptcha(ctx context.Context, s *Session, captchaID string) (string, bool, error) {
	acc := s.Account
	base := strings.TrimRight(acc.CaptchaAPIBase, "/")
	if base == "" || acc.CaptchaAPIKey == "" || acc.CaptchaModel == "" {
		return "", false, nil
	}
	v, okCache := captchaCache.Load(acc.ID)
	if !okCache {
		return "", false, errors.New("验证码图片已过期")
	}
	entry := v.(captchaEntry)
	if time.Since(entry.at) > captchaTTL || entry.image == "" {
		return "", false, errors.New("验证码图片已过期")
	}
	body, e := json.Marshal(map[string]any{
		"model": acc.CaptchaModel,
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "这是登录验证码图片，请只输出图中的 4 个字符（字母和数字），不要输出任何其他内容。"},
				map[string]any{"type": "image_url", "image_url": map[string]string{"url": entry.image}},
			},
		}},
		"max_tokens":  16,
		"temperature": 0,
	})
	if e != nil {
		return "", false, e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if e != nil {
		return "", false, errors.New("验证码识别接口地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+acc.CaptchaAPIKey)
	resp, e := s.Client.Do(req)
	if e != nil {
		return "", false, errors.New("验证码识别请求失败")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("验证码识别接口返回 HTTP %d", resp.StatusCode)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if e = json.Unmarshal(raw, &out); e != nil || len(out.Choices) == 0 {
		return "", false, errors.New("验证码识别响应格式不正确")
	}
	code := sanitizeCaptcha(out.Choices[0].Message.Content)
	if code == "" {
		return "", false, errors.New("验证码识别结果为空")
	}
	slog.Info("验证码识别完成", "model", acc.CaptchaModel, "code_len", len(code))
	return code, true, nil
}

// sanitizeCaptcha 只保留字母数字，并截断到 8 位（模型偶尔会带标点或多余说明）。
func sanitizeCaptcha(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
		if b.Len() >= 8 {
			break
		}
	}
	return b.String()
}

func (Password) Check(ctx context.Context, s *Session) error {
	base := strings.TrimRight(s.Account.IAMBase, "/")
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/gateway/getUserInfo", nil)
	if e != nil {
		return errors.New("平台地址错误")
	}
	resp, e := s.Client.Do(req)
	if e != nil {
		return errors.New("平台会话检查失败")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrSession
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	}
	return fmt.Errorf("平台会话检查返回 HTTP %d", resp.StatusCode)
}
