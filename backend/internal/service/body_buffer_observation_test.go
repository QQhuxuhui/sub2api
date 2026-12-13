//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/stretchr/testify/require"
)

type bodyBufferFakeRepo struct {
	mu        sync.Mutex
	rows      map[time.Time]map[string]json.RawMessage
	upserts   int
	upsertErr []error // 依次消耗；用完后成功
	block     chan struct{}
	deletes   []int64
	scanCalls []bodyBufferScanCall
	// blockDelete 非 nil 时，清理会卡住直到它被关闭或 ctx 取消。
	blockDelete   chan struct{}
	deleteEntered chan struct{}
}

func newBodyBufferFakeRepo() *bodyBufferFakeRepo {
	return &bodyBufferFakeRepo{rows: map[time.Time]map[string]json.RawMessage{}}
}

func (r *bodyBufferFakeRepo) UpsertInstanceSnapshot(ctx context.Context, bucketStart time.Time, instanceID string, snapshot []byte) error {
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upserts++
	if len(r.upsertErr) > 0 {
		err := r.upsertErr[0]
		r.upsertErr = r.upsertErr[1:]
		if err != nil {
			return err
		}
	}
	key := bucketStart.UTC()
	if r.rows[key] == nil {
		r.rows[key] = map[string]json.RawMessage{}
	}
	r.rows[key][instanceID] = append(json.RawMessage(nil), snapshot...)
	return nil
}

// ScanMinutes 模拟仓储在数据库里做的投影：去掉入口明细，按需去掉分组明细。
func (r *bodyBufferFakeRepo) ScanMinutes(_ context.Context, start, end time.Time, includeGroups bool, fn func(BodyBufferMinuteRow) error) error {
	r.mu.Lock()
	r.scanCalls = append(r.scanCalls, bodyBufferScanCall{start: start, end: end, includeGroups: includeGroups})
	var out []BodyBufferMinuteRow
	for at, instances := range r.rows {
		if at.Before(start) || !at.Before(end) {
			continue
		}
		projected := make(map[string]json.RawMessage, len(instances))
		for id, raw := range instances {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				r.mu.Unlock()
				return err
			}
			delete(fields, "entrances")
			if !includeGroups {
				delete(fields, "groups")
				delete(fields, "retry_groups")
			}
			trimmed, _ := json.Marshal(fields)
			projected[id] = trimmed
		}
		out = append(out, BodyBufferMinuteRow{BucketStart: at, Instances: projected})
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].BucketStart.Before(out[j].BucketStart) })
	for _, row := range out {
		if err := fn(row); err != nil {
			return err
		}
	}
	return nil
}

type bodyBufferScanCall struct {
	start, end    time.Time
	includeGroups bool
}

func (r *bodyBufferFakeRepo) DeleteMinutesBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	if r.blockDelete != nil {
		if r.deleteEntered != nil {
			close(r.deleteEntered)
		}
		select {
		case <-r.blockDelete:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []time.Time
	for at := range r.rows {
		if at.Before(cutoff) {
			keys = append(keys, at)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Before(keys[j]) })
	if len(keys) > limit {
		keys = keys[:limit]
	}
	for _, at := range keys {
		delete(r.rows, at)
	}
	r.deletes = append(r.deletes, int64(len(keys)))
	return int64(len(keys)), nil
}

func (r *bodyBufferFakeRepo) put(t *testing.T, minute time.Time, instanceID string, snap bodyobs.Snapshot) {
	t.Helper()
	snap.V = bodyobs.SnapshotVersion
	snap.Minute = minute
	snap.Enabled = true
	if snap.EnabledSeconds == 0 {
		snap.EnabledSeconds = 60
	}
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	require.NoError(t, r.UpsertInstanceSnapshot(context.Background(), minute, instanceID, raw))
}

type bodyBufferFakeSettings struct {
	SettingRepository
	mu      sync.Mutex
	value   string
	present bool
	getErr  error
	setErr  error
	// onGet 在读取返回之前调用，用来模拟读取期间被 PUT 抢先。
	onGet func()
	sets  []string
}

func (s *bodyBufferFakeSettings) GetValue(_ context.Context, key string) (string, error) {
	if key != SettingKeyRequestBodyBufferObservationEnabled {
		return "", ErrSettingNotFound
	}
	s.mu.Lock()
	value, present, err, hook := s.value, s.present, s.getErr, s.onGet
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return "", err
	}
	if !present {
		return "", ErrSettingNotFound
	}
	return value, nil
}

func (s *bodyBufferFakeSettings) Set(_ context.Context, _ string, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return s.setErr
	}
	s.value, s.present = value, true
	s.sets = append(s.sets, value)
	return nil
}

type bodyBufferClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *bodyBufferClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *bodyBufferClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

var bodyBufferT0 = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func newBodyBufferTestService(repo BodyBufferRepository, settings SettingRepository, at time.Time) (*BodyBufferObservationService, *bodyBufferClock) {
	clock := &bodyBufferClock{t: at}
	return newBodyBufferObservationService(repo, settings, clock.Now), clock
}

func TestBodyBufferObservationNilSafe(t *testing.T) {
	var svc *BodyBufferObservationService
	enabled, gen := svc.Enabled()
	require.False(t, enabled)
	require.Zero(t, gen)
	require.Nil(t, svc.Aggregator())
	svc.Start(nil)
	svc.Stop()
	require.Error(t, svc.SetEnabled(context.Background(), true))
	_, err := svc.Metrics(context.Background(), BodyBufferMetricsQuery{})
	require.Error(t, err)

	// 没有 Start 过的服务 Stop 不阻塞、不写库。
	repo := newBodyBufferFakeRepo()
	idle, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0)
	idle.Stop()
	require.Zero(t, repo.upserts)
}

func TestBodyBufferObservationSwitch(t *testing.T) {
	ctx := context.Background()

	t.Run("键缺失默认开启，读到关闭值则关闭", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		svc.refreshSwitch(ctx)
		enabled, _ := svc.Enabled()
		require.True(t, enabled)

		for _, off := range []string{"false", "0", "OFF", " disabled "} {
			settings.mu.Lock()
			settings.value, settings.present = off, true
			settings.mu.Unlock()
			svc.refreshSwitch(ctx)
			enabled, _ = svc.Enabled()
			require.False(t, enabled, off)
			settings.mu.Lock()
			settings.value = "true"
			settings.mu.Unlock()
			svc.refreshSwitch(ctx)
			enabled, _ = svc.Enabled()
			require.True(t, enabled)
		}
	})

	t.Run("读取失败保留当前值", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		require.NoError(t, svc.SetEnabled(ctx, false))
		settings.mu.Lock()
		settings.getErr = errors.New("db down")
		settings.mu.Unlock()
		svc.refreshSwitch(ctx)
		enabled, _ := svc.Enabled()
		require.False(t, enabled)
	})

	t.Run("相同值重复提交不递增代次", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		_, gen := svc.Enabled()
		require.NoError(t, svc.SetEnabled(ctx, true))
		require.NoError(t, svc.SetEnabled(ctx, true))
		_, same := svc.Enabled()
		require.Equal(t, gen, same)
		require.NoError(t, svc.SetEnabled(ctx, false))
		_, next := svc.Enabled()
		require.Greater(t, next, gen)
		require.Equal(t, []string{"true", "true", "false"}, settings.sets)
	})

	t.Run("写库失败不改变本地状态", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{setErr: errors.New("db down")}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		require.Error(t, svc.SetEnabled(ctx, false))
		enabled, _ := svc.Enabled()
		require.True(t, enabled)
	})

	t.Run("读取期间被 PUT 抢先的刷新结果作废", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{value: "true", present: true}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		// 刷新读到旧值 true 之后、应用之前，PUT 把开关关掉。
		settings.onGet = func() {
			settings.mu.Lock()
			settings.onGet = nil
			settings.mu.Unlock()
			require.NoError(t, svc.SetEnabled(ctx, false))
		}
		// GetValue 在钩子之前已取到旧值。
		svc.refreshSwitch(ctx)
		enabled, _ := svc.Enabled()
		require.False(t, enabled, "晚返回的旧刷新结果不得覆盖 PUT")
	})

	t.Run("并发保存相反的值后数据库与本地一致", func(t *testing.T) {
		settings := &bodyBufferFakeSettings{}
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), settings, bodyBufferT0)
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func(enabled bool) {
				defer wg.Done()
				_ = svc.SetEnabled(ctx, enabled)
			}(i%2 == 0)
		}
		wg.Wait()
		settings.mu.Lock()
		stored := settings.value
		settings.mu.Unlock()
		enabled, _ := svc.Enabled()
		require.Equal(t, parseBodyBufferEnabled(stored), enabled)
	})
}

func TestBodyBufferObservationSealAndWrite(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	svc, clock := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0.Add(10*time.Second))
	svc.budgetUsage = func() (int64, int64) { return 100, 1000 }

	_, gen := svc.Enabled()
	req := bodyobs.NewRequest(svc.Aggregator(), gen)
	bodyobs.NoteIngressBody(bodyobs.WithRequest(context.Background(), req), 6<<20)
	req.Settle(bodyobs.Settlement{GroupID: 4, Entrance: "POST /v1/responses"})

	// 封存延迟到 12:02：两份快照，只有最后一份带内存样本。
	clock.Set(bodyBufferT0.Add(2*time.Minute + 5*time.Second))
	svc.queueDropped.Store(3)
	svc.writeFailures.Store(2)
	snaps := svc.seal(false, false)
	require.Len(t, snaps, 2)
	require.Nil(t, snaps[0].Mem)
	require.NotNil(t, snaps[1].Mem)
	require.Equal(t, int64(100), snaps[1].Mem.BudgetUsed)
	require.Equal(t, int64(1000), snaps[1].Mem.BudgetLimit)
	require.NotNil(t, snaps[1].Mem.HeapObjects)
	require.NotNil(t, snaps[1].SampledAt)
	require.Equal(t, int64(3), snaps[1].QueueDroppedMinutes)
	require.Equal(t, int64(2), snaps[1].WriteFailures)
	require.Zero(t, svc.queueDropped.Load())
	require.False(t, snaps[1].Final)
	require.Equal(t, svc.host, snaps[0].Host)
	require.Equal(t, svc.pid, snaps[0].PID)

	for _, snap := range snaps {
		require.NoError(t, svc.writeSnapshot(context.Background(), snap))
	}
	require.Len(t, repo.rows, 2)
	var stored bodyobs.Snapshot
	require.NoError(t, json.Unmarshal(repo.rows[bodyBufferT0][svc.instanceID], &stored))
	require.Equal(t, int64(1), stored.Totals[0].Requests)
	require.Equal(t, "gt_5m", stored.Totals[0].Size)

	// 同一实例重写只替换自己的键。
	require.NoError(t, svc.writeSnapshot(context.Background(), snaps[0]))
	require.Len(t, repo.rows[bodyBufferT0], 1)
}

func TestBodyBufferObservationQueueAndRetry(t *testing.T) {
	t.Run("队列满时丢弃并计数", func(t *testing.T) {
		svc, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
		for i := 0; i < bodyBufferWriteQueueSize+3; i++ {
			svc.enqueue(bodyobs.Snapshot{Enabled: true, Minute: bodyBufferT0.Add(time.Duration(i) * time.Minute)})
		}
		require.Equal(t, int64(3), svc.queueDropped.Load())
		svc.enqueue(bodyobs.Snapshot{Enabled: false})
		require.Equal(t, int64(3), svc.queueDropped.Load(), "关闭的分钟不入库也不算丢弃")
	})

	t.Run("失败一次后重试成功", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		repo.upsertErr = []error{errors.New("transient")}
		svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0)
		svc.writeWithRetry(bodyobs.Snapshot{Enabled: true, Minute: bodyBufferT0})
		require.Equal(t, 2, repo.upserts)
		require.Zero(t, svc.writeFailures.Load())
		require.Len(t, repo.rows, 1)
	})

	t.Run("重试耗尽计入失败", func(t *testing.T) {
		repo := newBodyBufferFakeRepo()
		repo.upsertErr = []error{errors.New("a"), errors.New("b")}
		svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0)
		svc.writeWithRetry(bodyobs.Snapshot{Enabled: true, Minute: bodyBufferT0})
		require.Equal(t, 2, repo.upserts)
		require.Equal(t, int64(1), svc.writeFailures.Load())
		require.Empty(t, repo.rows)
	})
}

func TestBodyBufferObservationStartStopFlushesCurrentMinute(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	settings := &bodyBufferFakeSettings{value: "true", present: true}
	svc, clock := newBodyBufferTestService(repo, settings, bodyBufferT0.Add(20*time.Second))
	svc.Start(func() (int64, int64) { return 1, 2 })
	svc.Start(nil) // 只生效一次

	_, gen := svc.Enabled()
	req := bodyobs.NewRequest(svc.Aggregator(), gen)
	req.Settle(bodyobs.Settlement{GroupID: 4, Entrance: "POST /v1/responses"})

	clock.Set(bodyBufferT0.Add(40 * time.Second))
	svc.Stop()
	svc.Stop()
	require.Len(t, repo.rows, 1)
	var stored bodyobs.Snapshot
	require.NoError(t, json.Unmarshal(repo.rows[bodyBufferT0][svc.instanceID], &stored))
	require.True(t, stored.Final)
	require.True(t, stored.Partial)
	require.NotNil(t, stored.Mem)
	require.Equal(t, int64(1), stored.Mem.BudgetUsed)
}

// 开关关着的状态下重启：构造到读完开关之间的时间不得按默认的开启状态计入首
// 分钟，不采样、不入库。
func TestBodyBufferObservationStartWithPersistedOff(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	settings := &bodyBufferFakeSettings{value: "false", present: true}
	svc, clock := newBodyBufferTestService(repo, settings, bodyBufferT0.Add(10*time.Second))
	clock.Set(bodyBufferT0.Add(10*time.Second + 100*time.Millisecond)) // 构造之后才读到开关
	svc.Start(nil)

	enabled, _ := svc.Enabled()
	require.False(t, enabled)
	clock.Set(bodyBufferT0.Add(2*time.Minute + time.Second))
	snaps := svc.seal(false, false)
	require.NotEmpty(t, snaps)
	for _, snap := range snaps {
		require.False(t, snap.Enabled, snap.Minute.String())
	}
	svc.Stop()
	require.Empty(t, repo.rows, "关闭期间不入库")

	// 读不到开关时保持默认开启。
	failing := &bodyBufferFakeSettings{getErr: errors.New("db down")}
	other, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), failing, bodyBufferT0)
	other.Start(nil)
	enabled, _ = other.Enabled()
	require.True(t, enabled)
	other.Stop()
}

// 退出时清理正卡在数据库上：Stop 取消它并照常写出当前分钟，不等清理自己超时。
func TestBodyBufferObservationStopDoesNotWaitForBlockedCleanup(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	repo.blockDelete = make(chan struct{})
	repo.deleteEntered = make(chan struct{})
	svc, clock := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0.Add(20*time.Second))
	svc.Start(nil)

	svc.wg.Add(1)
	go func() {
		defer svc.wg.Done()
		svc.cleanupOnce()
	}()
	<-repo.deleteEntered

	_, gen := svc.Enabled()
	bodyobs.NewRequest(svc.Aggregator(), gen).Settle(bodyobs.Settlement{GroupID: 4, Entrance: "POST /v1/responses"})
	clock.Set(bodyBufferT0.Add(40 * time.Second))

	started := time.Now()
	svc.Stop()
	require.Less(t, time.Since(started), 2*time.Second, "不得等清理的 60 秒超时")
	require.Len(t, repo.rows, 1, "当前分钟照常写出")
}

func TestBodyBufferObservationCleanup(t *testing.T) {
	repo := newBodyBufferFakeRepo()
	now := bodyBufferT0
	old := now.Add(-bodyBufferRetention - time.Hour)
	for i := 0; i < bodyBufferCleanupBatch+10; i++ {
		repo.rows[old.Add(-time.Duration(i)*time.Minute)] = map[string]json.RawMessage{"a": json.RawMessage(`{}`)}
	}
	keep := now.Add(-bodyBufferRetention + time.Hour)
	repo.rows[keep] = map[string]json.RawMessage{"a": json.RawMessage(`{}`)}

	svc, _ := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, now)
	svc.Aggregator().SetEnabled(false) // 采集关闭时照常清理
	svc.cleanupOnce()
	require.Equal(t, []int64{bodyBufferCleanupBatch, 10}, repo.deletes)
	require.Len(t, repo.rows, 1)
	require.Contains(t, repo.rows, keep)
}
