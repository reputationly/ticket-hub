package notifier

import (
	"net/url"
	"strings"

	"github.com/reputationly/ticket-hub/internal/model"
	"gorm.io/gorm"
)

// UpstreamTicketLink 返回上游工单系统里的详情链接。
// 目前只有 tickethub（Bullbat 代维工单）有已知的页面地址规则：
//
//	{BusinessBase}/ticket-hub/detail/{upstream_id}
//
// 地址基址取自 tickethub 采集器绑定的上游账号（admin 改平台地址后自动跟着变）。
// 其它工单类型 / 没配置地址时返回空串。
func UpstreamTicketLink(db *gorm.DB, kind, upstreamID string) string {
	if kind != "tickethub" || strings.TrimSpace(upstreamID) == "" {
		return ""
	}
	var c model.Collector
	if e := db.Where("kind = ?", kind).First(&c).Error; e != nil || c.UpstreamAccountID == 0 {
		return ""
	}
	var a model.UpstreamAccount
	if e := db.First(&a, c.UpstreamAccountID).Error; e != nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(a.BusinessBase), "/")
	if base == "" {
		return ""
	}
	return base + "/ticket-hub/detail/" + url.PathEscape(upstreamID)
}
