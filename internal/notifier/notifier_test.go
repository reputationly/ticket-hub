package notifier

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/crypto"
	"github.com/reputationly/ticket-hub/internal/db"
	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/queue"
	"github.com/reputationly/ticket-hub/internal/sender"
	"github.com/reputationly/ticket-hub/internal/ticket"
	"gorm.io/gorm"
)

func setup(t *testing.T) (*Service, *queue.Memory) {
	t.Helper()
	d, e := db.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	sql, _ := d.DB()
	t.Cleanup(func() { sql.Close() })
	store := cache.NewMemory()
	t.Cleanup(func() { store.Close() })
	cipher, _ := crypto.New(strings.Repeat("s", 32))
	q := queue.NewMemory()
	t.Cleanup(func() { q.Close() })
	s := New(d, store, cipher, q, sender.New(d, store, sender.Options{}))
	return s, q
}
func create(t *testing.T, d *gorm.DB, rows ...any) {
	t.Helper()
	for _, row := range rows {
		if e := d.Create(row).Error; e != nil {
			t.Fatal(e)
		}
	}
}
func event(t *testing.T, s *Service, input model.Ticket) *model.TicketEvent {
	t.Helper()
	ts := &ticket.Service{DB: s.DB, Cache: s.Cache}
	_, ev, e := ts.Upsert(context.Background(), input)
	if e != nil {
		t.Fatal(e)
	}
	return ev
}

func testDispatch(t *testing.T, s *Service) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 23, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.PublicURL = func(context.Context) (string, error) { return "https://tickets.example", nil }
	u1 := model.User{Username: "quiet", PasswordHash: "test", Enabled: true, Phone: "13800000001", Email: "quiet@example.com"}
	u2 := model.User{Username: "active", PasswordHash: "test", Enabled: true, Phone: "13800000002", Email: "active@example.com", FeishuOpenID: "ou_test"}
	create(t, s.DB, &u1, &u2)
	email := model.Channel{Type: "email", Name: "邮件", Enabled: true}
	bot := model.Channel{Type: "wecom_bot", Name: "群", Enabled: true}
	create(t, s.DB, &email, &bot)
	sub1 := model.Subscription{UserID: u1.ID, Enabled: true, Kinds: []string{"repair"}, Channels: []string{"email"}, QuietStart: "22:00", QuietEnd: "07:00", Timezone: "UTC", MentionInGroup: true}
	sub2 := model.Subscription{UserID: u2.ID, Enabled: true, Kinds: []string{"repair"}, Channels: []string{"email"}, MentionInGroup: true}
	create(t, s.DB, &sub1, &sub2)
	for i := 0; i < 2; i++ {
		create(t, s.DB, &model.NotifyRule{Name: "规则", Enabled: true, Conditions: model.Conditions{Kinds: []string{"repair"}, Statuses: []string{"待领"}, Sites: []string{"北京"}, Keyword: "设备", EventTypes: []string{"ticket.created"}}, Actions: model.RuleActions{UserIDs: []uint{u1.ID, u2.ID}, GroupChannelIDs: []uint{bot.ID, bot.ID}, PersonalChannels: []string{"email"}, Template: "{{.Ticket.Title}} {{.Link}}"}})
	}
	ev := event(t, s, model.Ticket{Kind: "repair", UpstreamID: "A", Title: "设备维修", Status: "待领", Site: "北京"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var jobs []model.NotifyJob
	if e := s.DB.Where("event_id = ?", ev.ID).Find(&jobs).Error; e != nil {
		t.Fatal(e)
	}
	if len(jobs) != 4 {
		t.Fatalf("去重及免打扰结果错误：%+v", jobs)
	}
	for _, job := range jobs {
		if job.UserID == u1.ID && job.ChannelType != "inapp" {
			t.Fatal("免打扰仍发外部消息")
		}
		if job.ChannelID == bot.ID {
			if len(job.Delivery.MentionMobiles) != 1 || job.Delivery.MentionMobiles[0] != u2.Phone {
				t.Fatal(job.Delivery)
			}
		}
		if !strings.Contains(job.Delivery.Content, "/tickets/") {
			t.Fatal(job.Delivery.Content)
		}
	}
	quietCount := 0
	for _, job := range jobs {
		if job.UserID == u1.ID && job.ChannelType == "inapp" {
			quietCount++
		}
	}
	if quietCount != 1 {
		t.Fatal("站内兜底不应被免打扰丢弃")
	}
	ev2 := event(t, s, model.Ticket{Kind: "unmatched", UpstreamID: "B", Title: "无匹配"})
	if e := s.Dispatch(ctx, ev2.ID); e != nil {
		t.Fatal(e)
	}
	var n int64
	s.DB.Model(&model.NotifyJob{}).Where("event_id = ?", ev2.ID).Count(&n)
	if n != 0 {
		t.Fatal(n)
	}
	t.Log("规则匹配、订阅合并、用户/渠道与群去重、免打扰和站内兜底验证完成")
}
func TestDispatch(t *testing.T) { s, _ := setup(t); testDispatch(t, s) }
func TestPGDispatch(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 TEST_PG_DSN")
	}
	d, e := db.Open("postgres", dsn)
	if e != nil {
		t.Fatal(e)
	}
	sql, _ := d.DB()
	defer sql.Close()
	tx := d.Begin()
	defer tx.Rollback()
	store := cache.NewMemory()
	defer store.Close()
	cipher, _ := crypto.New(strings.Repeat("s", 32))
	q := queue.NewMemory()
	defer q.Close()
	s := New(tx, store, cipher, q, nil)
	testDispatch(t, s)
}
func TestQuietAndMatch(t *testing.T) {
	sub := model.Subscription{QuietStart: "22:00", QuietEnd: "07:00", Timezone: "Asia/Shanghai"}
	for _, tc := range []struct {
		hour, minute int
		want         bool
	}{{21, 59, false}, {22, 0, true}, {23, 0, true}, {0, 0, true}, {6, 59, true}, {7, 0, false}, {12, 0, false}} {
		loc, _ := time.LoadLocation("Asia/Shanghai")
		if got := Quiet(sub, time.Date(2026, 1, 1, tc.hour, tc.minute, 0, 0, loc), false); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	sub.UrgentBypass = true
	if Quiet(sub, time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC), true) {
		t.Fatal("紧急突破失败")
	}
	sub.QuietStart = ""
	sub.QuietEnd = ""
	if Quiet(sub, time.Now(), false) {
		t.Fatal("空时段不应免打扰")
	}
	for _, invalid := range []model.Subscription{{QuietStart: "22:00"}, {QuietStart: "25:00", QuietEnd: "07:00"}, {Timezone: "bad/zone"}} {
		if ValidateSubscription(invalid) == nil {
			t.Fatal(invalid)
		}
	}
	ticket := model.Ticket{Kind: "repair", Status: "待领", Site: "北京", Title: "测试工单"}
	ev := model.TicketEvent{Type: "ticket.created"}
	for _, condition := range []model.Conditions{{Kinds: []string{"other"}}, {Statuses: []string{"完成"}}, {Sites: []string{"上海"}}, {Keyword: "不存在"}, {EventTypes: []string{"ticket.updated"}}} {
		if Matches(condition, ticket, ev) {
			t.Fatal(condition)
		}
	}
	if !Matches(model.Conditions{}, ticket, ev) {
		t.Fatal("空条件应匹配")
	}
}
func TestTemplate(t *testing.T) {
	ticket := model.Ticket{ID: 9, Title: "工单", Status: "待领"}
	out, e := Render("", ticket, model.TicketEvent{Type: "ticket.created"}, "https://example.com/")
	if e != nil || !strings.Contains(out, "https://example.com/tickets/9") || !strings.Contains(out, "工单编号") {
		t.Fatal(out, e)
	}
	for _, source := range []string{"{{", "{{.Missing}}", strings.Repeat("字", 20000)} {
		if _, e = Render(source, ticket, model.TicketEvent{}, ""); e == nil {
			t.Fatal("模板错误未返回")
		}
	}
}
func TestWorkerRetryRateAndRecovery(t *testing.T) {
	s, q := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	ch, e := sender.Prepare(s.Cipher, model.Channel{Type: "sms_aliyun", Name: "短信", Enabled: true, Config: map[string]any{"access_key_id": "local-id", "access_key_secret": "local-secret", "sign_name": "测试", "template_code": "SMS_1"}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	create(t, s.DB, &ch)
	calls := 0
	s.Senders["sms_aliyun"] = sender.Func(func(context.Context, model.Channel, model.Delivery, uint) error { calls++; return nil })
	jobs := []model.NotifyJob{{DedupeKey: "rate1", ChannelID: ch.ID, ChannelType: ch.Type, Delivery: model.Delivery{Phone: "13800000000"}, Status: "pending", NextAttemptAt: now}, {DedupeKey: "rate2", ChannelID: ch.ID, ChannelType: ch.Type, Delivery: model.Delivery{Phone: "13800000000"}, Status: "pending", NextAttemptAt: now}}
	create(t, s.DB, &jobs)
	for _, job := range jobs {
		if e = s.Process(ctx, job.ID); e != nil {
			t.Fatal(e)
		}
	}
	var delayed model.NotifyJob
	s.DB.First(&delayed, jobs[1].ID)
	if delayed.Status != "pending" || delayed.Retries != 0 || !delayed.NextAttemptAt.Equal(now.Add(time.Minute)) || calls != 1 {
		t.Fatal(delayed, calls)
	}
	now = now.Add(time.Minute)
	if e = s.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	readCtx, readCancel := context.WithTimeout(ctx, time.Second)
	queued, e := q.Pop(readCtx)
	readCancel()
	if e != nil || queued.JobID != delayed.ID {
		t.Fatal("限频任务未重新入队", queued, e)
	}
	if e = s.Process(ctx, delayed.ID); e != nil {
		t.Fatal(e)
	}
	s.DB.First(&delayed, delayed.ID)
	if delayed.Status != "sent" || calls != 2 {
		t.Fatal(delayed, calls)
	}
	if e = s.Process(ctx, delayed.ID); e != nil || calls != 2 {
		t.Fatal("重复队列消息重复发送", e, calls)
	}
	inapp := model.NotifyJob{DedupeKey: "retry", ChannelType: "inapp", Delivery: model.Delivery{UserID: 1}, Status: "pending", NextAttemptAt: now}
	create(t, s.DB, &inapp)
	s.Senders["inapp"] = sender.Func(func(context.Context, model.Channel, model.Delivery, uint) error {
		return errors.New("本地模拟失败")
	})
	for i := 0; i < 5; i++ {
		if e = s.Process(ctx, inapp.ID); e != nil {
			t.Fatal(e)
		}
		s.DB.First(&inapp, inapp.ID)
		if i < 4 {
			if inapp.Status != "pending" || inapp.Retries != i+1 || !inapp.NextAttemptAt.Equal(now.Add(RetryDelays[i])) {
				t.Fatal(i, inapp)
			}
			now = inapp.NextAttemptAt
		} else if inapp.Status != "failed" || inapp.Attempts != 5 || inapp.LastError != "本地模拟失败" {
			t.Fatal(inapp)
		}
	}
	expired := now.Add(-time.Minute)
	pending := model.NotifyJob{DedupeKey: "recover", ChannelType: "inapp", Status: "processing", LeaseUntil: &expired, NextAttemptAt: now}
	create(t, s.DB, &pending)
	if e = s.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	item, e := q.Pop(deadline)
	if e != nil || item.JobID != pending.ID {
		t.Fatal(item, e)
	}
	s.Senders["inapp"] = sender.Func(func(context.Context, model.Channel, model.Delivery, uint) error { return nil })
	if e = s.Process(ctx, item.JobID); e != nil {
		t.Fatal(e)
	}
	s.DB.First(&pending, pending.ID)
	if pending.Status != "sent" {
		t.Fatal(pending)
	}
	if e = s.Resend(ctx, inapp.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.Process(ctx, inapp.ID); e != nil {
		t.Fatal(e)
	}
	s.DB.First(&inapp, inapp.ID)
	if inapp.Status != "sent" {
		t.Fatal(inapp)
	}
	t.Log("短信限频不丢弃、延迟重入队、四次重试、过期任务恢复与重发验证完成")
}
func TestRateBots(t *testing.T) {
	s, _ := setup(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		kind  string
		count int
	}{{"wecom_bot", 20}, {"feishu_bot", 5}} {
		ch := model.Channel{Type: tc.kind, Config: map[string]any{"webhook": "https://example.com/" + tc.kind}}
		for i := 0; i < tc.count; i++ {
			if delay, e := s.Allow(context.Background(), ch, model.Delivery{}, now); e != nil || delay != 0 {
				t.Fatal(delay, e)
			}
		}
		if delay, e := s.Allow(context.Background(), ch, model.Delivery{}, now); e != nil || delay <= 0 {
			t.Fatal(delay, e)
		}
	}
}
func TestDispatchTemplateFailure(t *testing.T) {
	s, _ := setup(t)
	create(t, s.DB, &model.User{ID: 1, Username: "u", PasswordHash: "test", Enabled: true}, &model.NotifyRule{Name: "坏模板", Enabled: true, Actions: model.RuleActions{UserIDs: []uint{1}, Template: "{{.Missing}}"}})
	ev := event(t, s, model.Ticket{Kind: "repair", UpstreamID: "bad", Title: "工单"})
	if e := s.Dispatch(context.Background(), ev.ID); e == nil {
		t.Fatal("模板错误未传播")
	}
	var persisted model.TicketEvent
	s.DB.First(&persisted, ev.ID)
	var n int64
	s.DB.Model(&model.NotifyJob{}).Count(&n)
	if persisted.Dispatched || n != 0 {
		data, _ := json.Marshal(persisted)
		t.Fatal(string(data), n)
	}
}

// 模板变量是短信/邮件模板映射的依据，字段缺失会直接导致发送失败，这里锁住键集合。
func TestTemplateVariablesKeys(t *testing.T) {
	vars := TemplateVariables(model.Ticket{ID: 7, Title: "链路恢复｜A<>B", Status: "进行中", Kind: "link_recovery", Site: "IDC-SAMPLE-01", UpstreamID: "3826377476", Node: "故障诊断", Assignee: "sample.user", Priority: "normal"}, "ticket.created", "https://ticket.example.com")
	for _, key := range []string{"title", "status", "kind", "kind_name", "site", "upstream_id", "node", "assignee", "priority", "event", "link"} {
		if v, ok := vars[key]; !ok {
			t.Fatalf("缺少变量 %q", key)
		} else if v == "" && key != "link" && key != "node" {
			t.Fatalf("变量 %q 为空", key)
		}
	}
	// 短信里要中文类型名，不是英文代号
	if vars["kind_short"] != "链路恢复" {
		t.Fatalf("kind_short=%q", vars["kind_short"])
	}
	if vars["kind"] != "link_recovery" || vars["kind_name"] != "链路恢复" {
		t.Fatalf("kind=%q kind_name=%q", vars["kind"], vars["kind_name"])
	}
	if vars["link"] != "https://ticket.example.com/tickets/7" {
		t.Fatalf("link=%q", vars["link"])
	}
}

// 告警邮件模板的富字段：tickethub 原始数据摊平成 .Fields.*，可读且不会 missingkey 报错。
func TestTemplateFieldsForTickethub(t *testing.T) {
	tk := model.Ticket{ID: 9, Kind: "tickethub", UpstreamID: "3", Title: "cloud53-950｜GPU ...", Status: "待处理", Site: "IDC-SAMPLE-01",
		Raw: json.RawMessage(`{"sn":"S1","product":"cloud53-950","model":"default","idc":"IDC-SAMPLE-01","rack":"R-01","u_position":"28","creator":"creator@example.com","operator":"operator@example.com","create_time":1796636128,"fault_points":[{"type":"GPU","detail":"Clock Downclocking","slot":"GPU","desc":"test","sn":"FS1","pn":"FP1","manufacturer":"FM1"}]}`)}
	out, e := Render("{{.Fields.sn}}|{{.Fields.fault_type}}|{{.Fields.fault_detail}}|{{.Fields.fault_slot}}|{{.Fields.fault_desc}}|{{.Fields.fault_sn}}|{{.Fields.fault_pn}}|{{.Fields.fault_manufacturer}}|{{.Fields.creator}}|{{.KindName}}|{{.EventName}}",
		tk, model.TicketEvent{Type: "ticket.created"}, "https://ticket.example.com")
	if e != nil {
		t.Fatal(e)
	}
	want := "S1|GPU|Clock Downclocking|GPU|test|FS1|FP1|FM1|creator@example.com|代维工单|新建工单"
	if out != want {
		t.Fatalf("模板输出=%q\n期望=%q", out, want)
	}

	// create_time 是 Unix 秒，应转成可读时间并保留 _ts
	out2, e := Render("{{.Fields.create_time}}|{{.Fields.create_time_ts}}", tk, model.TicketEvent{Type: "ticket.created"}, "")
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out2, "|1796636128") || strings.Contains(out2, "|") == false || strings.HasPrefix(out2, "1796636128") {
		t.Fatalf("create_time 未格式化：%q", out2)
	}

	// 其它类型没有这些字段也不能报错（空串）
	other := model.Ticket{ID: 1, Kind: "link_recovery", Title: "链路恢复", Status: "进行中"}
	if _, e = Render("{{.Fields.sn}}{{.Fields.fault_detail}}{{.Fields.creator}}", other, model.TicketEvent{Type: "ticket.created"}, ""); e != nil {
		t.Fatalf("缺字段的工单不应报错：%v", e)
	}
}

// 详细模板的附加字段：全部故障点、维修记录、操作日志。
func TestTemplateExtraFields(t *testing.T) {
	tk := model.Ticket{ID: 9, Kind: "tickethub", UpstreamID: "3", Title: "T", Status: "待处理",
		Raw: json.RawMessage(`{"fault_points":[{"type":"GPU","detail":"Clock Downclocking","slot":"GPU","desc":"test"},{"type":"NIC","detail":"Link down","slot":"eth0"}],"repair_records":[{"detail":"更换网线","create_time":1796636192,"operator":"alto"}],"ticket_logs":[{"operate_type":"create","detail":"create ticket","operator":"cre@example.com","create_time":1796636128}]}`)}
	out, e := Render("{{.Fields.fault_count}}|{{.Fields.faults}}|{{.Fields.repair_records}}|{{.Fields.ticket_logs}}", tk, model.TicketEvent{Type: "ticket.created"}, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"2|", "1. GPU - Clock Downclocking（槽位 GPU）：test", "2. NIC - Link down（槽位 eth0）", "alto：更换网线", "create cre@example.com：create ticket"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺 %q：\n%s", want, out)
		}
	}
}

// 订阅默认开启、条件留空（全部）时：终态（已完成）工单不应再触发订阅通知。
func TestSubscriptionSkipsTerminalStatus(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Now
	s.PublicURL = func(context.Context) (string, error) { return "", nil }
	u := model.User{Username: "ops", PasswordHash: "x", Enabled: true, Email: "ops@example.com"}
	create(t, s.DB, &u)
	email := model.Channel{Type: "email", Name: "邮件", Enabled: true}
	create(t, s.DB, &email)
	create(t, s.DB, &model.Subscription{UserID: u.ID, Enabled: true, Channels: []string{"email"}})

	ev := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "T1", Title: "已完成单", Status: "已完成"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var n int64
	s.DB.Model(&model.NotifyJob{}).Count(&n)
	if n != 0 {
		t.Fatalf("终态不应通知，jobs=%d", n)
	}

	ev2 := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "T2", Title: "新单", Status: "待处理"})
	if e := s.Dispatch(ctx, ev2.ID); e != nil {
		t.Fatal(e)
	}
	s.DB.Model(&model.NotifyJob{}).Count(&n)
	if n == 0 {
		t.Fatal("活跃状态应产生订阅通知")
	}
}

// 邮件聚合：多个订阅了邮件的用户 → 一个事件只生成一封邮件任务，
// To = 所有有邮箱的订阅者（没填邮箱的不在）；站内消息仍按人。
func TestEmailAggregatedPerEvent(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).Local
	s.PublicURL = func(context.Context) (string, error) { return "https://t.example.com", nil }
	u1 := model.User{Username: "u1", PasswordHash: "x", Enabled: true, Email: "u1@example.com", Phone: "13800000001"}
	u2 := model.User{Username: "u2", PasswordHash: "x", Enabled: true, Email: "u2@example.com", Phone: "13800000002"}
	u3 := model.User{Username: "u3", PasswordHash: "x", Enabled: true, Phone: "13800000003"}
	create(t, s.DB, &u1, &u2, &u3)
	create(t, s.DB, &model.Channel{Type: "email", Name: "邮件", Enabled: true, Config: map[string]any{"host": "smtp.example.com", "port": "465", "tls": "ssl", "cc": "ops@example.com"}})
	for _, u := range []model.User{u1, u2, u3} {
		create(t, s.DB, &model.Subscription{UserID: u.ID, Enabled: true, Channels: []string{"email"}})
	}
	ev := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "AGG-1", Title: "新单", Status: "待处理"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var mails []model.NotifyJob
	s.DB.Where("channel_type = ?", "email").Find(&mails)
	if len(mails) != 1 {
		t.Fatalf("应只有一封聚合邮件，实际 %d", len(mails))
	}
	to := mails[0].Delivery.Email
	if !strings.Contains(to, "u1@example.com") || !strings.Contains(to, "u2@example.com") || strings.Contains(to, "u3") {
		t.Fatalf("To 不对：%q", to)
	}
	var inapp int64
	s.DB.Model(&model.NotifyJob{}).Where("channel_type = ?", "inapp").Count(&inapp)
	if inapp != 3 {
		t.Fatalf("站内消息仍按人发：%d", inapp)
	}

	// u2 取消订阅 → 下一单的 To 里不再有 u2
	s.DB.Model(&model.Subscription{}).Where("user_id = ?", u2.ID).Update("enabled", false)
	ev2 := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "AGG-2", Title: "第二单", Status: "待处理"})
	if e := s.Dispatch(ctx, ev2.ID); e != nil {
		t.Fatal(e)
	}
	var mails2 []model.NotifyJob
	s.DB.Where("channel_type = ? AND event_id = ?", "email", ev2.ID).Find(&mails2)
	if len(mails2) != 1 || strings.Contains(mails2[0].Delivery.Email, "u2@example.com") || !strings.Contains(mails2[0].Delivery.Email, "u1@example.com") {
		t.Fatalf("取消订阅后 To 不对：%+v", mails2)
	}
}

// 个人订阅只在「新建工单」时通知：状态变更、字段更新都不再发通知（方案 A）。
func TestSubscriptionOnlyNotifiesCreated(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Now
	s.PublicURL = func(context.Context) (string, error) { return "", nil }
	u := model.User{Username: "onlynew", PasswordHash: "x", Enabled: true, Email: "onlynew@example.com"}
	create(t, s.DB, &u)
	create(t, s.DB, &model.Channel{Type: "email", Name: "邮件", Enabled: true})
	create(t, s.DB, &model.Subscription{UserID: u.ID, Enabled: true, Channels: []string{"email"}})

	tk := model.Ticket{Kind: "tickethub", UpstreamID: "ONLY-1", Title: "新单", Status: "待维修"}
	ev := event(t, s, tk)
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var n1 int64
	s.DB.Model(&model.NotifyJob{}).Where("event_id = ?", ev.ID).Count(&n1)
	if n1 == 0 {
		t.Fatal("新建工单应通知")
	}

	tk.Status = "维修中"
	ev2 := event(t, s, tk)
	if ev2.Type != "ticket.status_changed" {
		t.Fatalf("事件类型=%s", ev2.Type)
	}
	if e := s.Dispatch(ctx, ev2.ID); e != nil {
		t.Fatal(e)
	}
	var n2 int64
	s.DB.Model(&model.NotifyJob{}).Where("event_id = ?", ev2.ID).Count(&n2)
	if n2 != 0 {
		t.Fatalf("状态变更不应再通知，jobs=%d", n2)
	}

	tk.Title = "新标题"
	ev3 := event(t, s, tk)
	if ev3.Type != "ticket.updated" {
		t.Fatalf("事件类型=%s", ev3.Type)
	}
	if e := s.Dispatch(ctx, ev3.ID); e != nil {
		t.Fatal(e)
	}
	var n3 int64
	s.DB.Model(&model.NotifyJob{}).Where("event_id = ?", ev3.ID).Count(&n3)
	if n3 != 0 {
		t.Fatalf("字段更新不应再通知，jobs=%d", n3)
	}
}

// 自定义邮箱字段：附加到邮件正文末尾；管理员修改字段名/内容后新邮件体现；站内消息不受影响。
func TestEmailAppendsCustomFields(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Now
	s.PublicURL = func(context.Context) (string, error) { return "https://t.example.com", nil }
	u := model.User{Username: "mailuser", PasswordHash: "x", Enabled: true, Email: "mailuser@example.com"}
	create(t, s.DB, &u)
	create(t, s.DB, &model.Channel{Type: "email", Name: "邮件", Enabled: true})
	create(t, s.DB, &model.Subscription{UserID: u.ID, Enabled: true, Channels: []string{"email"}})
	f1 := model.EmailField{Name: "自定义字段A", Value: "值A"}
	f2 := model.EmailField{Name: "自定义字段B", Value: "值B"}
	create(t, s.DB, &f1, &f2)

	ev := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "EF-1", Title: "自定义字段测试", Status: "待维修"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var mails []model.NotifyJob
	s.DB.Where("channel_type = ? AND event_id = ?", "email", ev.ID).Find(&mails)
	if len(mails) != 1 {
		t.Fatalf("邮件任务=%d", len(mails))
	}
	content := mails[0].Delivery.Content
	if !strings.Contains(content, "自定义字段A：值A") || !strings.Contains(content, "自定义字段B：值B") {
		t.Fatalf("新邮件未包含自定义字段：%s", content)
	}
	var inapp model.NotifyJob
	s.DB.Where("channel_type = ? AND event_id = ?", "inapp", ev.ID).First(&inapp)
	if strings.Contains(inapp.Delivery.Content, "自定义字段A") {
		t.Fatal("站内消息不应包含自定义邮箱字段")
	}

	// 管理员改字段名和内容 → 下一封邮件用新值（顺序仍按 id）
	s.DB.Model(&model.EmailField{}).Where("id = ?", f1.ID).Updates(map[string]any{"name": "自定义字段A改", "value": "值A改"})
	s.DB.Model(&model.EmailField{}).Where("id = ?", f2.ID).Updates(map[string]any{"value": "值B改"})
	ev2 := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "EF-2", Title: "自定义字段测试2", Status: "待维修"})
	if e := s.Dispatch(ctx, ev2.ID); e != nil {
		t.Fatal(e)
	}
	var mails2 []model.NotifyJob
	s.DB.Where("channel_type = ? AND event_id = ?", "email", ev2.ID).Find(&mails2)
	if len(mails2) != 1 {
		t.Fatalf("第二封邮件任务=%d", len(mails2))
	}
	c2 := mails2[0].Delivery.Content
	if !strings.Contains(c2, "自定义字段A改：值A改") || !strings.Contains(c2, "自定义字段B：值B改") || strings.Contains(c2, "自定义字段A：值A") {
		t.Fatalf("修改后邮件内容没更新：%s", c2)
	}
}

// 上游 Bullbat 工单链接：tickethub 用绑定账号的 business_base 拼 /ticket-hub/detail/<id>
func TestUpstreamTicketLink(t *testing.T) {
	s, _ := setup(t)
	acc := model.UpstreamAccount{Name: "Bullbat", Type: "token", BusinessBase: "http://10.0.0.8:65301/"}
	create(t, s.DB, &acc)
	create(t, s.DB, &model.Collector{Kind: "tickethub", Name: "代维工单", Enabled: true, UpstreamAccountID: acc.ID})
	if got := UpstreamTicketLink(s.DB, "tickethub", "5"); got != "http://10.0.0.8:65301/ticket-hub/detail/5" {
		t.Fatalf("link=%q", got)
	}
	if got := UpstreamTicketLink(s.DB, "link_recovery", "5"); got != "" {
		t.Fatalf("非 tickethub 不应有链接：%q", got)
	}
}

// 默认模板在「工单链接」下面显示 Bullbat 系统链接；没有上游链接时不显示这一行。
func TestDefaultTemplateBullbatLinkLine(t *testing.T) {
	tk := model.Ticket{ID: 9, Kind: "tickethub", UpstreamID: "5", Title: "工单", Status: "待维修"}
	ul := "http://180.184.100.248:65301/ticket-hub/detail/5"
	out, e := Render("", tk, model.TicketEvent{Type: "ticket.created"}, "https://t.example.com", ul)
	if e != nil {
		t.Fatal(e)
	}
	want := "工单链接：https://t.example.com/tickets/9\nBullbat系统链接：" + ul + "\n当前状态：待维修"
	if !strings.Contains(out, want) {
		t.Fatalf("Bullbat 链接位置不对：\n%s", out)
	}
	out2, e := Render("", tk, model.TicketEvent{Type: "ticket.created"}, "https://t.example.com")
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(out2, "Bullbat系统链接") {
		t.Fatalf("没有链接时不应显示该行：\n%s", out2)
	}
}

// dispatch 会把 tickethub 采集器绑定的上游账号地址拼出的 Bullbat 链接填进模板。
func TestDispatchIncludesUpstreamLink(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Now
	s.PublicURL = func(context.Context) (string, error) { return "https://t.example.com", nil }
	u := model.User{Username: "linkuser", PasswordHash: "x", Enabled: true, Email: "linkuser@example.com"}
	create(t, s.DB, &u)
	create(t, s.DB, &model.Channel{Type: "email", Name: "邮件", Enabled: true})
	create(t, s.DB, &model.Subscription{UserID: u.ID, Enabled: true, Channels: []string{"email"}})
	acc := model.UpstreamAccount{Name: "Bullbat", Type: "token", BusinessBase: "http://180.184.100.248:65301"}
	create(t, s.DB, &acc)
	create(t, s.DB, &model.Collector{Kind: "tickethub", Name: "代维工单", Enabled: true, UpstreamAccountID: acc.ID})
	ev := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "5", Title: "新单", Status: "待维修"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var mail model.NotifyJob
	if e := s.DB.Where("channel_type = ? AND event_id = ?", "email", ev.ID).First(&mail).Error; e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(mail.Delivery.Content, "Bullbat系统链接：http://180.184.100.248:65301/ticket-hub/detail/5") {
		t.Fatalf("邮件里没有 Bullbat 链接：\n%s", mail.Delivery.Content)
	}
}

// 「邮件收件人」：配置的主送追加在所有订阅者之后（ops@example.com 最后）；抄送进 Delivery.Cc，并去重。
func TestEmailRecipientsToLastAndCc(t *testing.T) {
	ctx := context.Background()
	s, _ := setup(t)
	s.Now = time.Now
	s.PublicURL = func(context.Context) (string, error) { return "https://t.example.com", nil }
	u1 := model.User{Username: "rec1", PasswordHash: "x", Enabled: true, Email: "rec1@example.com"}
	u2 := model.User{Username: "rec2", PasswordHash: "x", Enabled: true, Email: "rec2@example.com"}
	create(t, s.DB, &u1, &u2)
	create(t, s.DB, &model.Channel{Type: "email", Name: "邮件", Enabled: true})
	create(t, s.DB, &model.Subscription{UserID: u1.ID, Enabled: true, Channels: []string{"email"}})
	create(t, s.DB, &model.Subscription{UserID: u2.ID, Enabled: true, Channels: []string{"email"}})
	create(t, s.DB,
		&model.EmailRecipient{Email: "ops@example.com", Kind: "to"},
		&model.EmailRecipient{Email: "cc-one@example.com", Kind: "cc"},
		&model.EmailRecipient{Email: "rec1@example.com", Kind: "cc"}, // 与订阅者重复，应跳过
		&model.EmailRecipient{Email: "cc-two@example.com", Kind: "cc"},
	)
	ev := event(t, s, model.Ticket{Kind: "tickethub", UpstreamID: "RC-1", Title: "新单", Status: "待维修"})
	if e := s.Dispatch(ctx, ev.ID); e != nil {
		t.Fatal(e)
	}
	var mail model.NotifyJob
	if e := s.DB.Where("channel_type = ? AND event_id = ?", "email", ev.ID).First(&mail).Error; e != nil {
		t.Fatal(e)
	}
	if mail.Delivery.Email != "rec1@example.com, rec2@example.com, ops@example.com" {
		t.Fatalf("主送顺序不对（ops@example.com 应在最后）：%q", mail.Delivery.Email)
	}
	if len(mail.Delivery.Cc) != 2 || mail.Delivery.Cc[0] != "cc-one@example.com" || mail.Delivery.Cc[1] != "cc-two@example.com" {
		t.Fatalf("Cc 不对：%v", mail.Delivery.Cc)
	}
}
