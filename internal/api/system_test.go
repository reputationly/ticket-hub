package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/config"
	"github.com/reputationly/ticket-hub/internal/db"
)

func setupWithConfig(t *testing.T, mutate func(*config.Config)) *fixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	d, err := db.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	sql, _ := d.DB()
	t.Cleanup(func() { _ = sql.Close() })
	if err = db.Bootstrap(d, "admin", testPassword); err != nil {
		t.Fatal(err)
	}
	store := cache.NewMemory()
	t.Cleanup(func() { _ = store.Close() })
	cfg := config.Config{Secret: strings.Repeat("测试", 16), Version: "v9.9.9"}
	if mutate != nil {
		mutate(&cfg)
	}
	return &fixture{New(d, store, cfg), d, store, cfg}
}

func TestSystemInfoReportsConfig(t *testing.T) {
	f := setupWithConfig(t, nil)
	cookie := loginAs(t, f.router, "admin", testPassword)
	w := request(t, f.router, "GET", "/api/admin/system", "", cookie)
	status(t, w, 200)
	var result struct {
		Data systemInfo `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Data.Version != "v9.9.9" {
		t.Fatalf("version=%q", result.Data.Version)
	}
	if result.Data.UpdateReady || result.Data.UpdateMode != "manual" {
		t.Fatalf("未配置 Watchtower 时不应可用：%+v", result.Data)
	}
	if !strings.Contains(result.Data.UpdateReason, "WATCHTOWER") {
		t.Fatalf("应提示缺少哪些变量：%q", result.Data.UpdateReason)
	}
}

func TestSystemUpdateDisabledForLocalImage(t *testing.T) {
	f := setupWithConfig(t, func(c *config.Config) {
		c.Image = "ticket-hub:local" // 本地构建，无仓库地址
		c.WatchtowerURL, c.WatchtowerToken = "http://watchtower:8080", "token"
	})
	cookie := loginAs(t, f.router, "admin", testPassword)
	w := request(t, f.router, "POST", "/api/admin/system/update", "", cookie)
	status(t, w, 503)
	if !strings.Contains(w.Body.String(), "仓库地址") {
		t.Fatalf("提示不明确：%s", w.Body.String())
	}
}

func TestSystemUpdateTriggersWatchtower(t *testing.T) {
	var gotPath, gotAuth string
	hit := make(chan struct{}, 1)
	tower := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"ok":true}`))
		select {
		case hit <- struct{}{}:
		default:
		}
	}))
	defer tower.Close()
	f := setupWithConfig(t, func(c *config.Config) {
		c.Image = "cr.example.com/ticket/hub:v1"
		c.WatchtowerURL, c.WatchtowerToken = tower.URL, "secret-token"
	})
	cookie := loginAs(t, f.router, "admin", testPassword)
	w := request(t, f.router, "POST", "/api/admin/system/update", "", cookie)
	// 响应必须先返回，再异步下发（否则容器被停时客户端拿到空响应）
	status(t, w, 200)
	select {
	case <-hit:
	case <-time.After(3 * time.Second):
		t.Fatal("未向 Watchtower 下发升级指令")
	}
	if gotPath != "/v1/update" || gotAuth != "Bearer secret-token" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	var row struct {
		Action string
		IP     string
	}
	if err := f.db.Raw("select action, ip from audit_logs where action = ?", "触发在线升级").Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Action != "触发在线升级" || row.IP == "" {
		t.Fatalf("升级未写审计：%+v", row)
	}
	// 60 秒内重复下发应被拦住，避免反复重启容器
	w = request(t, f.router, "POST", "/api/admin/system/update", "", cookie)
	status(t, w, 429)
}

func TestSystemEndpointsAdminOnly(t *testing.T) {
	f := setupWithConfig(t, nil)
	admin := loginAs(t, f.router, "admin", testPassword)
	create(t, f, admin, "normal-user", "user")
	user := loginAs(t, f.router, "normal-user", testPassword)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/admin/system"},
		{"POST", "/api/admin/system/update"},
	} {
		w := request(t, f.router, tc.method, tc.path, "", user)
		status(t, w, 403)
	}
}
