//go:build unit

package bodyspill

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const firstSegmentPlain = cipherSegmentBytes - cipherHeaderBytes - cipherTagBytes

// 各边界大小：加解密往返、密文长度与预测一致、磁盘上没有明文。
func TestSpill_RoundTripAndCipherSize(t *testing.T) {
	sizes := []int{
		1, 15, 4096,
		firstSegmentPlain - 1, firstSegmentPlain, firstSegmentPlain + 1,
		firstSegmentPlain + (cipherSegmentBytes - cipherTagBytes) - 1,
		firstSegmentPlain + (cipherSegmentBytes - cipherTagBytes),
		firstSegmentPlain + (cipherSegmentBytes - cipherTagBytes) + 1,
		3<<20 + 123,
	}
	for _, size := range sizes {
		fx := newFixture(t)
		plain := pattern(size)
		copy(plain, "PLAINTEXT-MARKER-0123456789")
		var hold counter
		h := fx.spill(plain, &hold)
		waitDone(t, h)
		require.NoError(t, h.Err(), "size %d", size)
		require.True(t, h.Ready())
		require.EqualValues(t, size, h.PlainSize())

		stored := fx.fs.file(0).bytes()
		require.EqualValues(t, cipherSize(int64(size)), len(stored), "size %d", size)
		if size >= 27 {
			require.False(t, bytes.Contains(stored, []byte("PLAINTEXT-MARKER-0123456789")))
		}

		var b budget
		lease, err := h.Read(context.Background(), b.acquire)
		require.NoError(t, err, "size %d", size)
		require.True(t, bytes.Equal(plain, lease.Bytes()), "size %d", size)
		lease.Release()
		lease.Release()
		acquired, released := b.counts()
		require.Equal(t, 1, acquired)
		require.Equal(t, 1, released)

		h.Close(Result{Outcome: OutcomeSucceeded})
		fx.idle()
		require.Equal(t, 1, hold.get())
		require.True(t, fx.fs.file(0).isClosed())
	}
}

// 准入的各个闸门，逐条。
func TestSpill_Gates(t *testing.T) {
	plain := pattern(100 << 10)
	reserve := reservedSize(int64(len(plain)))

	// 让所有写入卡住，资源就一直占着。
	blockWrites := func(fx *fixture) chan struct{} {
		release := make(chan struct{})
		fx.fs.set(func(fs *fakeFS) { fs.onWrite = func(*fakeFile, int) error { <-release; return nil } })
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		return release
	}

	t.Run("empty and too large", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) { c.MaxBodyBytes = 1 << 20 })
		_, reject := fx.spillAs(1, 1, nil, nil)
		require.Equal(t, RejectEmpty, reject)
		_, reject = fx.spillAs(1, 1, pattern(1<<20+1), nil)
		require.Equal(t, RejectTooLarge, reject)
		// 大数组上的小切片：按底层分配判断。
		big := pattern(2 << 20)
		_, reject = fx.spillAs(1, 1, big[:10], nil)
		require.Equal(t, RejectTooLarge, reject)
		// 调用方申报的实际持有量超限。
		_, reject = fx.s.Spill(SpillRequest{UserID: 1, Plain: pattern(10), HeldBytes: 1<<20 + 1})
		require.Equal(t, RejectTooLarge, reject)
		h, reject := fx.spillAs(1, 1, pattern(1<<20), nil)
		require.Equal(t, RejectNone, reject)
		waitDone(t, h)
		h.Close(Result{})
		fx.idle()
		require.Equal(t, map[string]int64{"empty": 1, "too_large": 3}, fx.take().Rejects)
	})

	t.Run("closed and blocked", func(t *testing.T) {
		fx := newFixture(t)
		fx.s.SetBlocked(BlockBreaker, true)
		fx.s.SetBlocked(BlockOperator, true)
		_, reject := fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectBlocked, reject)
		require.Equal(t, []string{"breaker", "operator"}, fx.s.State().Blocked)
		fx.s.SetBlocked(BlockBreaker, false)
		_, reject = fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectBlocked, reject, "the other reason still blocks")
		fx.s.SetBlocked(BlockOperator, false)

		h := fx.spill(plain, nil)
		waitDone(t, h)
		fx.s.Close()
		_, reject = fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectClosed, reject)
		// 关闭后已有的 Handle 仍可读回、照常回收。
		lease, err := h.Read(context.Background(), (&budget{}).acquire)
		require.NoError(t, err)
		require.True(t, bytes.Equal(plain, lease.Bytes()))
		lease.Release()
		h.Close(Result{Outcome: OutcomeSucceeded})
		fx.idle()
	})

	t.Run("writers", func(t *testing.T) {
		fx := newFixture(t)
		release := blockWrites(fx)
		admitted, rejects := spillConcurrently(fx, 64, func(int) int64 { return 1 }, plain)
		require.Len(t, admitted, 4)
		require.Equal(t, map[Reject]int{RejectWriters: 60}, rejects)
		require.Equal(t, 4, fx.s.State().Writing)
		close(release)
		closeAll(t, admitted)
		fx.idle()
	})

	t.Run("files", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) { c.MaxWriters, c.MaxFiles = 3, 3 })
		var live []*Handle
		for range 3 {
			h := fx.spill(plain, nil)
			waitDone(t, h)
			live = append(live, h)
		}
		eventually(t, func() bool { return fx.s.State().Writing == 0 }, "writers return")
		_, reject := fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectFiles, reject)
		// 关闭一个之后名额可复用。
		live[0].Close(Result{})
		eventually(t, func() bool { return fx.s.State().Files == 2 }, "file slot returns")
		h := fx.spill(plain, nil)
		waitDone(t, h)
		closeAll(t, append(live[1:], h))
		fx.idle()
	})

	t.Run("global quota", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) {
			c.MaxBytes, c.MaxUserBytes = 10*reserve, 10*reserve
			c.MaxWriters, c.MaxFiles = 64, 64
		})
		release := blockWrites(fx)
		admitted, rejects := spillConcurrently(fx, 64, func(i int) int64 { return int64(i) }, plain)
		require.Len(t, admitted, 10, "exactly the limit, not one byte more")
		require.Equal(t, map[Reject]int{RejectQuotaGlobal: 54}, rejects)
		require.Equal(t, 10*reserve, fx.s.State().DiskBytes)
		close(release)
		closeAll(t, admitted)
		fx.idle()
	})

	t.Run("user quota is capped at half of the global limit", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) {
			c.MaxBytes, c.MaxUserBytes = 10*reserve, 100*reserve
			c.MaxWriters, c.MaxFiles = 64, 64
		})
		release := blockWrites(fx)
		admitted, rejects := spillConcurrently(fx, 32, func(int) int64 { return 7 }, plain)
		require.Len(t, admitted, 5)
		require.Equal(t, map[Reject]int{RejectQuotaUser: 27}, rejects)
		// 另一个用户不受影响。
		h, reject := fx.spillAs(8, 1, plain, nil)
		require.Equal(t, RejectNone, reject)
		close(release)
		closeAll(t, append(admitted, h))
		fx.idle()
	})
}

func spillConcurrently(fx *fixture, n int, user func(i int) int64, plain []byte) ([]*Handle, map[Reject]int) {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		admitted []*Handle
		rejects  = map[Reject]int{}
		start    = make(chan struct{})
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h, reject := fx.spillAs(user(i), 1, plain, nil)
			mu.Lock()
			defer mu.Unlock()
			if reject == RejectNone {
				admitted = append(admitted, h)
			} else {
				rejects[reject]++
			}
		}()
	}
	close(start)
	wg.Wait()
	return admitted, rejects
}

func closeAll(t *testing.T, handles []*Handle) {
	t.Helper()
	for _, h := range handles {
		waitDone(t, h)
		h.Close(Result{Outcome: OutcomeSucceeded})
	}
}

// 写盘未成功时，文件、额度、名额随写协程返回立即归还，不等调用方 Close。
func TestSpill_FailureReleasesBeforeClose(t *testing.T) {
	t.Run("create fails", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) { fs.createErr = errInjected })
		var hold counter
		h := fx.spill(pattern(1000), &hold)
		waitDone(t, h)
		require.ErrorIs(t, h.Err(), ErrWriteFailed)
		require.ErrorIs(t, h.Err(), errInjected)
		require.False(t, h.Ready())
		fx.idle()
		require.Equal(t, 1, hold.get())
		_, err := h.Read(context.Background(), (&budget{}).acquire)
		require.ErrorIs(t, err, ErrWriteFailed)
		h.Close(Result{Outcome: OutcomeUpstreamFailed})
		h.Close(Result{Outcome: OutcomeUpstreamFailed})
		fx.idle()
		stats := fx.take()
		require.EqualValues(t, 1, stats.WriteFailed)
		require.Empty(t, stats.Outcomes, "a body that never reached disk has no terminal state")
	})

	t.Run("write fails", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) { fs.onWrite = func(*fakeFile, int) error { return errInjected } })
		var hold counter
		h := fx.spill(pattern(3<<20), &hold)
		waitDone(t, h)
		require.ErrorIs(t, h.Err(), ErrWriteFailed)
		fx.idle()
		require.Equal(t, 1, hold.get())
		require.Equal(t, 1, fx.fs.file(0).writeCalls(), "no further write after the first failure")
		require.True(t, fx.fs.file(0).isClosed())
		h.Close(Result{})
		fx.idle()
	})
}

// 挂载点剩余空间：未知、过期、不足、未体现的预留。
func TestSpill_DiskFree(t *testing.T) {
	plain := pattern(100 << 10)
	reserve := reservedSize(int64(len(plain)))

	t.Run("unknown and stale", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) { fs.statErr = errInjected })
		fx.s.sampleOnce()
		_, reject := fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskUnknown, reject, "a failed sample is unknown at once")

		fx.fs.set(func(fs *fakeFS) { fs.statErr = nil })
		fx.s.sampleOnce()
		h := fx.spill(plain, nil)
		closeAll(t, []*Handle{h})

		fx.clk.Advance(diskSampleStale + time.Second)
		_, reject = fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskUnknown, reject, "a stale sample is unknown")
		fx.s.sampleOnce()
		closeAll(t, []*Handle{fx.spill(plain, nil)})
		fx.idle()
	})

	t.Run("reservations not yet in the sample are deducted", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) { fs.free = fx.s.cfg.MinFreeBytes + 2*reserve + reserve/2 })
		fx.s.sampleOnce()
		a, b := fx.spill(plain, nil), fx.spill(plain, nil)
		_, reject := fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskFree, reject)
		closeAll(t, []*Handle{a, b})
		fx.idle()
		// 文件已关闭、额度已归还，但采样没更新：仍按保守值拒绝。
		_, reject = fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskFree, reject)
		fx.s.sampleOnce()
		closeAll(t, []*Handle{fx.spill(plain, nil)})
		fx.idle()
	})

	// 复现：上次采样之后写完的文件，在下一次采样「进行中」不能被提前免扣。
	t.Run("a sample in flight does not forgive finished writes early", func(t *testing.T) {
		fx := newFixture(t)
		min := fx.s.cfg.MinFreeBytes
		fx.fs.set(func(fs *fakeFS) { fs.free = min + 3*reserve })
		fx.s.sampleOnce()

		a := fx.spill(plain, nil)
		waitDone(t, a)
		eventually(t, func() bool { return fx.s.State().Writing == 0 }, "write a finishes")

		entered, proceed := make(chan struct{}), make(chan struct{})
		fx.fs.set(func(fs *fakeFS) {
			fs.statHook = func() { close(entered); <-proceed }
		})
		sampled := make(chan struct{})
		go func() { fx.s.sampleOnce(); close(sampled) }()
		waitClosed(t, entered, "statfs to start")

		// 采样进行中：a 仍被扣，所以只能再进 2 份；第 2 份计入候选扣减量。
		b, c := fx.spill(plain, nil), fx.spill(plain, nil)
		_, reject := fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskFree, reject)

		// 新采样已体现 a（剩余少了一份），成功后只扣采样期间准入的 b、c。
		fx.fs.set(func(fs *fakeFS) { fs.free = min + 2*reserve; fs.statHook = nil })
		close(proceed)
		waitClosed(t, sampled, "sample to finish")
		fx.s.mu.Lock()
		require.Equal(t, 2*reserve, fx.s.diskDeduct)
		require.Equal(t, min+2*reserve, fx.s.diskFree)
		fx.s.mu.Unlock()
		_, reject = fx.spillAs(1, 1, plain, nil)
		require.Equal(t, RejectDiskFree, reject)
		closeAll(t, []*Handle{a, b, c})
		fx.idle()
	})
}

// 一次写调用卡住：500ms 暂停，5 秒放弃，资源在调用返回后才归还，且不再写后续段。
func TestSpill_StuckWrite(t *testing.T) {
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
	var hold counter
	h := fx.spill(pattern(3<<20), &hold)
	waitClosed(t, entered, "first write call")

	fx.clk.Advance(499 * time.Millisecond)
	require.Equal(t, slowNormal, fx.s.State().SlowState)
	fx.clk.Advance(time.Millisecond)
	require.Equal(t, slowPaused, fx.s.State().SlowState, "a call that never returns still trips")
	_, reject := fx.spillAs(1, 1, pattern(10), nil)
	require.Equal(t, RejectSlowPaused, reject)

	fx.clk.Advance(4500 * time.Millisecond)
	waitDone(t, h)
	require.ErrorIs(t, h.Err(), ErrWriteAbandoned)
	require.False(t, h.Ready())
	st := fx.s.State()
	require.Equal(t, 1, st.Writing, "abandoning is a decision, not a release")
	require.Equal(t, 1, st.Cleaning, "an abandoned write that is still stuck counts as cleaning up")
	require.Equal(t, 1, st.Files)
	require.Positive(t, st.DiskBytes)
	require.Zero(t, hold.get())

	close(release)
	fx.idle()
	require.Equal(t, 1, hold.get())
	require.Equal(t, 1, fx.fs.file(0).writeCalls(), "no segment is written after the abandon")
	require.True(t, fx.fs.file(0).isClosed())
	stats := fx.take()
	require.EqualValues(t, 1, stats.WriteAbandoned)
	require.Zero(t, stats.WriteOK)
	h.Close(Result{})
	fx.idle()
}

// 建文件卡住同样触发暂停与放弃；放行后不写任何字节。
func TestSpill_StuckCreate(t *testing.T) {
	fx := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	fx.fs.set(func(fs *fakeFS) { fs.createHook = func() { close(entered); <-release } })
	var hold counter
	h := fx.spill(pattern(1000), &hold)
	waitClosed(t, entered, "create call")
	fx.clk.Advance(5 * time.Second)
	waitDone(t, h)
	require.ErrorIs(t, h.Err(), ErrWriteAbandoned)
	require.Equal(t, slowPaused, fx.s.State().SlowState)
	close(release)
	fx.idle()
	require.Equal(t, 1, hold.get())
	require.Zero(t, fx.fs.file(0).writeCalls())
}

// 定时器回调被调度延迟：调用返回后的耗时复核照样判慢写与放弃。
func TestSpill_LateTimerCallbacks(t *testing.T) {
	t.Run("slow write", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) {
			fs.onWrite = func(_ *fakeFile, call int) error {
				if call == 1 {
					fx.clk.Skip(600 * time.Millisecond)
				}
				return nil
			}
		})
		h := fx.spill(pattern(1000), nil)
		waitDone(t, h)
		require.NoError(t, h.Err(), "slow is not failed")
		require.Equal(t, slowPaused, fx.s.State().SlowState)
		require.EqualValues(t, 1, fx.take().SlowTrips)
		h.Close(Result{})
		fx.idle()
	})

	t.Run("deadline", func(t *testing.T) {
		fx := newFixture(t)
		fx.fs.set(func(fs *fakeFS) {
			fs.onWrite = func(_ *fakeFile, call int) error {
				if call == 1 {
					fx.clk.Skip(6 * time.Second)
				}
				return nil
			}
		})
		h := fx.spill(pattern(3<<20), nil)
		waitDone(t, h)
		require.ErrorIs(t, h.Err(), ErrWriteAbandoned, "the abandon timer never fired, the clock check did")
		fx.idle()
		require.Equal(t, 1, fx.fs.file(0).writeCalls())
	})
}

// 并发写入里只有一笔卡住：别的写入返回不会让它的看门狗失效。
func TestSpill_WatchdogIsPerCall(t *testing.T) {
	fx := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.fs.set(func(fs *fakeFS) {
		fs.onWrite = func(f *fakeFile, _ int) error {
			if f == fs.files[0] {
				once.Do(func() { close(entered) })
				<-release
			}
			return nil
		}
	})
	stuck := fx.spill(pattern(1000), nil)
	waitClosed(t, entered, "stuck write")
	for range 3 {
		h := fx.spill(pattern(1000), nil)
		waitDone(t, h)
		require.NoError(t, h.Err())
		h.Close(Result{})
	}
	require.Equal(t, slowNormal, fx.s.State().SlowState)
	fx.clk.Advance(500 * time.Millisecond)
	require.Equal(t, slowPaused, fx.s.State().SlowState)
	close(release)
	waitDone(t, stuck)
	stuck.Close(Result{})
	fx.idle()
}

// 慢写状态机：暂停 → 可试写 → 唯一试写 → 恢复或再次暂停。
func TestSlowWrite_Trial(t *testing.T) {
	pause := func(fx *fixture) {
		fx.t.Helper()
		fx.s.tripSlow()
		require.Equal(fx.t, slowPaused, fx.s.State().SlowState)
	}

	t.Run("recovers on a fast trial", func(t *testing.T) {
		fx := newFixture(t)
		pause(fx)
		fx.clk.Advance(29 * time.Second)
		require.Equal(t, slowPaused, fx.s.State().SlowState)
		fx.clk.Advance(time.Second)
		require.Equal(t, slowTrialReady, fx.s.State().SlowState)
		fx.s.sampleOnce()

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
		trial := fx.spill(pattern(100), nil)
		waitClosed(t, entered, "trial write")
		require.Equal(t, slowTrial, fx.s.State().SlowState)
		_, reject := fx.spillAs(1, 1, pattern(100), nil)
		require.Equal(t, RejectTrialBusy, reject, "only one trial at a time")

		fx.clk.Advance(400 * time.Millisecond)
		fx.fs.set(func(fs *fakeFS) { fs.onWrite = nil })
		close(release)
		waitDone(t, trial)
		require.NoError(t, trial.Err())
		require.Equal(t, slowNormal, fx.s.State().SlowState)
		// 试写的定时器此后到期也不改变状态。
		fx.clk.Advance(time.Second)
		require.Equal(t, slowNormal, fx.s.State().SlowState)
		stats := fx.take()
		require.EqualValues(t, 1, stats.TrialOK)
		require.Zero(t, stats.TrialFailed)
		trial.Close(Result{})
		fx.idle()
	})

	t.Run("a trial that succeeds after 800ms goes back to paused", func(t *testing.T) {
		fx := newFixture(t)
		pause(fx)
		fx.clk.Advance(30 * time.Second)
		fx.s.sampleOnce()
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
		trial := fx.spill(pattern(100), nil)
		waitClosed(t, entered, "trial write")
		fx.clk.Advance(800 * time.Millisecond)
		require.Equal(t, slowPaused, fx.s.State().SlowState)
		close(release)
		waitDone(t, trial)
		require.NoError(t, trial.Err(), "the write itself still succeeded")
		require.True(t, trial.Ready())
		require.Equal(t, slowPaused, fx.s.State().SlowState, "a late success does not recover")
		require.EqualValues(t, 1, fx.take().TrialFailed)
		// 重新计 30 秒。
		fx.clk.Advance(29 * time.Second)
		require.Equal(t, slowPaused, fx.s.State().SlowState)
		fx.clk.Advance(2 * time.Second)
		require.Equal(t, slowTrialReady, fx.s.State().SlowState)
		trial.Close(Result{})
		fx.idle()
	})

	t.Run("a failed trial pauses again", func(t *testing.T) {
		fx := newFixture(t)
		pause(fx)
		fx.clk.Advance(30 * time.Second)
		fx.s.sampleOnce()
		fx.fs.set(func(fs *fakeFS) { fs.createErr = errInjected })
		trial := fx.spill(pattern(100), nil)
		waitDone(t, trial)
		require.Equal(t, slowPaused, fx.s.State().SlowState)
		fx.idle()
	})

	t.Run("a trial rejected by another gate keeps the token", func(t *testing.T) {
		fx := newFixture(t, func(c *Config) { c.MaxBodyBytes = 1000 })
		pause(fx)
		fx.clk.Advance(30 * time.Second)
		fx.s.sampleOnce()
		fx.fs.set(func(fs *fakeFS) { fs.statErr = errInjected })
		fx.s.sampleOnce()
		_, reject := fx.spillAs(1, 1, pattern(100), nil)
		require.Equal(t, RejectDiskUnknown, reject)
		require.Equal(t, slowTrialReady, fx.s.State().SlowState)
	})

	t.Run("no trial while blocked from outside", func(t *testing.T) {
		fx := newFixture(t)
		pause(fx)
		fx.s.SetBlocked(BlockBreaker, true)
		fx.clk.Advance(30 * time.Second)
		fx.s.sampleOnce()
		_, reject := fx.spillAs(1, 1, pattern(100), nil)
		require.Equal(t, RejectBlocked, reject)
		require.Equal(t, slowTrialReady, fx.s.State().SlowState, "the token is not handed out")
		fx.s.SetBlocked(BlockBreaker, false)
		trial := fx.spill(pattern(100), nil)
		waitDone(t, trial)
		require.Equal(t, slowNormal, fx.s.State().SlowState)
		trial.Close(Result{})
		fx.idle()
	})

	t.Run("tripping while paused does not restart the wait", func(t *testing.T) {
		fx := newFixture(t)
		pause(fx)
		fx.clk.Advance(20 * time.Second)
		fx.s.tripSlow()
		fx.clk.Advance(10 * time.Second)
		require.Equal(t, slowTrialReady, fx.s.State().SlowState)
	})
}

// 调用方在写盘结果未定时 Close：结果立即定为提前关闭，写协程不再写，资源在它
// 返回后归还。
func TestHandle_CloseBeforeWriteResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(fs *fakeFS, entered, release chan struct{})
	}{
		{"stuck in write", func(fs *fakeFS, entered, release chan struct{}) {
			fs.onWrite = func(_ *fakeFile, call int) error {
				if call == 1 {
					close(entered)
					<-release
				}
				return nil
			}
		}},
		{"stuck in create", func(fs *fakeFS, entered, release chan struct{}) {
			fs.createHook = func() { close(entered); <-release }
		}},
		{"write then fails", func(fs *fakeFS, entered, release chan struct{}) {
			fs.onWrite = func(_ *fakeFile, call int) error {
				if call == 1 {
					close(entered)
					<-release
				}
				return errInjected
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			fx.fs.set(func(fs *fakeFS) { tc.setup(fs, entered, release) })
			var hold counter
			h := fx.spill(pattern(3<<20), &hold)
			waitClosed(t, entered, "writer to block")

			h.Close(Result{Outcome: OutcomeCanceled})
			waitDone(t, h)
			require.ErrorIs(t, h.Err(), ErrClosed)
			require.False(t, h.Ready())
			_, err := h.Read(context.Background(), (&budget{}).acquire)
			require.ErrorIs(t, err, ErrClosed)
			require.Zero(t, hold.get(), "the writer still references the body")
			require.Equal(t, 1, fx.s.State().Writing)
			require.Equal(t, 1, fx.s.State().Cleaning)

			// 放弃定时器此后到期不改变结果。
			fx.clk.Advance(6 * time.Second)
			require.ErrorIs(t, h.Err(), ErrClosed)

			close(release)
			fx.idle()
			require.Equal(t, 1, hold.get())
			if f := fx.fs.file(0); f != nil {
				require.LessOrEqual(t, f.writeCalls(), 1, "nothing is written after the close")
			}
			h.Close(Result{Outcome: OutcomeCanceled})
			stats := fx.take()
			require.EqualValues(t, 1, stats.WriteCanceled)
			require.Zero(t, stats.WriteOK+stats.WriteFailed+stats.WriteAbandoned)
			require.Empty(t, stats.Outcomes)
		})
	}
}

// 放弃定时器与 Close 并发：结果只定一次，资源各归还一次。
func TestHandle_AbandonRacesClose(t *testing.T) {
	for range 50 {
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
		var hold counter
		h := fx.spill(pattern(2<<20), &hold)
		waitClosed(t, entered, "writer to block")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); fx.clk.Advance(5 * time.Second) }()
		go func() { defer wg.Done(); h.Close(Result{Outcome: OutcomeCanceled}) }()
		wg.Wait()
		waitDone(t, h)
		close(release)
		fx.idle()
		require.Equal(t, 1, hold.get())
		stats := fx.take()
		require.EqualValues(t, 1, stats.WriteAbandoned+stats.WriteCanceled)
		require.Empty(t, stats.Outcomes)
	}
}

// 写盘成功后：后台刷盘与丢缓存各一次；Close 之后文件关闭、额度归还。
func TestHandle_SyncAndCloseAfterSuccess(t *testing.T) {
	fx := newFixture(t)
	var hold counter
	h := fx.spill(pattern(1<<20), &hold)
	waitDone(t, h)
	eventually(t, func() bool { return fx.s.State().Writing == 0 }, "background sync finishes")
	f := fx.fs.file(0)
	f.mu.Lock()
	require.Equal(t, 1, f.syncs)
	require.Equal(t, 1, f.drops)
	f.mu.Unlock()
	require.Equal(t, 1, hold.get())
	st := fx.s.State()
	require.Equal(t, 1, st.Live)
	require.EqualValues(t, 1<<20, st.LiveBytes)
	require.False(t, f.isClosed())

	h.Close(Result{Outcome: OutcomeSucceeded})
	fx.idle()
	require.True(t, f.isClosed())
}

// 文件关闭卡住：Close 立即返回，名额与额度在关闭返回后才归还。
func TestHandle_BlockedFileCloseDoesNotBlockCaller(t *testing.T) {
	fx := newFixture(t)
	release := make(chan struct{})
	fx.fs.set(func(fs *fakeFS) { fs.onClose = func(*fakeFile) { <-release } })
	h := fx.spill(pattern(1000), nil)
	waitDone(t, h)
	eventually(t, func() bool { return fx.s.State().Writing == 0 }, "background sync finishes")

	returned := make(chan struct{})
	go func() { h.Close(Result{Outcome: OutcomeSucceeded}); close(returned) }()
	waitClosed(t, returned, "Close to return while the file close is stuck")
	st := fx.s.State()
	require.Equal(t, 1, st.Files, "the slot is held until the close returns")
	require.Positive(t, st.DiskBytes)
	require.Zero(t, st.Live)

	close(release)
	fx.idle()
}
