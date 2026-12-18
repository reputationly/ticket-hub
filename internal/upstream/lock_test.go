package upstream

import (
	"context"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/cache"
)

// 锁被占用（例如上游保活正在 check）时要等一会重试，而不是立刻失败。
func TestLockRetryWaitsForContention(t *testing.T) {
	store := cache.NewMemory()
	defer store.Close()
	svc := &Service{Cache: store}
	ctx := context.Background()
	tok, e := store.Lock(ctx, "upstream-login:2", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = store.Unlock(ctx, "upstream-login:2", tok)
	}()
	start := time.Now()
	got, e := svc.lockRetry(ctx, "upstream-login:2", time.Minute)
	if e != nil || got == "" {
		t.Fatalf("未等到锁：%v", e)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("没有等待就拿到了锁")
	}
	_ = store.Unlock(ctx, "upstream-login:2", got)
}
