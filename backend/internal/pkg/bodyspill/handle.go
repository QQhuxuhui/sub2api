package bodyspill

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

type writeResult int

const (
	resultPending writeResult = iota
	resultOK
	resultFailed
	resultAbandoned
	resultCanceled
)

// Handle 是一次落盘的句柄：写盘在后台进行，结果确定后 Done 关闭；写盘成功的
// Handle 在 Close 之前可以读回。
//
// 写盘结果一经确定不再改变。「调用方引用」（ownerHeld）只释放一次：Close 释放
// 它，或写协程在结果不是成功时释放它，先到者生效。
type Handle struct {
	s     *Store
	res   *resource
	group int64

	plainSize int64
	cipher    int64
	fileID    []byte
	admitted  time.Time
	trial     bool
	trialGen  uint64

	stopAbandon func() bool
	done        chan struct{}

	mu        sync.Mutex
	result    writeResult
	err       error
	sum       [sha256.Size]byte
	closed    bool
	ownerHeld bool
}

// Done 在写盘结果确定（成功、失败、放弃或提前关闭）时关闭。
func (h *Handle) Done() <-chan struct{} { return h.done }

// Ready 报告正文是否在盘上且可读回。
func (h *Handle) Ready() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.result == resultOK && !h.closed
}

// Err 在 Done 关闭后返回写盘结果；nil 表示成功。
func (h *Handle) Err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

// PlainSize 是落盘正文的明文长度。
func (h *Handle) PlainSize() int64 { return h.plainSize }

// decideLocked 把结果从未定变为确定：记账、解决试写、关闭 Done。结果已定时
// 什么都不做。调用方持有 h.mu。
func (h *Handle) decideLocked(result writeResult, err error) {
	if h.result != resultPending {
		return
	}
	h.result = result
	h.err = err
	s := h.s
	elapsed := s.clk.Now().Sub(h.admitted)

	s.mu.Lock()
	b := s.bucketLocked()
	switch result {
	case resultOK:
		b.stats.WriteOK++
		b.stats.WriteMS.observe(elapsed)
		if !h.closed {
			s.live++
			s.liveBytes += h.plainSize
		}
	case resultFailed:
		b.stats.WriteFailed++
	case resultAbandoned:
		b.stats.WriteAbandoned++
		// 已放弃而写协程还没返回：正文、名额与额度仍被占着，算作后台清理中。
		h.res.markCleaningLocked()
	case resultCanceled:
		b.stats.WriteCanceled++
	}
	if h.trial {
		s.resolveTrialLocked(h.trialGen, result == resultOK, elapsed)
	}
	s.mu.Unlock()

	if h.stopAbandon != nil {
		h.stopAbandon()
	}
	close(h.done)
}

// abandon 是放弃期限的定时器回调。
func (h *Handle) abandon() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.decideLocked(resultAbandoned, ErrWriteAbandoned)
}

// aborted 报告写协程是否应停止发起新的文件写调用：结果已定（放弃或提前关闭），
// 或按时钟已过放弃期限而定时器回调尚未执行。
func (h *Handle) aborted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.result != resultPending {
		return true
	}
	return h.s.clk.Now().Sub(h.admitted) > h.s.cfg.WriteTimeout
}

// spillWriter 是加密 writer 的底层：每次写调用前做中止检查，写调用本身受慢写
// 看门狗监视。加密库在一次 Write 或 Close 内会多次调用它。
type spillWriter struct {
	h    *Handle
	file spillFile
	n    int64
}

func (w *spillWriter) Write(p []byte) (int, error) {
	if w.h.aborted() {
		return 0, errAborted
	}
	var n int
	err := w.h.s.watch(func() error {
		var werr error
		n, werr = w.file.Write(p)
		return werr
	})
	if n > 0 {
		w.n += int64(n)
		s := w.h.s
		s.mu.Lock()
		s.writtenTotal += int64(n)
		s.bucketLocked().stats.WrittenBytes += int64(n)
		s.mu.Unlock()
	}
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

// run 是写协程。
func (h *Handle) run(plain []byte, hold func()) {
	s := h.s
	file, sum, err := h.write(plain)

	// 结果判定。结果已定（放弃或提前关闭）时保持原结果；未定而时钟已过期限时
	// 定为放弃，即使定时器回调还没执行。
	h.mu.Lock()
	switch {
	case h.result != resultPending:
	case s.clk.Now().Sub(h.admitted) > s.cfg.WriteTimeout:
		h.decideLocked(resultAbandoned, ErrWriteAbandoned)
	case err != nil:
		h.decideLocked(resultFailed, fmt.Errorf("%w: %w", ErrWriteFailed, err))
	default:
		h.sum = sum
		h.decideLocked(resultOK, nil)
	}
	ok := h.result == resultOK
	h.mu.Unlock()

	// 从这里起写协程不再引用正文。
	plain = nil
	if hold != nil {
		hold()
	}
	s.mu.Lock()
	s.writingBytes -= h.res.reserved
	s.mu.Unlock()

	if ok && file != nil {
		// 把数据刷到盘上并丢掉页缓存，让这份正文不再占用容器内存。这一步不
		// 影响可读性，也不受慢写看门狗监视；它占着写盘名额，磁盘慢时自然少
		// 接新的落盘。
		started := s.clk.Now()
		syncErr := file.Sync()
		if syncErr == nil {
			syncErr = file.DropCache()
		}
		elapsed := s.clk.Now().Sub(started)
		s.mu.Lock()
		b := s.bucketLocked()
		b.stats.SyncMS.observe(elapsed)
		if syncErr != nil {
			b.stats.SyncFailed++
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	s.writers--
	s.mu.Unlock()

	if !ok {
		// 写盘未成功：代调用方释放其引用，文件与额度随写协程返回立即归还，
		// 不等请求结束。
		h.mu.Lock()
		held := h.ownerHeld
		h.ownerHeld = false
		h.mu.Unlock()
		if held {
			h.res.releaseOwner()
		}
	}
	h.res.release()
}

// write 建文件并写入密文。任何一步失败或被中止都立即停止，不再发起文件写调用；
// 失败时不关闭加密 writer（它的 Close 会再写末段）。
func (h *Handle) write(plain []byte) (file spillFile, sum [sha256.Size]byte, err error) {
	s := h.s
	err = s.watch(func() error {
		var cerr error
		file, cerr = s.fs.createAnon(s.cfg.Dir)
		return cerr
	})
	if err != nil {
		return nil, sum, err
	}
	s.mu.Lock()
	h.res.file = file
	s.mu.Unlock()
	if h.aborted() {
		return file, sum, errAborted
	}

	w := &spillWriter{h: h, file: file}
	enc, err := s.aead.NewEncryptingWriter(w, h.fileID)
	if err != nil {
		return file, sum, err
	}
	if _, err := enc.Write(plain); err != nil {
		return file, sum, err
	}
	if err := enc.Close(); err != nil {
		return file, sum, err
	}
	if w.n != h.cipher {
		return file, sum, fmt.Errorf("ciphertext is %d bytes, expected %d", w.n, h.cipher)
	}
	return file, sha256.Sum256(plain), nil
}

// Close 在请求结束时调用一次；重复调用无效果。写盘结果未定时定为提前关闭，写
// 协程在下一次中止检查处停止。存活的 Handle 在调用时刻所在的分钟记一次终态。
func (h *Handle) Close(result Result) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	if h.result == resultPending {
		h.decideLocked(resultCanceled, ErrClosed)
	} else if h.result == resultOK {
		s := h.s
		s.mu.Lock()
		s.live--
		s.liveBytes -= h.plainSize
		s.bucketLocked().outcome(h.group, result)
		s.mu.Unlock()
	}
	held := h.ownerHeld
	h.ownerHeld = false
	h.mu.Unlock()
	if held {
		h.res.releaseOwner()
	}
}

// ---- 读回 ----

// ReadLease 持有一次读回得到的明文与它占用的预算。
type ReadLease struct {
	once    sync.Once
	data    []byte
	release func()
}

// Bytes 返回读回的明文；Release 之后不得再使用。
func (l *ReadLease) Bytes() []byte { return l.data }

// Release 归还读回预算；重复调用无效果。
func (l *ReadLease) Release() {
	l.once.Do(func() {
		l.data = nil
		if l.release != nil {
			l.release()
		}
	})
}

const (
	readWaiting = iota
	readDelivered
	readTimedOut
)

// readState 裁决一次读回的「交付」与「超时」：两者只有先到的一个生效。
type readState struct {
	mu    sync.Mutex
	phase int
	lease *ReadLease
	err   error
	// failure 是 err 的内部归类，与 err 一起交付。
	failure string
	ready   chan struct{}
}

// Read 把正文整段读回。ctx 给出覆盖等名额、等预算、读取、解密、校验与交付的
// 总期限；期限一到调用方立即返回 ErrReadTimeout，尚未返回的预算申请或读调用由
// 后台收尾，各项资源在其返回后归还一次。acquire 在分配缓冲之前被调用。
func (h *Handle) Read(ctx context.Context, acquire AcquireFunc) (*ReadLease, error) {
	s := h.s
	started := s.clk.Now()
	// failure 由产生错误的地方直接给出，不靠 errors.Is 回头遍历错误链：链上可能
	// 有预算申请返回的外部错误，它自己的 Is/Unwrap 不该在这里被调用。
	lease, attempted, failure, err := h.read(ctx, acquire)

	// 没有进入读回（未就绪、已关闭）的调用只记失败原因，不算一次读回。
	s.mu.Lock()
	b := s.bucketLocked()
	if attempted {
		b.stats.Reads++
		b.stats.ReadMS.observe(s.clk.Now().Sub(started))
		b.group(h.group).Reads++
	}
	if failure != "" {
		b.readFailed(failure)
	}
	s.mu.Unlock()
	return lease, err
}

const (
	readFailTimeout   = "timeout"
	readFailIntegrity = "integrity"
	readFailIO        = "io"
	readFailAcquire   = "acquire"
	readFailNotReady  = "not_ready"
)

func (h *Handle) read(ctx context.Context, acquire AcquireFunc) (lease *ReadLease, attempted bool, failure string, err error) {
	s := h.s

	// 可读性检查与取得文件引用在同一临界区完成；此后每条路径都归还这份引用。
	h.mu.Lock()
	switch {
	case h.closed:
		err = ErrClosed
	case h.result == resultPending:
		err = ErrNotReady
	case h.result != resultOK:
		err = h.err
	}
	if err == nil {
		h.res.retain()
	}
	h.mu.Unlock()
	if err != nil {
		return nil, false, readFailNotReady, err
	}

	// 期限已到：ctx 已结束，或按时钟已过 ctx 的截止时间（取消回调可能被延迟）。
	expired := func() bool {
		if ctx.Err() != nil {
			return true
		}
		deadline, ok := ctx.Deadline()
		return ok && !s.clk.Now().Before(deadline)
	}

	// 两处等待都要能被期限唤醒，而不只是被 ctx 的取消回调唤醒。
	timeout, stopTimeout := h.deadlineSignal(ctx)
	defer stopTimeout()

	if expired() {
		h.res.release()
		return nil, true, readFailTimeout, ErrReadTimeout
	}
	select {
	case s.readSem <- struct{}{}:
	case <-ctx.Done():
		h.res.release()
		return nil, true, readFailTimeout, ErrReadTimeout
	case <-timeout:
		h.res.release()
		return nil, true, readFailTimeout, ErrReadTimeout
	}
	if expired() {
		<-s.readSem
		h.res.release()
		return nil, true, readFailTimeout, ErrReadTimeout
	}

	st := &readState{ready: make(chan struct{})}
	go h.readWorker(ctx, acquire, st, expired)

	select {
	case <-st.ready:
	case <-ctx.Done():
	case <-timeout:
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.phase == readDelivered {
		return st.lease, true, st.failure, st.err
	}
	st.phase = readTimedOut
	return nil, true, readFailTimeout, ErrReadTimeout
}

// deadlineSignal 返回一个在 ctx 的截止时间到达时（按 Store 时钟）关闭的信号。ctx
// 没有截止时间时信号永不触发。
func (h *Handle) deadlineSignal(ctx context.Context) (signal <-chan struct{}, stop func()) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, func() {}
	}
	ch := make(chan struct{})
	wait := deadline.Sub(h.s.clk.Now())
	if wait <= 0 {
		close(ch)
		return ch, func() {}
	}
	stopTimer := h.s.clk.AfterFunc(wait, func() { close(ch) })
	return ch, func() { stopTimer() }
}

// readWorker 持有读名额与文件引用，完成预算申请、读取与校验，再把结果交付或在
// 超时后自行归还。
func (h *Handle) readWorker(ctx context.Context, acquire AcquireFunc, st *readState, expired func() bool) {
	s := h.s
	var (
		buf     []byte
		release func()
		err     error
	)
	if acquire != nil {
		release, err = acquire(ctx, h.plainSize)
	}
	failure := ""
	switch {
	case err != nil:
		release = nil
		err = fmt.Errorf("%w: %w", ErrAcquire, err)
		failure = readFailAcquire
	case expired():
		err = ErrReadTimeout
		failure = readFailTimeout
	default:
		buf = make([]byte, h.plainSize)
		failure, err = h.decrypt(buf)
	}
	if err != nil {
		buf = nil
		if release != nil {
			release()
			release = nil
		}
	}

	<-s.readSem
	h.res.release()

	// 裁决与唤醒在锁内完成；归还预算是外部回调，可能阻塞，放到解锁之后，否则
	// 会卡住已经超时、正要取这把锁返回的调用方。
	st.mu.Lock()
	if st.phase == readWaiting && !expired() {
		st.phase = readDelivered
		st.err = err
		st.failure = failure
		if err == nil {
			st.lease = &ReadLease{data: buf, release: release}
		}
		close(st.ready)
		st.mu.Unlock()
		return
	}
	// 调用方已因超时离开，或交付时期限已到：期限优先。成功的结果不交付，失败
	// 的结果也统一报超时，不把过期之后才出现的错误归到别的故障类型。
	if st.phase == readWaiting {
		st.phase = readDelivered
		st.err = ErrReadTimeout
		st.failure = readFailTimeout
		close(st.ready)
	}
	st.mu.Unlock()
	if release != nil {
		release()
	}
}

// recordingReaderAt 记下底层返回的第一个非 EOF 错误。加密库首次读取时会把底层
// 错误吞成「找不到密钥」，只有在这里才能区分 I/O 错误与密文损坏。
type recordingReaderAt struct {
	file spillFile
	mu   sync.Mutex
	err  error
}

func (r *recordingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.file.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		r.mu.Lock()
		if r.err == nil {
			r.err = err
		}
		r.mu.Unlock()
	}
	return n, err
}

func (r *recordingReaderAt) recorded() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// decrypt 把密文解密进 buf 并校验整份文件：认证到末段、长度精确、末尾没有多余
// 字节、摘要一致。任何一项不符都不留下可用的明文。failure 是错误的内部归类。
func (h *Handle) decrypt(buf []byte) (failure string, err error) {
	s := h.s
	s.mu.Lock()
	file := h.res.file
	s.mu.Unlock()
	if file == nil {
		return readFailIO, ErrReadFailed
	}
	src := &recordingReaderAt{file: file}
	if err = h.decryptFrom(src, buf); err != nil {
		failure = readFailIntegrity
	}
	if ioErr := src.recorded(); ioErr != nil {
		failure, err = readFailIO, fmt.Errorf("%w: %w", ErrReadFailed, ioErr)
	}
	// 读回的数据又进了页缓存，同样建议内核丢弃。
	_ = file.DropCache()
	if err != nil {
		clear(buf)
	}
	return failure, err
}

func (h *Handle) decryptFrom(src *recordingReaderAt, buf []byte) error {
	dec, err := h.s.aead.NewDecryptingReader(io.NewSectionReader(src, 0, h.cipher), h.fileID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrIntegrity, err)
	}
	if _, err := io.ReadFull(dec, buf); err != nil {
		return fmt.Errorf("%w: %w", ErrIntegrity, err)
	}
	var one [1]byte
	if n, err := dec.Read(one[:]); n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: plaintext is longer than recorded", ErrIntegrity)
	}
	// SectionReader 到预测长度就报 EOF，追加在其后的字节加密库看不到，单独探测。
	if n, err := src.ReadAt(one[:], h.cipher); n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: file is longer than the ciphertext", ErrIntegrity)
	}
	h.mu.Lock()
	want := h.sum
	h.mu.Unlock()
	if sha256.Sum256(buf) != want {
		return fmt.Errorf("%w: digest mismatch", ErrIntegrity)
	}
	return nil
}
