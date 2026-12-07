package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/cache"
)

// systemUpdatePath 是 Watchtower 的 HTTP API：POST /v1/update 触发一次「拉镜像 + 重建容器」。
// 与 new-api 的做法一致：应用只负责下发指令，真正的升级由 sidecar 执行，
// 应用进程随后被重启，所以这里不做任何本地文件替换。
const systemUpdatePath = "/v1/update"

type systemInfo struct {
	Version      string `json:"version"`
	Image        string `json:"image"`
	UpdateMode   string `json:"update_mode"`
	UpdateReady  bool   `json:"update_ready"`
	UpdateReason string `json:"update_reason,omitempty"`
	ServerTime   string `json:"server_time"`
}

// updateReady 判断在线升级是否可用：两个变量都在才算配好。
// 用「在不在」而不是「值是否为默认」来判定，避免 compose 的默认 token 被误判成未配置。
func (s *Server) updateReady() (bool, string) {
	if s.config.WatchtowerURL == "" || s.config.WatchtowerToken == "" {
		return false, "未配置 WATCHTOWER_API_URL / WATCHTOWER_API_TOKEN，请在部署环境启用 Watchtower"
	}
	if s.config.Image == "" {
		return false, "未设置 IMAGE_TAG，无法确定要拉取的镜像"
	}
	// 没有仓库前缀（如 ticket-hub:local）说明是宿主机本地构建的镜像，Watchtower 拉不到。
	if !strings.Contains(s.config.Image, "/") {
		return false, "当前镜像 " + s.config.Image + " 没有仓库地址，在线升级需要指向 ACR/镜像仓库"
	}
	return true, ""
}

func (s *Server) systemInfo(c *gin.Context) {
	ready, reason := s.updateReady()
	mode := "manual"
	if ready {
		mode = "watchtower"
	}
	ok(c, systemInfo{
		Version:      s.config.Version,
		Image:        s.config.Image,
		UpdateMode:   mode,
		UpdateReady:  ready,
		UpdateReason: reason,
		ServerTime:   time.Now().Format(time.RFC3339),
	})
}

// systemUpdate 由超级管理员触发在线升级。
//
// 顺序很重要：预检 → 落审计 → 立即响应 → 异步下发。
// 因为 Watchtower 会 SIGTERM 掉本容器，如果同步等待它返回，客户端很可能拿到空响应，
// 审计也可能来不及提交（实测踩过）。
func (s *Server) systemUpdate(c *gin.Context) {
	ready, reason := s.updateReady()
	if !ready {
		fail(c, 503, "unavailable", reason)
		return
	}
	// 60 秒冷却：避免连点导致反复重建容器。标记带 TTL，Redis 部署下跨重启仍然有效。
	cooldown := "system-update:cooldown"
	if _, err := s.cache.Get(c.Request.Context(), cooldown); err == nil {
		fail(c, 429, "rate_limited", "升级指令已下发，请等待容器重启完成")
		return
	} else if !errors.Is(err, cache.ErrMiss) {
		internal(c)
		return
	}
	// 预检：连不上 Watchtower 就当场报错，而不是让用户等一个永远不来的升级。
	addr, err := watchtowerAddr(s.config.WatchtowerURL)
	if err != nil {
		fail(c, 503, "unavailable", "升级服务地址不正确")
		return
	}
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		slog.Warn("在线升级：连接 Watchtower 失败", "error", err)
		fail(c, 503, "unavailable", "无法连接升级服务，请确认 Watchtower 容器在运行")
		return
	}
	_ = conn.Close()

	u := currentUser(c)
	row := auditEntry(c, u.ID, u.Username, "触发在线升级", s.config.Image)
	if err := s.db.WithContext(c.Request.Context()).Create(&row).Error; err != nil {
		slog.Warn("写升级审计失败", "error", err)
	}
	_ = s.cache.Set(c.Request.Context(), cooldown, "1", 60*time.Second)
	slog.Info("在线升级已下发", "user", u.Username, "image", s.config.Image)
	ok(c, gin.H{"message": "升级指令已下发，容器将在数十秒内重启，请稍后刷新页面"})

	// 响应已写出，再异步下发；否则容器可能在响应刷出前就被停掉。
	go s.triggerUpdate(s.config.WatchtowerURL, s.config.WatchtowerToken)
}

// triggerUpdate 在后台调用 Watchtower 的 /v1/update，失败只记日志（此时用户已收到响应）。
func (s *Server) triggerUpdate(base, token string) {
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+systemUpdatePath, nil)
	if err != nil {
		slog.Warn("在线升级：构造请求失败", "error", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		slog.Warn("在线升级：下发失败", "error", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		slog.Warn("在线升级：Watchtower 返回错误", "status", resp.StatusCode, "body", string(body))
		return
	}
	slog.Info("在线升级：Watchtower 已接受指令")
}

// watchtowerAddr 从 URL 取出 host:port，缺省端口按 scheme 补。
func watchtowerAddr(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("升级服务地址不正确")
	}
	if u.Port() != "" {
		return u.Host, nil
	}
	if u.Scheme == "https" {
		return u.Host + ":443", nil
	}
	return u.Host + ":80", nil
}
