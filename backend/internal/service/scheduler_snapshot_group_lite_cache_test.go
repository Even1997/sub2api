//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type countingGroupLiteRepo struct {
	GroupRepository
	mu    sync.Mutex
	group *Group
	err   error
	delay time.Duration
	calls atomic.Int64
}

func (r *countingGroupLiteRepo) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	r.calls.Add(1)
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	if r.group == nil {
		return nil, nil
	}
	cp := *r.group
	cp.ID = id
	return &cp, nil
}

func TestSchedulerSnapshotService_GetGroupByIDLiteCacheAndInvalidation(t *testing.T) {
	repo := &countingGroupLiteRepo{
		group: &Group{ID: 7, Name: "openai-main", Platform: PlatformOpenAI, RateMultiplier: 1.25},
	}
	svc := NewSchedulerSnapshotService(nil, nil, nil, repo, nil)

	g1, err := svc.GetGroupByIDLite(context.Background(), 7)
	require.NoError(t, err)
	require.NotNil(t, g1)
	require.Equal(t, 1.25, g1.RateMultiplier)
	require.Equal(t, int64(1), repo.calls.Load())

	// Mutating returned copy must not corrupt cached entry.
	g1.RateMultiplier = 99.0

	g2, err := svc.GetGroupByIDLite(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, 1.25, g2.RateMultiplier)
	require.Equal(t, int64(1), repo.calls.Load(), "second read within TTL must hit in-process cache")

	// Update underlying group and invalidate via outbox event hook (invalidation
	// executes before cache-backed lifecycle checks).
	repo.mu.Lock()
	repo.group.RateMultiplier = 2.0
	repo.mu.Unlock()
	id := int64(7)
	err = svc.handleGroupEvent(context.Background(), &id, nil)
	require.ErrorIs(t, err, ErrSchedulerCacheNotReady)

	g3, err := svc.GetGroupByIDLite(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, 2.0, g3.RateMultiplier)
	require.Equal(t, int64(2), repo.calls.Load(), "outbox group event must invalidate cache immediately")

	// Explicit global invalidation clears cached entries.
	svc.InvalidateGroupLiteCache(0)
	_, err = svc.GetGroupByIDLite(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, int64(3), repo.calls.Load())
}

func TestSchedulerSnapshotService_GetGroupByIDLiteCoalescesAndNeverCachesErrors(t *testing.T) {
	repo := &countingGroupLiteRepo{
		err:   errors.New("transient db error"),
		delay: 15 * time.Millisecond,
	}
	svc := NewSchedulerSnapshotService(nil, nil, nil, repo, nil)

	_, err := svc.GetGroupByIDLite(context.Background(), 9)
	require.Error(t, err)
	require.Equal(t, int64(1), repo.calls.Load())

	// Recovery on next call proves errors are never cached.
	repo.mu.Lock()
	repo.err = nil
	repo.group = &Group{ID: 9, Name: "recovered", Platform: PlatformOpenAI}
	repo.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g, gErr := svc.GetGroupByIDLite(context.Background(), 9)
			require.NoError(t, gErr)
			require.NotNil(t, g)
			require.Equal(t, "recovered", g.Name)
		}()
	}
	wg.Wait()
	require.Equal(t, int64(2), repo.calls.Load(), "concurrent callers must coalesce via singleflight")

	// Canceled context fails closed without hitting repo.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = svc.GetGroupByIDLite(canceledCtx, 9)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, int64(2), repo.calls.Load())
}
