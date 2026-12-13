//go:build unit

package bodyspill

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeClock 是手动推进的时钟。Advance 按时间顺序同步触发到期的定时器；Skip 只
// 挪动当前时间而不触发，用来模拟「期限已过、回调还没被调度」。
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 13, 10, 0, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		active := !t.stopped && !t.fired
		t.stopped = true
		return active
	}
}

func (c *fakeClock) Skip(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	for {
		var next *fakeTimer
		for _, t := range c.timers {
			if t.stopped || t.fired || t.at.After(target) {
				continue
			}
			if next == nil || t.at.Before(next.at) {
				next = t
			}
		}
		if next == nil {
			break
		}
		next.fired = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		c.mu.Unlock()
		next.f()
		c.mu.Lock()
	}
	if target.After(c.now) {
		c.now = target
	}
	c.mu.Unlock()
}

// fakeFS 是内存里的文件系统。各钩子在文件调用进入时执行，可以阻塞或返回错误。
type fakeFS struct {
	mu        sync.Mutex
	free      int64
	statErr   error
	statHook  func()
	createErr error
	// createHook 在建文件时调用；onWrite/onReadAt/onClose 会被拷给新文件。
	createHook func()
	onWrite    func(f *fakeFile, call int) error
	onReadAt   func(f *fakeFile, off int64) error
	onClose    func(f *fakeFile)
	files      []*fakeFile
	cleaned    int
}

func newFakeFS() *fakeFS { return &fakeFS{free: 1 << 40} }

func (fs *fakeFS) createAnon(string) (spillFile, error) {
	fs.mu.Lock()
	hook, err := fs.createHook, fs.createErr
	fs.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f := &fakeFile{fs: fs}
	fs.files = append(fs.files, f)
	return f, nil
}

func (fs *fakeFS) statfs(string) (int64, error) {
	fs.mu.Lock()
	hook := fs.statHook
	fs.mu.Unlock()
	if hook != nil {
		hook()
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.free, fs.statErr
}

func (fs *fakeFS) cleanup(string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.cleaned++
	return nil
}

func (fs *fakeFS) file(i int) *fakeFile {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if i >= len(fs.files) {
		return nil
	}
	return fs.files[i]
}

func (fs *fakeFS) set(f func(fs *fakeFS)) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f(fs)
}

type fakeFile struct {
	fs     *fakeFS
	mu     sync.Mutex
	data   []byte
	writes int
	reads  int
	syncs  int
	drops  int
	closed bool
}

func (f *fakeFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.writes++
	call := f.writes
	f.mu.Unlock()
	f.fs.mu.Lock()
	hook := f.fs.onWrite
	f.fs.mu.Unlock()
	if hook != nil {
		if err := hook(f, call); err != nil {
			return 0, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = append(f.data, p...)
	return len(p), nil
}

func (f *fakeFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()
	f.fs.mu.Lock()
	hook := f.fs.onReadAt
	f.fs.mu.Unlock()
	if hook != nil {
		if err := hook(f, off); err != nil {
			return 0, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if off >= int64(len(f.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *fakeFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	return nil
}

func (f *fakeFile) DropCache() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops++
	return nil
}

func (f *fakeFile) Close() error {
	f.fs.mu.Lock()
	hook := f.fs.onClose
	f.fs.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeFile) bytes() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.data)
}

func (f *fakeFile) setBytes(b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = b
}

func (f *fakeFile) writeCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *fakeFile) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// ---- 测试装置 ----

func testConfig() Config {
	return Config{
		Dir:          "/spill",
		MaxBytes:     1 << 30,
		MaxUserBytes: 1 << 30,
		MinFreeBytes: 1 << 20,
		MaxBodyBytes: 64 << 20,
		WriteTimeout: 5 * time.Second,
		SlowWrite:    500 * time.Millisecond,
		SlowRecovery: 30 * time.Second,
		MaxWriters:   4,
		MaxFiles:     16,
		MaxReaders:   2,
	}
}

type fixture struct {
	t   *testing.T
	s   *Store
	fs  *fakeFS
	clk *fakeClock
}

func newFixture(t *testing.T, mutate ...func(*Config)) *fixture {
	t.Helper()
	cfg := testConfig()
	for _, m := range mutate {
		m(&cfg)
	}
	fs, clk := newFakeFS(), newFakeClock()
	s, err := open(cfg, fs, clk)
	require.NoError(t, err)
	return &fixture{t: t, s: s, fs: fs, clk: clk}
}

// counter 数一个回调被调用了几次。
type counter struct {
	mu sync.Mutex
	n  int
}

func (c *counter) inc() {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
}

func (c *counter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func (fx *fixture) spill(plain []byte, hold *counter) *Handle {
	fx.t.Helper()
	h, reject := fx.spillAs(1, 1, plain, hold)
	require.Equal(fx.t, RejectNone, reject)
	return h
}

func (fx *fixture) spillAs(user, group int64, plain []byte, hold *counter) (*Handle, Reject) {
	req := SpillRequest{UserID: user, GroupID: group, Plain: plain}
	if hold != nil {
		req.Hold = hold.inc
	}
	return fx.s.Spill(req)
}

const waitLimit = 10 * time.Second

func waitDone(t *testing.T, h *Handle) {
	t.Helper()
	select {
	case <-h.Done():
	case <-time.After(waitLimit):
		t.Fatal("write result was never decided")
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func eventually(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition never held: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// idle 等到没有在途写入、没有打开的文件、没有占用的额度。
func (fx *fixture) idle() {
	fx.t.Helper()
	eventually(fx.t, func() bool {
		st := fx.s.State()
		return st.Writing == 0 && st.Files == 0 && st.DiskBytes == 0 && st.Cleaning == 0 && st.Live == 0
	}, "store returns every resource")
	fx.s.mu.Lock()
	defer fx.s.mu.Unlock()
	require.Empty(fx.t, fx.s.userBytes)
	require.Zero(fx.t, fx.s.writingBytes)
	require.Zero(fx.t, fx.s.liveBytes)
}

// budget 模拟读回预算：记下申请与归还。
type budget struct {
	mu       sync.Mutex
	acquired int
	released int
	err      error
	hook     func(ctx context.Context)
}

func (b *budget) acquire(ctx context.Context, n int64) (func(), error) {
	b.mu.Lock()
	hook, err := b.hook, b.err
	b.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.acquired++
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		b.released++
		b.mu.Unlock()
	}, nil
}

func (b *budget) counts() (acquired, released int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.acquired, b.released
}

func pattern(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i*31 + i>>8)
	}
	return out
}

var errInjected = errors.New("injected")

// take 取当前分钟的区间计数。
func (fx *fixture) take() MinuteStats {
	fx.t.Helper()
	stats, ok := fx.s.TakeMinute(fx.clk.Now(), true)
	require.True(fx.t, ok)
	return stats
}
