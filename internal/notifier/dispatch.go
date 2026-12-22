package notifier

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/collector"
	"github.com/reputationly/ticket-hub/internal/crypto"
	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/queue"
	"github.com/reputationly/ticket-hub/internal/sender"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Service struct {
	DB        *gorm.DB
	Cache     cache.Cache
	Cipher    *crypto.Cipher
	Queue     queue.Queue
	Senders   sender.Registry
	PublicURL func(context.Context) (string, error)
	Now       func() time.Time
}

func New(d *gorm.DB, c cache.Cache, cipher *crypto.Cipher, q queue.Queue, senders sender.Registry) *Service {
	return &Service{DB: d, Cache: c, Cipher: cipher, Queue: q, Senders: senders, Now: time.Now}
}

type target struct {
	user    model.User
	channel model.Channel
	source  string
	group   bool
}

func (s *Service) Dispatch(ctx context.Context, eventID uint) error {
	now := s.Now()
	var jobs []model.NotifyJob
	publicURL := ""
	if s.PublicURL != nil {
		v, e := s.PublicURL(ctx)
		if e != nil {
			return e
		}
		publicURL = v
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var event model.TicketEvent
		if e := tx.First(&event, eventID).Error; e != nil {
			return e
		}
		if event.Dispatched {
			return nil
		}
		var ticket model.Ticket
		if e := json.Unmarshal(event.After, &ticket); e != nil {
			return e
		}
		var rules []model.NotifyRule
		var subs []model.Subscription
		var users []model.User
		var channels []model.Channel
		if e := tx.Where("enabled = ?", true).Order("id ASC").Find(&rules).Error; e != nil {
			return e
		}
		if e := tx.Find(&subs).Error; e != nil {
			return e
		}
		if e := tx.Where("enabled = ?", true).Find(&users).Error; e != nil {
			return e
		}
		if e := tx.Where("enabled = ?", true).Order("id ASC").Find(&channels).Error; e != nil {
			return e
		}
		// 自定义邮箱字段（仅追加到邮件正文，站内/短信不受影响）
		var emailFields []model.EmailField
		if e := tx.Order("id ASC").Find(&emailFields).Error; e != nil {
			return e
		}
		// 邮件收件人配置：主送追加在订阅者之后；抄送放 Cc。
		var emailRecipients []model.EmailRecipient
		if e := tx.Order("id ASC").Find(&emailRecipients).Error; e != nil {
			return e
		}
		// 上游系统（Bullbat）的工单详情链接，模板里可用 {{.UpstreamLink}}
		upstreamLink := UpstreamTicketLink(tx, ticket.Kind, ticket.UpstreamID)
		byUser := map[uint]model.User{}
		bySub := map[uint]model.Subscription{}
		byChannel := map[uint]model.Channel{}
		for _, u := range users {
			byUser[u.ID] = u
		}
		for _, sub := range subs {
			bySub[sub.UserID] = sub
		}
		for _, ch := range channels {
			byChannel[ch.ID] = ch
		}
		targets := map[string]target{}
		mentioned := map[uint]model.User{}
		add := func(userID uint, types []string, source string) {
			u, ok := byUser[userID]
			if !ok {
				return
			}
			sub := bySub[userID]
			quiet := Quiet(sub, now, Urgent(ticket))
			key := fmt.Sprintf("u:%d:c:0", userID)
			if _, ok := targets[key]; !ok {
				targets[key] = target{user: u, channel: model.Channel{Type: "inapp"}, source: source}
			}
			if quiet {
				return
			}
			for _, typ := range types {
				if typ == "sms" {
					typ = "sms_aliyun"
				}
				if typ == "inapp" {
					continue
				}
				if typ == "sms_aliyun" && event.Type != "ticket.created" && !Urgent(ticket) {
					continue
				}
				if typ != "email" && typ != "sms_aliyun" {
					continue
				}
				if typ == "email" && u.Email == "" || typ == "sms_aliyun" && u.Phone == "" {
					continue
				}
				for _, ch := range channels {
					if ch.Type != typ {
						continue
					}
					key := fmt.Sprintf("u:%d:c:%d", userID, ch.ID)
					if _, ok := targets[key]; !ok {
						targets[key] = target{user: u, channel: ch, source: source}
					}
				}
			}
		}
		for _, rule := range rules {
			if !Matches(rule.Conditions, ticket, event) {
				continue
			}
			for _, id := range rule.Actions.UserIDs {
				add(id, rule.Actions.PersonalChannels, rule.Actions.Template)
			}
			for _, id := range rule.Actions.GroupChannelIDs {
				ch, ok := byChannel[id]
				if !ok || ch.Type != "wecom_bot" && ch.Type != "feishu_bot" {
					continue
				}
				key := fmt.Sprintf("g:%d", id)
				if _, ok := targets[key]; !ok {
					targets[key] = target{channel: ch, source: rule.Actions.Template, group: true}
				}
			}
		}
		for _, sub := range subs {
			// 个人订阅只对「新建工单」发通知；状态变更（ticket.status_changed）和字段更新
			// （ticket.updated）只写工单事件时间线，不再触发邮件/站内/短信。
			if !sub.Enabled || event.Type != "ticket.created" {
				continue
			}
			if !Matches(model.Conditions{Kinds: sub.Kinds, Sites: sub.Sites}, ticket, event) {
				continue
			}
			// 订阅没有状态白名单，这里兜底：终态（已完成/已取消…）的工单不再提醒
			if IsTerminalStatus(ticket.Status) {
				continue
			}
			add(sub.UserID, sub.Channels, "")
			if sub.MentionInGroup && !Quiet(sub, now, Urgent(ticket)) {
				if u, ok := byUser[sub.UserID]; ok {
					mentioned[u.ID] = u
				}
			}
		}
		keys := make([]string, 0, len(targets))
		for key := range targets {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		mentionIDs := make([]int, 0, len(mentioned))
		for id := range mentioned {
			mentionIDs = append(mentionIDs, int(id))
		}
		sort.Ints(mentionIDs)
		// 邮件按事件聚合成一封：To = 所有订阅了邮件且填了邮箱的人，Cc = 该邮件渠道的 cc（ops@example.com）。
		// 其它渠道（站内、短信、机器人）仍然按用户×渠道各一条任务。
		emailGroups := map[uint][]target{}
		for _, key := range keys {
			dest := targets[key]
			if dest.channel.Type == "email" {
				emailGroups[dest.channel.ID] = append(emailGroups[dest.channel.ID], dest)
				continue
			}
			content, e := Render(dest.source, ticket, event, publicURL, upstreamLink)
			if e != nil {
				return e
			}
			delivery := model.Delivery{UserID: dest.user.ID, TicketID: ticket.ID, Title: ticket.Title, Content: content, Phone: dest.user.Phone, Email: dest.user.Email, OpenID: dest.user.FeishuOpenID, Variables: TemplateVariables(ticket, event.Type, publicURL)}
			if dest.group {
				for _, id := range mentionIDs {
					u := mentioned[uint(id)]
					if u.Phone != "" {
						delivery.MentionMobiles = append(delivery.MentionMobiles, u.Phone)
					}
					if u.FeishuOpenID != "" {
						delivery.MentionOpenIDs = append(delivery.MentionOpenIDs, u.FeishuOpenID)
					} else {
						name := u.DisplayName
						if name == "" {
							name = u.Username
						}
						delivery.MentionNames = append(delivery.MentionNames, name)
					}
				}
			}
			job := model.NotifyJob{DedupeKey: fmt.Sprintf("e:%d:%s", event.ID, key), EventID: event.ID, UserID: dest.user.ID, ChannelID: dest.channel.ID, ChannelType: dest.channel.Type, Delivery: delivery, Status: "pending", NextAttemptAt: now}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected > 0 {
				jobs = append(jobs, job)
			}
		}
		mailChannelIDs := make([]uint, 0, len(emailGroups))
		for id := range emailGroups {
			mailChannelIDs = append(mailChannelIDs, id)
		}
		sort.Slice(mailChannelIDs, func(i, j int) bool { return mailChannelIDs[i] < mailChannelIDs[j] })
		for _, channelID := range mailChannelIDs {
			dests := emailGroups[channelID]
			seen := map[string]bool{}
			var tos []string
			for _, d := range dests {
				addr := strings.TrimSpace(d.user.Email)
				if addr == "" {
					continue // 没填邮箱的用户不发邮件
				}
				key := strings.ToLower(addr)
				if seen[key] {
					continue
				}
				seen[key] = true
				tos = append(tos, addr)
			}
			// 配置的主送邮箱追加在最后（例如 ops@example.com）
			for _, r := range emailRecipients {
				if r.Kind != "to" {
					continue
				}
				addr := strings.TrimSpace(r.Email)
				if addr == "" {
					continue
				}
				key := strings.ToLower(addr)
				if seen[key] {
					continue
				}
				seen[key] = true
				tos = append(tos, addr)
			}
			if len(tos) == 0 {
				continue
			}
			ccs := make([]string, 0)
			for _, r := range emailRecipients {
				if r.Kind != "cc" {
					continue
				}
				addr := strings.TrimSpace(r.Email)
				if addr == "" {
					continue
				}
				key := strings.ToLower(addr)
				if seen[key] {
					continue
				}
				seen[key] = true
				ccs = append(ccs, addr)
			}
			content, e := Render(dests[0].source, ticket, event, publicURL, upstreamLink)
			if e != nil {
				return e
			}
			content = AppendEmailFields(content, emailFields)
			delivery := model.Delivery{TicketID: ticket.ID, Title: ticket.Title, Content: content, Email: strings.Join(tos, ", "), Cc: ccs, Variables: TemplateVariables(ticket, event.Type, publicURL)}
			job := model.NotifyJob{DedupeKey: fmt.Sprintf("e:%d:mail:%d", event.ID, channelID), EventID: event.ID, ChannelID: channelID, ChannelType: "email", Delivery: delivery, Status: "pending", NextAttemptAt: now}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected > 0 {
				jobs = append(jobs, job)
			}
		}
		return tx.Model(&model.TicketEvent{}).Where("id = ?", event.ID).Update("dispatched", true).Error
	})
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if e := s.Queue.Push(ctx, job.ID); e != nil {
			return e
		}
	}
	return nil
}

// TemplateVariables 是所有渠道模板变量的唯一来源：短信模板映射、邮件模板、渠道测试都从这里取，
// 避免某条链路漏字段（曾出现过测试接口缺 kind_name 导致短信发送失败）。
func TemplateVariables(t model.Ticket, eventType, publicURL string) map[string]string {
	return map[string]string{
		"title":     t.Title,
		"status":    t.Status,
		"kind":      t.Kind,
		"kind_name": collector.Name(t.Kind),
		// kind_short：去掉「工单」后缀的短名（代维工单→代维），给「您有新的${kind_name}工单」这类已审核模板用，避免「代维工单工单」
		"kind_short":  strings.TrimSuffix(collector.Name(t.Kind), "工单"),
		"site":        t.Site,
		"upstream_id": t.UpstreamID,
		"node":        t.Node,
		"assignee":    t.Assignee,
		"priority":    t.Priority,
		"event":       eventType,
		"link":        TemplateLink(publicURL, t.ID),
	}
}

func TemplateLink(publicURL string, id uint) string {
	return fmt.Sprintf("%s/tickets/%d", strings.TrimRight(publicURL, "/"), id)
}
