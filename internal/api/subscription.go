package api

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/notifier"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Server) getSubscription(c *gin.Context) {
	var sub model.Subscription
	e := s.db.WithContext(c.Request.Context()).First(&sub, "user_id = ?", currentUser(c).ID).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		sub = model.Subscription{UserID: currentUser(c).ID, Timezone: "Asia/Shanghai", Channels: []string{}, Enabled: true}
	} else if e != nil {
		internal(c)
		return
	}
	var channels []model.Channel
	if e = s.db.WithContext(c.Request.Context()).Where("enabled = ? AND type IN ?", true, []string{"sms_aliyun", "email", "inapp"}).Find(&channels).Error; e != nil {
		internal(c)
		return
	}
	available := []string{}
	seen := map[string]bool{}
	for _, ch := range channels {
		if !seen[ch.Type] {
			available = append(available, ch.Type)
			seen[ch.Type] = true
		}
	}
	ok(c, gin.H{"subscription": sub, "available_channels": available})
}
func (s *Server) putSubscription(c *gin.Context) {
	var sub model.Subscription
	if !bind(c, &sub) {
		return
	}
	sub.UserID = currentUser(c).ID
	sub.UpdatedAt = timeZero()
	if e := notifier.ValidateSubscription(sub); e != nil {
		fail(c, 400, "invalid_request", e.Error())
		return
	}
	for i, typ := range sub.Channels {
		if typ == "sms" {
			typ = "sms_aliyun"
			sub.Channels[i] = typ
		}
		if typ != "sms_aliyun" && typ != "email" && typ != "inapp" {
			fail(c, 400, "invalid_request", "只能选择个人渠道")
			return
		}
		var n int64
		if e := s.db.WithContext(c.Request.Context()).Model(&model.Channel{}).Where("enabled = ? AND type = ?", true, typ).Count(&n).Error; e != nil {
			internal(c)
			return
		}
		if n == 0 {
			fail(c, 400, "invalid_request", "所选渠道未启用")
			return
		}
	}
	if e := s.db.WithContext(c.Request.Context()).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, UpdateAll: true}).Create(&sub).Error; e != nil {
		internal(c)
		return
	}
	ok(c, sub)
}
func (s *Server) putProfile(c *gin.Context) {
	var req struct {
		Phone        string `json:"phone" binding:"max=32"`
		Email        string `json:"email" binding:"omitempty,email,max=254"`
		FeishuOpenID string `json:"feishu_open_id" binding:"max=128"`
	}
	if !bind(c, &req) {
		return
	}
	req.Phone = strings.TrimSpace(req.Phone)
	for i, r := range req.Phone {
		if r < '0' || r > '9' {
			if i != 0 || r != '+' {
				fail(c, 400, "invalid_request", "手机号只允许数字和前导加号")
				return
			}
		}
	}
	u := currentUser(c)
	if e := s.db.WithContext(c.Request.Context()).Model(&model.User{}).Where("id = ?", u.ID).Updates(map[string]any{"phone": req.Phone, "email": req.Email, "feishu_open_id": req.FeishuOpenID}).Error; e != nil {
		internal(c)
		return
	}
	u.Phone, u.Email, u.FeishuOpenID = req.Phone, req.Email, req.FeishuOpenID
	if e := s.autoEnableSubscription(c, u); e != nil {
		internal(c)
		return
	}
	ok(c, u)
}

// autoEnableSubscription 用户保存联系方式之后自动打开个人订阅：
//   - 没有订阅记录 → 新建 enabled=true，渠道按已填的联系方式（有邮箱→email，有手机→sms_aliyun）
//   - 已有订阅但关闭 → 打开，并补齐和联系方式对应的渠道
func (s *Server) autoEnableSubscription(c *gin.Context, u model.User) error {
	if strings.TrimSpace(u.Email) == "" && strings.TrimSpace(u.Phone) == "" {
		return nil
	}
	var sub model.Subscription
	e := s.db.WithContext(c.Request.Context()).First(&sub, "user_id = ?", u.ID).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		sub = model.Subscription{UserID: u.ID, Enabled: true, Timezone: "Asia/Shanghai"}
	} else if e != nil {
		return e
	}
	sub.Enabled = true
	add := func(t string) {
		for _, x := range sub.Channels {
			if x == t {
				return
			}
		}
		sub.Channels = append(sub.Channels, t)
	}
	if strings.TrimSpace(u.Email) != "" {
		add("email")
	}
	if strings.TrimSpace(u.Phone) != "" {
		add("sms_aliyun")
	}
	sub.UpdatedAt = timeZero()
	return s.db.WithContext(c.Request.Context()).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, UpdateAll: true}).Create(&sub).Error
}

// testSubscription 让用户按自己订阅里勾选的提醒渠道发一条测试通知。
// 测试只发本人：Delivery.Test=true → 邮件渠道跳过 CC（真实告警才会抄送华为）。
func (s *Server) testSubscription(c *gin.Context) {
	if s.notify == nil {
		fail(c, 503, "unavailable", "通知服务未启动")
		return
	}
	u := currentUser(c)
	ctx := c.Request.Context()
	var sub model.Subscription
	e := s.db.WithContext(ctx).First(&sub, "user_id = ?", u.ID).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		fail(c, 400, "invalid_request", "请先开启个人订阅并勾选提醒渠道")
		return
	}
	if e != nil {
		internal(c)
		return
	}
	if !sub.Enabled {
		fail(c, 400, "invalid_request", "请先开启个人订阅")
		return
	}
	if len(sub.Channels) == 0 {
		fail(c, 400, "invalid_request", "请先勾选提醒渠道并保存")
		return
	}

	var channels []model.Channel
	if e = s.db.WithContext(ctx).Where("enabled = ? AND type IN ?", true, sub.Channels).Find(&channels).Error; e != nil {
		internal(c)
		return
	}
	byType := map[string][]model.Channel{}
	for _, ch := range channels {
		byType[ch.Type] = append(byType[ch.Type], ch)
	}
	if len(byType) == 0 {
		fail(c, 400, "invalid_request", "所选提醒渠道当前都未启用")
		return
	}
	if _, ok := byType["email"]; ok && u.Email == "" {
		fail(c, 400, "invalid_request", "你的邮箱为空，请先在个人资料里填写邮箱")
		return
	}
	if _, ok := byType["sms_aliyun"]; ok && u.Phone == "" {
		fail(c, 400, "invalid_request", "你的手机号为空，请先在个人资料里填写手机号")
		return
	}

	// 限频：每用户 1 分钟 1 次
	if n, e := s.cache.Incr(ctx, fmt.Sprintf("sub-test:%d", u.ID), time.Minute); e != nil {
		internal(c)
		return
	} else if n > 1 {
		fail(c, 429, "rate_limited", "测试通知太频繁，请稍后再试")
		return
	}

	cfg, e := s.settings(ctx)
	if e != nil {
		internal(c)
		return
	}
	title := "工单中心测试通知"
	ticket := model.Ticket{Title: title, Status: "测试", Kind: "test", Site: "测试机房", UpstreamID: "TEST", Node: "测试", Assignee: "测试", Priority: "normal"}
	vars := notifier.TemplateVariables(ticket, "ticket.created", cfg.PublicURL)
	vars["kind_name"] = "测试类型"
	vars["kind_short"] = "测试类型"
	d := model.Delivery{UserID: u.ID, Title: title, Content: "这是一条测试提醒。", Phone: u.Phone, Email: u.Email, OpenID: u.FeishuOpenID, Variables: vars, Test: true}

	type spec struct {
		channelID   uint
		channelType string
	}
	specs := []spec{{0, "inapp"}} // 站内消息始终兜底
	for _, typ := range sub.Channels {
		if typ == "inapp" {
			continue
		}
		for _, ch := range byType[typ] {
			specs = append(specs, spec{ch.ID, ch.Type})
		}
	}

	var jobs []model.NotifyJob
	e = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, sp := range specs {
			job := model.NotifyJob{DedupeKey: "test:" + randomID(), UserID: u.ID, ChannelID: sp.channelID, ChannelType: sp.channelType, Delivery: d, Status: "pending", NextAttemptAt: s.notify.Now()}
			if e := tx.Create(&job).Error; e != nil {
				return e
			}
			jobs = append(jobs, job)
		}
		return audit(tx, c, "发送订阅测试通知", "")
	})
	if e != nil {
		internal(c)
		return
	}
	for _, job := range jobs {
		if e = s.notify.Queue.Push(ctx, job.ID); e != nil {
			fail(c, 503, "enqueue_failed", "测试任务已保存，等待恢复入队")
			return
		}
	}
	sent := make([]string, 0, len(jobs))
	for _, sp := range specs {
		sent = append(sent, sp.channelType)
	}
	ok(c, gin.H{"queued": len(jobs), "channels": sent})
}
