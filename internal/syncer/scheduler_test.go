package syncer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/cache"
	"github.com/reputationly/ticket-hub/internal/collector"
	"github.com/reputationly/ticket-hub/internal/crypto"
	"github.com/reputationly/ticket-hub/internal/db"
	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/notifier"
	"github.com/reputationly/ticket-hub/internal/queue"
	"github.com/reputationly/ticket-hub/internal/sender"
	"github.com/reputationly/ticket-hub/internal/ticket"
	"github.com/reputationly/ticket-hub/internal/upstream"
)

func fixture(t *testing.T) (*Scheduler, *notifier.Service) {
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
	notify := notifier.New(d, store, cipher, q, sender.New(d, store, sender.Options{}))
	ts := &ticket.Service{DB: d, Cache: store, Dispatcher: notify}
	if e = collector.Seed(d); e != nil {
		t.Fatal(e)
	}
	return New(d, store, collector.NewRegistry(), nil, ts, true), notify
}
func TestMockEndToEndAndDebounce(t *testing.T) {
	s, n := fixture(t)
	ctx := context.Background()
	if e := s.DB.Create(&model.User{ID: 1, Username: "admin", PasswordHash: "test", Enabled: true}).Error; e != nil {
		t.Fatal(e)
	}
	if e := s.DB.Create(&model.NotifyRule{Name: "所有工单", Enabled: true, Actions: model.RuleActions{UserIDs: []uint{1}, PersonalChannels: []string{"inapp"}}}).Error; e != nil {
		t.Fatal(e)
	}
	s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Updates(map[string]any{"enabled": true, "mock": true})
	for i := 0; i < 4; i++ {
		if e := s.Trigger(ctx, "tickethub", "mail"); e != nil {
			t.Fatal(e)
		}
	}
	if len(s.requests) != 1 {
		t.Fatal("未去抖", len(s.requests))
	}
	req := <-s.requests
	log, e := s.Sync(ctx, req.kind, req.source)
	if e != nil || log.Count != 1 || log.Created != 1 || log.FinishedAt == nil {
		t.Fatal(log, e)
	}
	var jobs []model.NotifyJob
	s.DB.Find(&jobs)
	if len(jobs) != 1 {
		t.Fatal(jobs)
	}
	if e = n.Process(ctx, jobs[0].ID); e != nil {
		t.Fatal(e)
	}
	var notes []model.Notification
	s.DB.Find(&notes)
	if len(notes) != 1 || !strings.Contains(notes[0].Title, "代维工单") {
		t.Fatal(notes)
	}
	var tickets []model.Ticket
	s.DB.Find(&tickets)
	if len(tickets) != 1 || tickets[0].Kind != "tickethub" {
		t.Fatal(tickets)
	}
	token, e := s.Cache.Lock(ctx, "sync:tickethub", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Sync(ctx, "tickethub", "manual"); !errors.Is(e, cache.ErrLock) {
		t.Fatal("执行锁失效", e)
	}
	s.Cache.Unlock(ctx, "sync:tickethub", token)
	if e = s.Trigger(ctx, "missing", "manual"); e == nil {
		t.Fatal("未知采集器未拒绝")
	}
	t.Log("mock Collector → Upsert → 站内通知，邮件/手动共用触发去抖与执行锁通过")
}

type fakeAccounts struct{ logins int }

func (a *fakeAccounts) Ensure(context.Context, uint) (*upstream.Session, error) {
	return &upstream.Session{}, nil
}
func (a *fakeAccounts) Login(context.Context, uint, bool) error { a.logins++; return nil }

type fakeCollector struct {
	collector.Stub
	calls   int
	err     error
	expired bool
	since   []time.Time
}

func (f *fakeCollector) List(_ context.Context, _ *upstream.Session, since time.Time) ([]collector.RawTicket, error) {
	f.calls++
	f.since = append(f.since, since)
	if f.expired && f.calls == 1 {
		return nil, upstream.ErrSession
	}
	return nil, f.err
}
func TestBackoffAndRelogin(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	accounts := &fakeAccounts{}
	s.Upstream = accounts
	impl := &fakeCollector{Stub: collector.Stub{Type: "tickethub"}, expired: true}
	s.Registry.Register(impl)
	s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Updates(map[string]any{"enabled": true, "upstream_account_id": 1})
	log, e := s.Sync(ctx, "tickethub", "manual")
	if e != nil || accounts.logins != 1 || impl.calls != 2 || log.Count != 0 {
		t.Fatal(log, e, accounts, impl.calls)
	}
	impl.err = errors.New("upstream unavailable")
	for i := 1; i <= 3; i++ {
		_, e = s.Sync(ctx, "tickethub", "manual")
		if e == nil {
			t.Fatal("错误未传播")
		}
		var cfg model.Collector
		s.DB.First(&cfg, "kind = ?", "tickethub")
		if cfg.Failures != i || cfg.LastError == "" || cfg.NextRunAt == nil {
			t.Fatal(cfg)
		}
		before := impl.calls
		if _, e = s.Sync(ctx, "tickethub", "mail"); e == nil || impl.calls != before {
			t.Fatal("退避期间仍请求", e)
		}
		now = *cfg.NextRunAt
	}
	if Backoff(1) != 10*time.Second || Backoff(3) != 40*time.Second || Backoff(20) != 10*time.Minute {
		t.Fatal("退避间隔错误")
	}
	// 未实现的采集器（Stub）：临时注册一个测试 kind，不依赖预注册的占位 kind。
	s.Registry.Register(collector.Stub{Type: "test_stub"})
	if e = s.DB.Create(&model.Collector{Kind: "test_stub", Name: "测试占位", IntervalSeconds: 30, WorkIntervalSeconds: 30, OffIntervalSeconds: 60, WorkStart: "09:00", WorkEnd: "18:00", Timezone: "Asia/Shanghai", Enabled: true, Filters: map[string]any{}}).Error; e != nil {
		t.Fatal(e)
	}
	log, e = s.Sync(ctx, "test_stub", "manual")
	if !errors.Is(e, collector.ErrUnimplemented) || log.Error != "未实现，待抓包" {
		t.Fatal(log, e)
	}
}
func TestIntervalsAndValidation(t *testing.T) {
	cfg := model.Collector{Kind: "tickethub", IntervalSeconds: 30, WorkIntervalSeconds: 10, OffIntervalSeconds: 60, WorkStart: "22:00", WorkEnd: "06:00", Timezone: "UTC"}
	if e := Validate(cfg, false); e != nil {
		t.Fatal(e)
	}
	if Interval(cfg, time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)) != 10*time.Second || Interval(cfg, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) != time.Minute {
		t.Fatal("跨午夜工作时间错误")
	}
	cfg.Mock = true
	if Validate(cfg, false) == nil {
		t.Fatal("生产允许模拟")
	}
	cfg.Mock = false
	cfg.IntervalSeconds = 1
	if Validate(cfg, true) == nil {
		t.Fatal("非法间隔")
	}
}

type errAccounts struct{ err error }

func (a *errAccounts) Ensure(context.Context, uint) (*upstream.Session, error) {
	return nil, a.err
}
func (a *errAccounts) Login(context.Context, uint, bool) error { return nil }

// 底层错误要写进 sync_logs.error（以前只写笼统文案）；锁冲突则静默跳过本轮、不算失败。
func TestSyncErrorDetailAndLockSkip(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.Registry.Register(&fakeCollector{Stub: collector.Stub{Type: "tickethub"}})
	s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Updates(map[string]any{"enabled": true, "upstream_account_id": 1})

	s.Upstream = &errAccounts{err: errors.New("平台返回 HTTP 429 Too Many Requests")}
	log, e := s.Sync(ctx, "tickethub", "manual")
	if e == nil {
		t.Fatal("应返回错误")
	}
	if !strings.Contains(log.Error, "429") {
		t.Fatalf("真实错误未写入 sync_logs：%q", log.Error)
	}
	var cfg model.Collector
	s.DB.First(&cfg, "kind = ?", "tickethub")
	if cfg.Failures != 1 {
		t.Fatalf("failures=%d", cfg.Failures)
	}

	now = now.Add(time.Hour)
	s.Upstream = &errAccounts{err: cache.ErrLock}
	log2, _ := s.Sync(ctx, "tickethub", "manual")
	if log2.Error != "" {
		t.Fatalf("锁冲突应静默跳过，error=%q", log2.Error)
	}
	s.DB.First(&cfg, "kind = ?", "tickethub")
	if cfg.Failures != 1 {
		t.Fatalf("锁冲突不应累计 failures：%d", cfg.Failures)
	}
}

// 回看窗口：增量 since 必须是「上次成功 - 5 分钟」，否则上游晚可见的更新会被 break 跳过。
// 定期全量对账：last_reconcile_at 满 1 小时后 since 置零，成功后写入新的 last_reconcile_at。
func TestSyncLookbackAndReconcile(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.Upstream = &fakeAccounts{}
	impl := &fakeCollector{Stub: collector.Stub{Type: "tickethub"}}
	s.Registry.Register(impl)
	lastSuccess := now.Add(-10 * time.Minute)
	if e := s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Updates(map[string]any{
		"enabled": true, "upstream_account_id": 1,
		"last_success_at": lastSuccess, "last_reconcile_at": now.Add(-2 * time.Hour),
		"next_run_at": nil,
	}).Error; e != nil {
		t.Fatal(e)
	}
	if _, e := s.Sync(ctx, "tickethub", "manual"); e != nil {
		t.Fatal(e)
	}
	if len(impl.since) != 1 || !impl.since[0].IsZero() {
		t.Fatalf("到期应全量对账（since=0）：%v", impl.since)
	}
	var cfg model.Collector
	if e := s.DB.First(&cfg, "kind = ?", "tickethub").Error; e != nil {
		t.Fatal(e)
	}
	if cfg.LastReconcileAt == nil || !cfg.LastReconcileAt.Equal(now) {
		t.Fatalf("成功后应记录 last_reconcile_at=%v，实际 %v", now, cfg.LastReconcileAt)
	}
	// 还没到下一次对账：走增量，且 since 回看 5 分钟。
	s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Update("next_run_at", nil)
	if _, e := s.Sync(ctx, "tickethub", "manual"); e != nil {
		t.Fatal(e)
	}
	if len(impl.since) != 2 || !impl.since[1].Equal(now.Add(-SyncLookback)) {
		t.Fatalf("增量 since 应为 %v，实际 %v", now.Add(-SyncLookback), impl.since)
	}
	// 到点后再次全量对账。
	now = now.Add(ReconcileEvery)
	s.DB.Model(&model.Collector{}).Where("kind = ?", "tickethub").Update("next_run_at", nil)
	if _, e := s.Sync(ctx, "tickethub", "manual"); e != nil {
		t.Fatal(e)
	}
	if len(impl.since) != 3 || !impl.since[2].IsZero() {
		t.Fatalf("满 1 小时应再次全量对账（since=0）：%v", impl.since)
	}
}
