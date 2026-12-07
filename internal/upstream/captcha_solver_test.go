package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/crypto"
	"github.com/reputationly/ticket-hub/internal/db"
	"github.com/reputationly/ticket-hub/internal/model"
)

// 视觉模型自动识别验证码：配置 API 地址/Key/模型后，登录全过程无需人工输入。
func TestPasswordLoginWithModelSolver(t *testing.T) {
	var solvedWith, sentCode string
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/gateway/captcha":
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"cap-1","img":"data:image/png;base64,AAAA"}}`))
		case "/chat/completions":
			var body struct {
				Model    string `json:"model"`
				Messages []struct {
					Content []struct {
						Type     string `json:"type"`
						ImageURL struct {
							URL string `json:"url"`
						} `json:"image_url"`
					} `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if r.Header.Get("Authorization") != "Bearer sk-test" || body.Model != "deepseek-v4-1-flash" {
				w.WriteHeader(401)
				return
			}
			if len(body.Messages) > 0 && len(body.Messages[0].Content) > 1 {
				if !strings.HasPrefix(body.Messages[0].Content[1].ImageURL.URL, "data:image/png;base64,") {
					t.Errorf("图片没有按 data URI 传入：%s", body.Messages[0].Content[1].ImageURL.URL)
				}
				solvedWith = "image"
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":" 7A3f。\n"}}]}`))
		case "/api/gateway/login":
			var body struct {
				Username string `json:"username"`
				Password string `json:"password"`
				Captcha  struct {
					ID   string `json:"id"`
					Code string `json:"code"`
				} `json:"captcha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sentCode = body.Captcha.Code
			if body.Username != "u" || body.Captcha.Code != "7A3f" {
				_, _ = w.Write([]byte(`{"success":false,"msg":"code is wrong","code":"10001"}`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "Token", Value: "ok", Path: "/"})
			_, _ = w.Write([]byte(`{"success":true,"msg":"success"}`))
		case "/api/gateway/getUserInfo":
			if c, e := r.Cookie("Token"); e != nil || c.Value != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"result":{"ID":3}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer platform.Close()

	d, e := db.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	sql, _ := d.DB()
	defer sql.Close()
	store := cache.NewMemory()
	defer store.Close()
	cipher, _ := crypto.New(strings.Repeat("s", 32))
	encPass, _ := cipher.Encrypt("p")
	encKey, _ := cipher.Encrypt("sk-test")
	acc := model.UpstreamAccount{
		Name: "Bullbat", Type: "password", Enabled: true, State: LoggedOut,
		Username: "u", Password: encPass,
		IAMBase: platform.URL, BusinessBase: platform.URL,
		CaptchaAPIBase: platform.URL, CaptchaAPIKey: encKey, CaptchaModel: "deepseek-v4-1-flash",
	}
	if e = d.Create(&acc).Error; e != nil {
		t.Fatal(e)
	}
	svc := &Service{DB: d, Cache: store, Cipher: cipher, Authenticators: map[string]Authenticator{"password": Password{}}}
	if e = svc.Login(context.Background(), acc.ID, false); e != nil {
		t.Fatalf("自动识别登录失败：%v", e)
	}
	if solvedWith != "image" || sentCode != "7A3f" {
		t.Fatalf("识别流程不完整：image=%q code=%q", solvedWith, sentCode)
	}
	var saved model.UpstreamAccount
	d.First(&saved, acc.ID)
	if saved.State != Online {
		t.Fatalf("状态=%s", saved.State)
	}
}

// 没配识别 API 时不应尝试自动识别，也不会报错，只是转人工。
func TestPasswordSolverSkippedWhenUnconfigured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			t.Error("未配置时不应调用识别接口")
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{"id":"cap-1","img":"data:image/png;base64,AAAA"}}`))
	}))
	defer srv.Close()
	s, e := NewSession(model.UpstreamAccount{ID: 5, Type: "password", IAMBase: srv.URL}, "", srv.Client())
	if e != nil {
		t.Fatal(e)
	}
	challenge, e := (Password{}).SendCode(context.Background(), s)
	if e != nil {
		t.Fatal(e)
	}
	if _, solved, e := (Password{}).SolveCaptcha(context.Background(), s, challenge); solved || e != nil {
		t.Fatalf("未配置时应跳过：solved=%v err=%v", solved, e)
	}
}
