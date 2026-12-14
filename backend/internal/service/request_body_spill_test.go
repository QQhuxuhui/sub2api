//go:build unit

package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/stretchr/testify/require"
)

type bodySpillStatsCall struct {
	minute  time.Time
	instant bool
}

// 落盘指标：每个封出的分钟各取一次，瞬时量只跟最后一个；只有整分钟都在采集的
// 快照才带上它。
func TestBodyBufferObservationSpillStats(t *testing.T) {
	svc, clock := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	var calls []bodySpillStatsCall
	svc.SetSpillStats(func(minute time.Time, instant bool) json.RawMessage {
		calls = append(calls, bodySpillStatsCall{minute, instant})
		return json.RawMessage(`{"v":1,"admitted":` + minute.Format("4") + `}`)
	})

	// 12:00 完整；12:01 中途关闭（部分）；12:02 整分钟关闭；12:03 中途重新开启
	// （部分）；12:04 完整。
	clock.Set(bodyBufferT0.Add(1*time.Minute + 20*time.Second))
	svc.agg.SetEnabled(false)
	clock.Set(bodyBufferT0.Add(3*time.Minute + 20*time.Second))
	svc.agg.SetEnabled(true)
	clock.Set(bodyBufferT0.Add(5*time.Minute + 1*time.Second))
	snaps := svc.seal(false, false)
	require.Len(t, snaps, 5)

	want := make([]bodySpillStatsCall, 5)
	for i := range want {
		want[i] = bodySpillStatsCall{bodyBufferT0.Add(time.Duration(i) * time.Minute), i == 4}
	}
	require.Equal(t, want, calls, "every sealed minute is taken exactly once")

	require.JSONEq(t, `{"v":1,"admitted":0}`, string(snaps[0].Spill))
	require.True(t, snaps[1].Enabled && snaps[1].Partial)
	require.Nil(t, snaps[1].Spill, "a minute that was only partly collected carries no spill stats")
	require.False(t, snaps[2].Enabled)
	require.Nil(t, snaps[2].Spill)
	require.True(t, snaps[3].Enabled && snaps[3].Partial)
	require.Nil(t, snaps[3].Spill)
	require.JSONEq(t, `{"v":1,"admitted":4}`, string(snaps[4].Spill))

	raw, err := json.Marshal(snaps[4])
	require.NoError(t, err)
	require.Contains(t, string(raw), `"spill":{"v":1,"admitted":4}`)
	raw, err = json.Marshal(snaps[1])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "spill")
}

// 没接落盘组件，或组件报告缺测：快照里不出现 spill 字段。
func TestBodyBufferObservationWithoutSpillStats(t *testing.T) {
	svc, clock := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	clock.Set(bodyBufferT0.Add(time.Minute + time.Second))
	snaps := svc.seal(false, false)
	require.Len(t, snaps, 1)
	raw, err := json.Marshal(snaps[0])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "spill")

	svc.SetSpillStats(func(time.Time, bool) json.RawMessage { return nil })
	clock.Set(bodyBufferT0.Add(2*time.Minute + time.Second))
	snaps = svc.seal(false, false)
	require.Len(t, snaps, 1)
	raw, err = json.Marshal(snaps[0])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "spill")

	svc.SetSpillStats(nil)
	clock.Set(bodyBufferT0.Add(3*time.Minute + time.Second))
	require.Len(t, svc.seal(false, false), 1)
}

// 与封桶并发地接上、断开指标来源（用 -race 运行）。
func TestBodyBufferObservationSpillStatsConcurrentWithSeal(t *testing.T) {
	svc, clock := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			if i%2 == 0 {
				svc.SetSpillStats(func(time.Time, bool) json.RawMessage { return json.RawMessage(`{}`) })
			} else {
				svc.SetSpillStats(nil)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 1; i <= 200; i++ {
			clock.Set(bodyBufferT0.Add(time.Duration(i) * time.Minute))
			svc.seal(false, false)
		}
	}()
	wg.Wait()
}

func bodySpillTestConfig(dir string, enabled bool) *config.Config {
	cfg := &config.Config{}
	cfg.Gateway.MaxBodySize = 64 << 20
	cfg.Gateway.RequestBodySpill = config.RequestBodySpillConfig{
		Enabled: enabled, Dir: dir,
		MaxBytes: 1 << 30, MaxUserBytes: 1 << 30, MinFreeBytes: 1,
		WriteTimeoutSeconds: 5, SlowWriteMS: 500, SlowRecoverySeconds: 30,
		MaxWriters: 2, MaxFiles: 8, MaxReaders: 2,
		HighWatermarkPercent: 60, LowWatermarkPercent: 40, MinBodyBytes: 1 << 20, ReadTimeoutSeconds: 5, ReadReservePercent: 5,
	}
	return cfg
}

// 开关关闭：不建目录、不接指标、Store 为空。
func TestProvideRequestBodySpillDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	obs, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	spill := ProvideRequestBodySpill(bodySpillTestConfig(dir, false), obs, nil, nil)
	require.NotNil(t, spill)
	require.Nil(t, spill.Store())
	require.Nil(t, obs.spillStats.Load())
	_, err := os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist, "nothing touches the disk while disabled")
	spill.Stop()

	require.Nil(t, ProvideRequestBodySpill(nil, obs, nil, nil).Store())
	var none *RequestBodySpill
	require.Nil(t, none.Store())
	none.Stop()
}

// 开启但目录不可用：降级为未启用，服务照常。
func TestProvideRequestBodySpillOpenFailureDegrades(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	obs, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	spill := ProvideRequestBodySpill(bodySpillTestConfig(filepath.Join(file, "spill"), true), obs, nil, nil)
	require.Nil(t, spill.Store())
	require.Nil(t, obs.spillStats.Load())
	spill.Stop()
}

// 开启：组件可用，它的指标进入分钟快照，S1 的查询不受新增字段影响。
func TestProvideRequestBodySpillEnabledFeedsMinuteData(t *testing.T) {
	if _, err := bodyspill.Open(bodyspill.Config{}); err == nil {
		t.Fatal("an empty config must be rejected")
	}
	dir := filepath.Join(t.TempDir(), "spill")
	repo := newBodyBufferFakeRepo()
	obs, clock := newBodyBufferTestService(repo, &bodyBufferFakeSettings{}, bodyBufferT0)
	spill := ProvideRequestBodySpill(bodySpillTestConfig(dir, true), obs, nil, nil)
	store := spill.Store()
	if store == nil {
		t.Skip("spill store unavailable on this platform")
	}
	t.Cleanup(spill.Stop)

	// 组件用真实时钟；这里只核对接线：取数函数返回带版本号的 JSON，缺测返回 nil。
	fn := obs.spillStats.Load()
	require.NotNil(t, fn)
	raw := (*fn)(time.Now(), true)
	require.NotNil(t, raw)
	var stats bodyspill.MinuteStats
	require.NoError(t, json.Unmarshal(raw, &stats))
	require.Equal(t, bodyspill.MinuteStatsVersion, stats.V)
	require.True(t, stats.Instant)
	require.Equal(t, "normal", stats.SlowState)
	require.Nil(t, (*fn)(time.Now().Add(-time.Hour), false), "a minute before the store opened is missing, not zero")

	// 带 spill 字段的分钟行写入后，查询结果只多出落盘那一项，其余与没有该字段时一致。
	_, gen := obs.Enabled()
	req := bodyobs.NewRequest(obs.Aggregator(), gen)
	bodyobs.NoteIngressBody(bodyobs.WithRequest(context.Background(), req), 6<<20)
	req.Settle(bodyobs.Settlement{GroupID: 4, Entrance: "POST /v1/responses"})
	clock.Set(bodyBufferT0.Add(time.Minute + time.Second))
	obs.SetSpillStats(func(time.Time, bool) json.RawMessage {
		return json.RawMessage(`{"v":1,"admitted":7,"outcomes":[{"group":4,"succeeded":1}]}`)
	})
	snaps := obs.seal(false, false)
	require.Len(t, snaps, 1)
	require.NotNil(t, snaps[0].Spill)
	require.NoError(t, obs.writeSnapshot(context.Background(), snaps[0]))

	withSpill, err := obs.Metrics(context.Background(), BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(time.Minute)})
	require.NoError(t, err)
	snaps[0].Spill = nil
	require.NoError(t, obs.writeSnapshot(context.Background(), snaps[0]))
	withoutSpill, err := obs.Metrics(context.Background(), BodyBufferMetricsQuery{Start: bodyBufferT0, End: bodyBufferT0.Add(time.Minute)})
	require.NoError(t, err)
	require.Nil(t, withoutSpill.Summary.Spill)
	require.Nil(t, withoutSpill.Points[0].Data.Spill)
	require.NotNil(t, withSpill.Summary.Spill)
	require.NotNil(t, withSpill.Points[0].Data.Spill)
	withSpill.Summary.Spill = nil
	withSpill.Points[0].Data.Spill = nil
	require.Equal(t, withoutSpill, withSpill)
}

// 数据根目录里带 ".." 且跨过符号链接：组件拒绝启用，两个候选目录都不被清理。
func TestProvideRequestBodySpillRefusesDotDotInDataDir(t *testing.T) {
	base := t.TempDir()
	volume := filepath.Join(t.TempDir(), "volume")
	require.NoError(t, os.MkdirAll(filepath.Join(volume, "version"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(volume, "version"), filepath.Join(base, "link")))
	// 系统会把 base/link/.. 解析成 volume；折叠 ".." 则得到 base。
	for _, root := range []string{volume, base} {
		dir := filepath.Join(root, "request-body-spill")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "spill-keep.tmp"), nil, 0o600))
	}
	t.Setenv("DATA_DIR", filepath.Join(base, "link")+"/..")

	obs, _ := newBodyBufferTestService(newBodyBufferFakeRepo(), &bodyBufferFakeSettings{}, bodyBufferT0)
	spill := ProvideRequestBodySpill(bodySpillTestConfig("", true), obs, nil, nil)
	require.Nil(t, spill.Store(), "a data dir with .. is refused, not normalized")
	for _, root := range []string{volume, base} {
		_, err := os.Stat(filepath.Join(root, "request-body-spill", "spill-keep.tmp"))
		require.NoError(t, err, "nothing under %s was cleaned", root)
	}
}
