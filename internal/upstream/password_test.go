package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reputationly/ticket-hub/internal/model"
)

func TestPasswordAuthenticator(t *testing.T) {
	var loginBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/gateway/captcha":
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"cap-1","img":"data:image/png;base64,AAAA"}}`))
		case "/api/gateway/login":
			_ = json.NewDecoder(r.Body).Decode(&loginBody)
			http.SetCookie(w, &http.Cookie{Name: "Token", Value: "session-token", Path: "/"})
			_, _ = w.Write([]byte(`{"success":true,"result":{"ID":3,"Username":"u"},"msg":"success"}`))
		case "/api/gateway/getUserInfo":
			if c, e := r.Cookie("Token"); e != nil || c.Value != "session-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"result":{"ID":3}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	acc := model.UpstreamAccount{ID: 9, Type: "password", IAMBase: srv.URL, Username: "account@example.com", Password: "secret"}
	s, e := NewSession(acc, "", srv.Client())
	if e != nil {
		t.Fatal(e)
	}
	id, e := Password{}.SendCode(context.Background(), s)
	if e != nil || id != "cap-1" {
		t.Fatalf("captcha id=%q err=%v", id, e)
	}
	if img, ok := Captcha(9); !ok || img == "" {
		t.Fatal("验证码图片未暂存，界面无法展示")
	}
	if e = (Password{}).VerifyCode(context.Background(), s, id, "73H9"); e != nil {
		t.Fatal(e)
	}
	captcha, _ := loginBody["captcha"].(map[string]any)
	if loginBody["username"] != "account@example.com" || loginBody["password"] != "secret" ||
		captcha["id"] != "cap-1" || captcha["code"] != "73H9" {
		t.Fatalf("登录请求不符：%+v", loginBody)
	}
	if e = (Password{}).Check(context.Background(), s); e != nil {
		t.Fatalf("登录后检查失败：%v", e)
	}
	// 无会话时应判定失效
	empty, _ := NewSession(acc, "", srv.Client())
	if e = (Password{}).Check(context.Background(), empty); e != ErrSession {
		t.Fatalf("空会话未判定失效：%v", e)
	}
}

func TestPasswordRejectsWrongCaptcha(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"result":null,"msg":"code is wrong","code":"10001"}`))
	}))
	defer srv.Close()
	s, _ := NewSession(model.UpstreamAccount{Type: "password", IAMBase: srv.URL}, "", srv.Client())
	e := Password{}.VerifyCode(context.Background(), s, "cap", "0000")
	if e == nil || !strings.Contains(e.Error(), "验证码") {
		t.Fatalf("错误=%v", e)
	}
}
