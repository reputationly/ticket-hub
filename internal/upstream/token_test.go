package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/reputationly/ticket-hub/internal/model"
)

func TestTokenCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tickethub/external/ticket/list" {
			t.Errorf("路径=%s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Token good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"data":null,"message":"Authorization() invalid"}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"data":[],"message":"success","total":0}`))
	}))
	defer srv.Close()

	good := model.UpstreamAccount{Type: "token", BusinessBase: srv.URL, Token: "good-token"}
	s, _ := NewSession(good, "", srv.Client())
	if e := (Token{}).Check(context.Background(), s); e != nil {
		t.Fatalf("有效 token 应通过：%v", e)
	}

	bad := model.UpstreamAccount{Type: "token", BusinessBase: srv.URL, Token: "bad"}
	s2, _ := NewSession(bad, "", srv.Client())
	if e := (Token{}).Check(context.Background(), s2); !errors.Is(e, ErrSession) {
		t.Fatalf("无效 token 应判会话失效：%v", e)
	}

	// 没有验证码/邮件：直接去 verify
	if _, e := (Token{}).SendCode(context.Background(), s); e != nil {
		t.Fatal(e)
	}
	if e := (Token{}).VerifyCode(context.Background(), s, "", ""); e != nil {
		t.Fatal(e)
	}
}
