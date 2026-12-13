//go:build unit

package bodyspill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// stored 落盘一份正文并等它就绪、后台刷盘结束。
func (fx *fixture) stored(plain []byte) *Handle {
	fx.t.Helper()
	h := fx.spill(plain, nil)
	waitDone(fx.t, h)
	require.NoError(fx.t, h.Err())
	eventually(fx.t, func() bool { return fx.s.State().Writing == 0 }, "background sync finishes")
	return h
}

// 各种损坏都在交出任何明文之前被发现，预算归还一次。
func TestRead_DetectsCorruption(t *testing.T) {
	const seg = cipherSegmentBytes
	plain := pattern(3<<20 + 123)
	cases := map[string]func(c []byte) []byte{
		"truncated last segment": func(c []byte) []byte { return c[:len(c)-(123+cipherTagBytes)] },
		"truncated by one byte":  func(c []byte) []byte { return c[:len(c)-1] },
		"deleted middle segment": func(c []byte) []byte { return append(bytes.Clone(c[:seg]), c[2*seg:]...) },
		"swapped segments": func(c []byte) []byte {
			out := bytes.Clone(c)
			copy(out[seg:2*seg], c[2*seg:3*seg])
			copy(out[2*seg:3*seg], c[seg:2*seg])
			return out
		},
		"appended bytes": func(c []byte) []byte { return append(bytes.Clone(c), 0, 1, 2) },
		"flipped bit":    func(c []byte) []byte { out := bytes.Clone(c); out[len(out)/2] ^= 1; return out },
		"flipped header": func(c []byte) []byte { out := bytes.Clone(c); out[5] ^= 1; return out },
		"empty file":     func([]byte) []byte { return nil },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			h := fx.stored(plain)
			f := fx.fs.file(0)
			f.setBytes(corrupt(f.bytes()))

			var b budget
			lease, err := h.Read(context.Background(), b.acquire)
			require.ErrorIs(t, err, ErrIntegrity)
			require.Nil(t, lease)
			acquired, released := b.counts()
			require.Equal(t, 1, acquired)
			require.Equal(t, 1, released)
			require.Equal(t, map[string]int64{"integrity": 1}, fx.take().ReadFailed)
			h.Close(Result{Outcome: OutcomeLocalFault, Fault: FaultReadIntegrity})
			fx.idle()
		})
	}

	// 把另一份文件的密文换进来：密钥相同，但文件 ID（关联数据）不同。
	t.Run("another file's ciphertext", func(t *testing.T) {
		fx := newFixture(t)
		a, b := fx.stored(plain), fx.stored(plain)
		fx.fs.file(0).setBytes(fx.fs.file(1).bytes())
		_, err := a.Read(context.Background(), (&budget{}).acquire)
		require.ErrorIs(t, err, ErrIntegrity)
		lease, err := b.Read(context.Background(), (&budget{}).acquire)
		require.NoError(t, err)
		lease.Release()
		a.Close(Result{})
		b.Close(Result{})
		fx.idle()
	})
}

// 底层 I/O 错误与密文损坏分开归类——包括加密库会吞掉错误的文件头与首段。
func TestRead_ClassifiesIOErrors(t *testing.T) {
	plain := pattern(3 << 20)
	for name, failAt := range map[string]func(off int64) bool{
		"header":         func(off int64) bool { return off == 0 },
		"first segment":  func(off int64) bool { return off > 0 && off < cipherSegmentBytes },
		"middle segment": func(off int64) bool { return off >= cipherSegmentBytes && off < 2*cipherSegmentBytes },
		"trailing probe": func(off int64) bool { return off == cipherSize(int64(len(plain))) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			h := fx.stored(plain)
			fx.fs.set(func(fs *fakeFS) {
				fs.onReadAt = func(_ *fakeFile, off int64) error {
					if failAt(off) {
						return errInjected
					}
					return nil
				}
			})
			var b budget
			_, err := h.Read(context.Background(), b.acquire)
			require.ErrorIs(t, err, ErrReadFailed)
			require.NotErrorIs(t, err, ErrIntegrity)
			require.ErrorIs(t, err, errInjected)
			_, released := b.counts()
			require.Equal(t, 1, released)
			require.Equal(t, map[string]int64{"io": 1}, fx.take().ReadFailed)
			h.Close(Result{})
			fx.idle()
		})
	}
}

func TestRead_NotReadyAndClosed(t *testing.T) {
	fx := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	fx.fs.set(func(fs *fakeFS) {
		fs.onWrite = func(_ *fakeFile, call int) error {
			if call == 1 {
				close(entered)
				<-release
			}
			return nil
		}
	})
	h := fx.spill(pattern(1000), nil)
	waitClosed(t, entered, "write to block")
	var b budget
	_, err := h.Read(context.Background(), b.acquire)
	require.ErrorIs(t, err, ErrNotReady)
	close(release)
	waitDone(t, h)
	h.Close(Result{Outcome: OutcomeSucceeded})
	_, err = h.Read(context.Background(), b.acquire)
	require.ErrorIs(t, err, ErrClosed)
	acquired, _ := b.counts()
	require.Zero(t, acquired)
	stats := fx.take()
	require.Zero(t, stats.Reads, "a refused call is not a read")
	require.Equal(t, map[string]int64{"not_ready": 2}, stats.ReadFailed)
	fx.idle()
}

// 先拿预算再分配：预算拿不到就什么都不做。
func TestRead_AcquireFails(t *testing.T) {
	fx := newFixture(t)
	h := fx.stored(pattern(1000))
	budgetErr := errors.New("budget exhausted")
	b := &budget{err: budgetErr}
	lease, err := h.Read(context.Background(), b.acquire)
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrAcquire)
	require.ErrorIs(t, err, budgetErr)
	f := fx.fs.file(0)
	f.mu.Lock()
	require.Zero(t, f.reads, "nothing is read without a budget")
	f.mu.Unlock()
	require.Empty(t, fx.s.readSem)
	h.Close(Result{})
	fx.idle()
}

// 读调用卡住：调用方按期返回；读调用返回后预算、读名额、文件引用各归还一次。
func TestRead_StuckReadReturnsOnDeadline(t *testing.T) {
	fx := newFixture(t)
	plain := pattern(1 << 20)
	h := fx.stored(plain)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.fs.set(func(fs *fakeFS) {
		fs.onReadAt = func(*fakeFile, int64) error {
			once.Do(func() { close(entered) })
			<-release
			return nil
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var b budget
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(ctx, b.acquire)
		result <- err
	}()
	waitClosed(t, entered, "read to block")
	cancel()
	require.ErrorIs(t, <-result, ErrReadTimeout)
	acquired, released := b.counts()
	require.Equal(t, 1, acquired)
	require.Zero(t, released, "the stuck read still holds its budget")
	require.Len(t, fx.s.readSem, 1)

	// 请求结束不等这次读。
	h.Close(Result{Outcome: OutcomeLocalFault, Fault: FaultReadTimeout})
	require.Equal(t, 1, fx.s.State().Files)

	close(release)
	fx.idle()
	_, released = b.counts()
	require.Equal(t, 1, released)
	require.Empty(t, fx.s.readSem)
	stats := fx.take()
	require.Equal(t, map[string]int64{"timeout": 1}, stats.ReadFailed)
	require.Equal(t, []GroupOutcome{{Group: 1, LocalFault: 1, Faults: map[string]int64{"read_timeout": 1}, Reads: 1}}, stats.Outcomes)
}

// 预算申请卡住且不理会 ctx：调用方仍按期返回；它返回后预算归还、不分配。
func TestRead_StuckAcquire(t *testing.T) {
	fx := newFixture(t)
	h := fx.stored(pattern(1000))
	entered, release := make(chan struct{}), make(chan struct{})
	b := &budget{hook: func(context.Context) { close(entered); <-release }}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(ctx, b.acquire)
		result <- err
	}()
	waitClosed(t, entered, "acquire to block")
	cancel()
	require.ErrorIs(t, <-result, ErrReadTimeout)
	close(release)
	eventually(t, func() bool { _, released := b.counts(); return released == 1 }, "late budget is returned")
	f := fx.fs.file(0)
	f.mu.Lock()
	require.Zero(t, f.reads, "a budget that arrives after the deadline reads nothing")
	f.mu.Unlock()
	h.Close(Result{})
	fx.idle()
}

// deadlineCtx 有截止时间，但取消回调永远不来——模拟回调被调度延迟。
type deadlineCtx struct {
	context.Context
	deadline time.Time
}

func (c deadlineCtx) Deadline() (time.Time, bool) { return c.deadline, true }

// 期限按时钟判定：ctx 还没被取消也算到期，不分配、不交付，预算归还一次。
func TestRead_DeadlinePassedBeforeCancel(t *testing.T) {
	t.Run("before acquire", func(t *testing.T) {
		fx := newFixture(t)
		h := fx.stored(pattern(1000))
		ctx := deadlineCtx{context.Background(), fx.clk.Now()}
		var b budget
		_, err := h.Read(ctx, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout)
		acquired, _ := b.counts()
		require.Zero(t, acquired)
		require.Empty(t, fx.s.readSem)
		h.Close(Result{})
		fx.idle()
	})

	t.Run("while acquiring", func(t *testing.T) {
		fx := newFixture(t)
		h := fx.stored(pattern(1000))
		ctx := deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}
		b := &budget{hook: func(context.Context) { fx.clk.Skip(2 * time.Second) }}
		_, err := h.Read(ctx, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout)
		acquired, released := b.counts()
		require.Equal(t, 1, acquired)
		require.Equal(t, 1, released)
		f := fx.fs.file(0)
		f.mu.Lock()
		require.Zero(t, f.reads)
		f.mu.Unlock()
		h.Close(Result{})
		fx.idle()
	})

	t.Run("while reading", func(t *testing.T) {
		fx := newFixture(t)
		plain := pattern(1000)
		h := fx.stored(plain)
		ctx := deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}
		var once sync.Once
		fx.fs.set(func(fs *fakeFS) {
			fs.onReadAt = func(*fakeFile, int64) error {
				once.Do(func() { fx.clk.Skip(2 * time.Second) })
				return nil
			}
		})
		var b budget
		lease, err := h.Read(ctx, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout, "a result that is ready after the deadline is not delivered")
		require.Nil(t, lease)
		acquired, released := b.counts()
		require.Equal(t, 1, acquired)
		require.Equal(t, 1, released)
		h.Close(Result{})
		fx.idle()
	})
}

// 读完成与取消同时发生：要么交付要么超时，预算都只归还一次。
func TestRead_DeliveryRacesCancel(t *testing.T) {
	plain := pattern(64 << 10)
	for range 200 {
		fx := newFixture(t)
		h := fx.stored(plain)
		ctx, cancel := context.WithCancel(context.Background())
		var b budget
		go cancel()
		lease, err := h.Read(ctx, b.acquire)
		if err == nil {
			require.True(t, bytes.Equal(plain, lease.Bytes()))
			lease.Release()
		} else {
			require.ErrorIs(t, err, ErrReadTimeout)
		}
		h.Close(Result{})
		fx.idle()
		eventually(t, func() bool { a, r := b.counts(); return a == r }, "every acquired budget is returned once")
		require.Empty(t, fx.s.readSem)
		cancel()
	}
}

// 等读名额、等预算期间调用方 Close：这次读回已持有文件引用，不会读到已关闭的
// 文件；Close 之后的新读回被拒。
func TestRead_CloseWhileWaiting(t *testing.T) {
	fx := newFixture(t, func(c *Config) { c.MaxReaders = 1 })
	plain := pattern(1 << 20)
	h := fx.stored(plain)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.fs.set(func(fs *fakeFS) {
		fs.onReadAt = func(*fakeFile, int64) error {
			once.Do(func() { close(entered); <-release })
			return nil
		}
	})
	type outcome struct {
		data []byte
		err  error
	}
	read := func(ch chan outcome) {
		lease, err := h.Read(context.Background(), (&budget{}).acquire)
		if err != nil {
			ch <- outcome{err: err}
			return
		}
		data := bytes.Clone(lease.Bytes())
		lease.Release()
		ch <- outcome{data: data}
	}
	first, second := make(chan outcome, 1), make(chan outcome, 1)
	go read(first)
	waitClosed(t, entered, "first read to hold the only slot")
	go read(second)
	// 第二次读回在等名额时已持有文件引用。
	eventually(t, func() bool {
		fx.s.mu.Lock()
		defer fx.s.mu.Unlock()
		return h.res.refs == 3
	}, "second read holds a file reference while waiting")

	h.Close(Result{Outcome: OutcomeSucceeded})
	require.False(t, fx.fs.file(0).isClosed())
	_, err := h.Read(context.Background(), (&budget{}).acquire)
	require.ErrorIs(t, err, ErrClosed)

	close(release)
	for _, ch := range []chan outcome{first, second} {
		got := <-ch
		require.NoError(t, got.err)
		require.True(t, bytes.Equal(plain, got.data))
	}
	fx.idle()
	require.True(t, fx.fs.file(0).isClosed())
}

// 读名额耗尽时等待受 ctx 约束；超时返回的读回即使成了最后一个引用持有者，也
// 不会被卡住的文件关闭拖住。
func TestRead_SlotWaitTimesOutWithoutBlockingOnFileClose(t *testing.T) {
	fx := newFixture(t, func(c *Config) { c.MaxReaders = 1 })
	h := fx.stored(pattern(1000))
	closeRelease := make(chan struct{})
	fx.fs.set(func(fs *fakeFS) { fs.onClose = func(*fakeFile) { <-closeRelease } })

	fx.s.readSem <- struct{}{} // 占住唯一的读名额
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(ctx, (&budget{}).acquire)
		result <- err
	}()
	eventually(t, func() bool {
		fx.s.mu.Lock()
		defer fx.s.mu.Unlock()
		return h.res.refs == 2
	}, "the waiting read holds a reference")
	h.Close(Result{})
	cancel()
	select {
	case err := <-result:
		require.ErrorIs(t, err, ErrReadTimeout)
	case <-time.After(waitLimit):
		t.Fatal("a timed-out read must not wait for the file close")
	}
	require.Equal(t, 1, fx.s.State().Files)
	<-fx.s.readSem
	close(closeRelease)
	fx.idle()
}

func TestRead_Concurrent(t *testing.T) {
	fx := newFixture(t, func(c *Config) { c.MaxReaders = 4 })
	plain := pattern(2<<20 + 17)
	h := fx.stored(plain)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lease, err := h.Read(context.Background(), (&budget{}).acquire)
			if err != nil || !bytes.Equal(plain, lease.Bytes()) {
				t.Errorf("concurrent read: %v", err)
				return
			}
			lease.Release()
		}()
	}
	wg.Wait()
	stats := fx.take()
	require.EqualValues(t, 8, stats.Reads)
	require.EqualValues(t, 8, stats.ReadMS.Count)
	h.Close(Result{Outcome: OutcomeSucceeded})
	fx.idle()
}

// ---- 指标 ----

func TestHistogram_Buckets(t *testing.T) {
	var h Histogram
	for _, ms := range []int64{0, 10, 11, 200, 201, 500, 501, 5000, 5001} {
		h.observe(time.Duration(ms) * time.Millisecond)
	}
	// 上界：10、50、100、200、500、1000、5000、其余
	require.Equal(t, [8]int64{2, 1, 0, 1, 2, 1, 1, 1}, h.Buckets)
	require.EqualValues(t, 9, h.Count)
	require.EqualValues(t, 11424, h.SumMS)
}

// 区间计数按事件发生的自然分钟归属；取走即清；瞬时量只在 instant 时附带。
func TestMetrics_BucketedByMinute(t *testing.T) {
	fx := newFixture(t)
	minute0 := fx.clk.Now()

	a := fx.stored(pattern(1000))
	_, reject := fx.spillAs(1, 1, nil, nil)
	require.Equal(t, RejectEmpty, reject)

	fx.clk.Advance(time.Minute)
	fx.s.sampleOnce()
	minute1 := fx.clk.Now()
	lease, err := a.Read(context.Background(), (&budget{}).acquire)
	require.NoError(t, err)
	lease.Release()
	a.Close(Result{Outcome: OutcomeUpstreamFailed})
	a.Close(Result{Outcome: OutcomeUpstreamFailed})
	b := fx.stored(pattern(2000))

	fx.clk.Advance(time.Minute)
	minute2 := fx.clk.Now()
	b.Close(Result{Outcome: OutcomeLocalFault, Fault: "something new"})

	first, ok := fx.s.TakeMinute(minute0, false)
	require.True(t, ok)
	require.EqualValues(t, 1, first.Admitted)
	require.EqualValues(t, 1, first.WriteOK)
	require.EqualValues(t, 1, first.WriteMS.Count)
	require.EqualValues(t, 1, first.SyncMS.Count)
	require.EqualValues(t, cipherSize(1000), first.WrittenBytes)
	require.Equal(t, map[string]int64{"empty": 1}, first.Rejects)
	require.Empty(t, first.Outcomes)
	require.Zero(t, first.Reads)
	require.False(t, first.Instant)
	require.Empty(t, first.SlowState)
	require.Zero(t, first.WrittenTotal)

	second, ok := fx.s.TakeMinute(minute1, false)
	require.True(t, ok)
	require.EqualValues(t, 1, second.Admitted)
	require.EqualValues(t, 1, second.Reads)
	require.Equal(t, []GroupOutcome{{Group: 1, UpstreamFailed: 1, Reads: 1}}, second.Outcomes, "a repeated Close is not counted twice")

	stale, ok := fx.s.TakeMinute(minute2.Add(time.Hour), true)
	require.True(t, ok)
	require.Nil(t, stale.DiskFree, "a stale free-space sample is not reported")
	fx.s.sampleOnce()
	third, ok := fx.s.TakeMinute(minute2, true)
	require.True(t, ok)
	require.Zero(t, third.Admitted)
	require.Equal(t, []GroupOutcome{{Group: 1, LocalFault: 1, Faults: map[string]int64{"other": 1}}}, third.Outcomes)
	require.True(t, third.Instant)
	require.Equal(t, slowNormal, third.SlowState)
	require.EqualValues(t, cipherSize(1000)+cipherSize(2000), third.WrittenTotal)
	require.NotNil(t, third.DiskFree)

	again, ok := fx.s.TakeMinute(minute0, false)
	require.True(t, ok)
	require.Zero(t, again.Admitted, "taking a minute empties it")
	require.Equal(t, MinuteStatsVersion, again.V)

	raw, err := json.Marshal(third)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"instant":true`)
	fx.idle()
}

// 保留窗口：被挤出的分钟是缺测，窗口内没有事件的分钟是真实的零。
func TestMetrics_Retention(t *testing.T) {
	fx := newFixture(t)
	opened := fx.clk.Now()
	_, ok := fx.s.TakeMinute(opened.Add(-time.Minute), false)
	require.False(t, ok, "before the store was opened")

	for range minuteRetention + 2 {
		_, reject := fx.spillAs(1, 1, nil, nil)
		require.Equal(t, RejectEmpty, reject)
		fx.clk.Advance(time.Minute)
	}
	// 现在是第 17 分钟：窗口是第 3..17 分钟，第 0..2 分钟已被挤出。
	for i := range 3 {
		_, ok := fx.s.TakeMinute(opened.Add(time.Duration(i)*time.Minute), false)
		require.False(t, ok, "minute %d was evicted", i)
	}
	kept, ok := fx.s.TakeMinute(opened.Add(3*time.Minute), false)
	require.True(t, ok)
	require.Equal(t, map[string]int64{"empty": 1}, kept.Rejects)
	idle, ok := fx.s.TakeMinute(fx.clk.Now(), false)
	require.True(t, ok)
	require.Empty(t, idle.Rejects, "a minute without events is a real zero")
}

// 稀疏流量：只有一次事件，之后长时间空闲——过期的那一分钟是缺测，不是旧数据。
func TestMetrics_RetentionIsByTimeNotByBucketCount(t *testing.T) {
	fx := newFixture(t)
	opened := fx.clk.Now()
	_, reject := fx.spillAs(1, 1, nil, nil)
	require.Equal(t, RejectEmpty, reject)

	fx.clk.Advance((minuteRetention - 1) * time.Minute)
	fx.s.mu.Lock()
	_, held := fx.s.buckets[minuteOf(opened)]
	fx.s.mu.Unlock()
	require.True(t, held, "still inside the window")

	fx.clk.Advance(15 * time.Minute)
	_, ok := fx.s.TakeMinute(opened, false)
	require.False(t, ok, "the only event is older than the window")
	_, ok = fx.s.TakeMinute(opened.Add(10*time.Minute), false)
	require.False(t, ok, "idle minutes outside the window are missing too")
	recent, ok := fx.s.TakeMinute(fx.clk.Now().Add(-5*time.Minute), false)
	require.True(t, ok)
	require.Empty(t, recent.Rejects)
	fx.s.mu.Lock()
	require.Empty(t, fx.s.buckets, "expired buckets are dropped even without new events")
	fx.s.mu.Unlock()
}

func TestMetrics_OutcomeGroupsAreCapped(t *testing.T) {
	b := newMinuteBucket()
	for group := int64(1); group <= maxOutcomeGroups+50; group++ {
		b.outcome(group, Result{Outcome: OutcomeSucceeded})
	}
	stats := b.snapshot()
	require.True(t, stats.OutcomesTruncated)
	require.LessOrEqual(t, len(stats.Outcomes), maxOutcomeGroups+1)
	var total int64
	for _, g := range stats.Outcomes {
		total += g.Succeeded
	}
	require.EqualValues(t, maxOutcomeGroups+50, total, "overflowing groups are merged, not lost")
}

func TestConfig_Validate(t *testing.T) {
	require.NoError(t, testConfig().validate())
	for name, mutate := range map[string]func(*Config){
		"no dir":              func(c *Config) { c.Dir = "" },
		"zero bytes":          func(c *Config) { c.MaxBytes = 0 },
		"zero free":           func(c *Config) { c.MinFreeBytes = 0 },
		"slow above deadline": func(c *Config) { c.SlowWrite = c.WriteTimeout },
		"writers above files": func(c *Config) { c.MaxWriters = c.MaxFiles + 1 },
		"no readers":          func(c *Config) { c.MaxReaders = 0 },
	} {
		cfg := testConfig()
		mutate(&cfg)
		_, err := open(cfg, newFakeFS(), newFakeClock())
		require.Error(t, err, name)
	}
}

// 取消回调迟迟不来时，等读名额与等读协程都由期限唤醒。
func TestRead_DeadlineWakesWaits(t *testing.T) {
	t.Run("already expired while the slots are taken", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) { c.MaxReaders = 1 })
		h := fx.stored(pattern(1000))
		fx.s.readSem <- struct{}{}
		var b budget
		_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now()}, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout)
		<-fx.s.readSem
		acquired, _ := b.counts()
		require.Zero(t, acquired)
		h.Close(Result{})
		fx.idle()
	})

	t.Run("expires while waiting for a slot", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) { c.MaxReaders = 1 })
		h := fx.stored(pattern(1000))
		fx.s.readSem <- struct{}{}
		result := make(chan error, 1)
		go func() {
			_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}, (&budget{}).acquire)
			result <- err
		}()
		eventually(t, func() bool {
			fx.s.mu.Lock()
			defer fx.s.mu.Unlock()
			return h.res.refs == 2
		}, "the read is waiting for a slot")
		fx.clk.Advance(time.Second)
		select {
		case err := <-result:
			require.ErrorIs(t, err, ErrReadTimeout)
		case <-time.After(waitLimit):
			t.Fatal("the deadline must wake a read that waits for a slot")
		}
		<-fx.s.readSem
		h.Close(Result{})
		fx.idle()
	})

	for name, block := range map[string]func(fx *fixture, b *budget, entered, release chan struct{}){
		"expires while acquire is stuck": func(_ *fixture, b *budget, entered, release chan struct{}) {
			b.hook = func(context.Context) { close(entered); <-release }
		},
		"expires while the read is stuck": func(fx *fixture, _ *budget, entered, release chan struct{}) {
			var once sync.Once
			fx.fs.set(func(fs *fakeFS) {
				fs.onReadAt = func(*fakeFile, int64) error {
					once.Do(func() { close(entered) })
					<-release
					return nil
				}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			h := fx.stored(pattern(1000))
			entered, release := make(chan struct{}), make(chan struct{})
			b := &budget{}
			block(fx, b, entered, release)
			result := make(chan error, 1)
			go func() {
				_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}, b.acquire)
				result <- err
			}()
			waitClosed(t, entered, "worker to block")
			fx.clk.Advance(time.Second)
			select {
			case err := <-result:
				require.ErrorIs(t, err, ErrReadTimeout)
			case <-time.After(waitLimit):
				t.Fatal("the deadline must wake a read whose worker is stuck")
			}
			close(release)
			h.Close(Result{})
			fx.idle()
			eventually(t, func() bool { a, r := b.counts(); return a == 1 && r == 1 }, "the budget is returned exactly once")
			require.Empty(t, fx.s.readSem)
		})
	}
}

// 过了期限才出现的失败也统一报超时，不归到别的故障类型。
func TestRead_FailureAfterDeadlineIsATimeout(t *testing.T) {
	t.Run("acquire fails late", func(t *testing.T) {
		fx := newFixture(t)
		h := fx.stored(pattern(1000))
		b := &budget{err: errInjected, hook: func(context.Context) { fx.clk.Skip(2 * time.Second) }}
		_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout)
		require.NotErrorIs(t, err, ErrAcquire)
		require.Equal(t, map[string]int64{"timeout": 1}, fx.take().ReadFailed)
		h.Close(Result{})
		fx.idle()
	})

	t.Run("read fails late", func(t *testing.T) {
		fx := newFixture(t)
		h := fx.stored(pattern(1000))
		fx.fs.set(func(fs *fakeFS) {
			fs.onReadAt = func(*fakeFile, int64) error {
				fx.clk.Skip(2 * time.Second)
				return errInjected
			}
		})
		var b budget
		_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}, b.acquire)
		require.ErrorIs(t, err, ErrReadTimeout)
		require.NotErrorIs(t, err, ErrReadFailed)
		acquired, released := b.counts()
		require.Equal(t, 1, acquired)
		require.Equal(t, 1, released)
		h.Close(Result{})
		fx.idle()
	})
}

// 归还预算的回调卡住：已超时的调用方不等它；放行后预算只归还一次。
func TestRead_BlockedBudgetReleaseDoesNotHoldTheCaller(t *testing.T) {
	fx := newFixture(t)
	h := fx.stored(pattern(1000))
	var once sync.Once
	fx.fs.set(func(fs *fakeFS) {
		fs.onReadAt = func(*fakeFile, int64) error {
			once.Do(func() { fx.clk.Skip(2 * time.Second) })
			return nil
		}
	})
	entered, proceed := make(chan struct{}), make(chan struct{})
	var released counter
	acquire := func(context.Context, int64) (func(), error) {
		return func() {
			close(entered)
			<-proceed
			released.inc()
		}, nil
	}
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(deadlineCtx{context.Background(), fx.clk.Now().Add(time.Second)}, acquire)
		result <- err
	}()
	select {
	case err := <-result:
		require.ErrorIs(t, err, ErrReadTimeout)
	case <-time.After(waitLimit):
		t.Fatal("a timed-out read must not wait for the budget release callback")
	}
	waitClosed(t, entered, "release callback to start")
	require.Zero(t, released.get())
	close(proceed)
	eventually(t, func() bool { return released.get() == 1 }, "the budget is returned once")
	h.Close(Result{})
	fx.idle()
}

// reentrantErr 的 Is 会回头查询 Store：失败归类不能在持有 Store 锁时进行。
type reentrantErr struct{ s *Store }

func (e reentrantErr) Error() string { return "reentrant" }
func (e reentrantErr) Is(error) bool { e.s.State(); return false }

func TestRead_ClassifiesFailuresOutsideTheStoreLock(t *testing.T) {
	fx := newFixture(t)
	h := fx.stored(pattern(1000))
	b := &budget{err: reentrantErr{fx.s}}
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(context.Background(), b.acquire)
		result <- err
	}()
	select {
	case err := <-result:
		require.ErrorIs(t, err, ErrAcquire)
	case <-time.After(waitLimit):
		t.Fatal("Read deadlocked while classifying an external error")
	}
	require.Equal(t, map[string]int64{"acquire": 1}, fx.take().ReadFailed)
	h.Close(Result{})
	fx.idle()
}

// blockingErr 的 Is 永远不返回：读回不得为了归类失败而去调用它。
type blockingErr struct{ forever chan struct{} }

func (e blockingErr) Error() string { return "blocking" }
func (e blockingErr) Is(error) bool { <-e.forever; return false }

func TestRead_DoesNotWalkExternalErrorChains(t *testing.T) {
	fx := newFixture(t)
	h := fx.stored(pattern(1000))
	b := &budget{err: blockingErr{make(chan struct{})}}
	result := make(chan error, 1)
	go func() {
		_, err := h.Read(context.Background(), b.acquire)
		result <- err
	}()
	select {
	case err := <-result:
		require.Error(t, err)
	case <-time.After(waitLimit):
		t.Fatal("Read must not call into an external error to classify it")
	}
	require.Equal(t, map[string]int64{"acquire": 1}, fx.take().ReadFailed)
	h.Close(Result{})
	fx.idle()
}
