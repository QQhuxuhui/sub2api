package bodyspill

import (
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tink-crypto/tink-go/v2/keyset"
	"github.com/tink-crypto/tink-go/v2/streamingaead"
	"github.com/tink-crypto/tink-go/v2/tink"
)

const (
	// 密文布局（Tink AES256-GCM-HKDF，1MiB 分段）：文件头 40 字节，每段带 16
	// 字节认证标签，首段连同文件头一共 1MiB。
	cipherHeaderBytes  = 40
	cipherTagBytes     = 16
	cipherSegmentBytes = 1 << 20

	diskBlockBytes  = 4096
	diskSampleEvery = time.Second
	diskSampleStale = 3 * time.Second
	fileIDBytes     = 16
)

// cipherSize 是 n 字节明文加密后的密文长度。
func cipherSize(n int64) int64 {
	perSegment := int64(cipherSegmentBytes - cipherTagBytes)
	segments := (n + cipherHeaderBytes + perSegment - 1) / perSegment
	if segments < 1 {
		segments = 1
	}
	return n + cipherHeaderBytes + segments*cipherTagBytes
}

// reservedSize 是一个文件占用的磁盘额度：密文长度按文件系统块向上取整。
func reservedSize(n int64) int64 {
	c := cipherSize(n)
	return (c + diskBlockBytes - 1) / diskBlockBytes * diskBlockBytes
}

// Store 是落盘存储组件。所有计数、配额与状态机都由 mu 保护。
//
// 锁顺序：Handle.mu → Store.mu。持有 Store.mu 时不做任何文件系统调用。
type Store struct {
	cfg     Config
	fs      fileSystem
	clk     clock
	aead    tink.StreamingAEAD
	userCap int64

	readSem chan struct{}
	stop    chan struct{}
	stopped sync.Once

	mu      sync.Mutex
	closed  bool
	blocked map[BlockReason]bool

	// 资源计数。diskBytes 是已预留的磁盘额度，writingBytes 是其中写入尚未结束
	// 的部分。
	diskBytes    int64
	userBytes    map[int64]int64
	files        int
	writers      int
	writingBytes int64
	live         int
	liveBytes    int64
	cleaning     int
	writtenTotal int64

	// 挂载点剩余空间的采样。diskDeduct 是生效采样尚未体现的预留；candidate 是
	// 进行中的采样成功后将要生效的扣减量。
	diskSampled bool
	diskFree    int64
	diskAt      time.Time
	diskDeduct  int64
	sampling    bool
	candidate   int64

	// 慢写状态机。slowGen 在每次状态转换时递增，定时器与试写结果只在代次匹配
	// 时生效。
	slow    string
	slowGen uint64

	buckets      map[int64]*minuteBucket
	oldestMinute int64
}

// Open 准备专用目录、生成只存在于内存的密钥并启动剩余空间采样。
func Open(cfg Config) (*Store, error) {
	s, err := open(cfg, realFS{}, realClock{})
	if err != nil {
		return nil, err
	}
	go s.sampleLoop()
	return s, nil
}

// open 是可注入文件系统与时钟的构造；它同步采样一次，但不启动后台采样。
func open(cfg Config, fs fileSystem, clk clock) (*Store, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	// 规范化一次，之后的检查、清理与建文件都用同一个路径。末尾的斜杠会让
	// Lstat 穿过符号链接，必须在检查之前去掉。含 ".." 的路径不接受：Clean 在
	// 解析符号链接之前折叠它，得到的可能是另一个目录。
	for _, part := range strings.Split(filepath.ToSlash(cfg.Dir), "/") {
		if part == ".." {
			return nil, errors.New("bodyspill: spill dir must not contain \"..\"")
		}
	}
	cfg.Dir = filepath.Clean(cfg.Dir)
	if err := fs.cleanup(cfg.Dir); err != nil {
		return nil, fmt.Errorf("bodyspill: prepare dir: %w", err)
	}
	handle, err := keyset.NewHandle(streamingaead.AES256GCMHKDF1MBKeyTemplate())
	if err != nil {
		return nil, fmt.Errorf("bodyspill: generate key: %w", err)
	}
	aead, err := streamingaead.New(handle)
	if err != nil {
		return nil, fmt.Errorf("bodyspill: init cipher: %w", err)
	}
	s := &Store{
		cfg:          cfg,
		fs:           fs,
		clk:          clk,
		aead:         aead,
		userCap:      min(cfg.MaxUserBytes, cfg.MaxBytes/2),
		readSem:      make(chan struct{}, cfg.MaxReaders),
		stop:         make(chan struct{}),
		blocked:      make(map[BlockReason]bool),
		userBytes:    make(map[int64]int64),
		slow:         slowNormal,
		buckets:      make(map[int64]*minuteBucket),
		oldestMinute: minuteOf(clk.Now()),
	}
	s.sampleOnce()
	return s, nil
}

// Close 停止新准入与后台采样。已有 Handle 仍可读回并照常回收。
func (s *Store) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stopped.Do(func() { close(s.stop) })
}

// SetBlocked 设置或解除一个外部阻断位；任一为真时不准入、不发放试写令牌。
func (s *Store) SetBlocked(reason BlockReason, blocked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if blocked {
		s.blocked[reason] = true
	} else {
		delete(s.blocked, reason)
	}
}

func (s *Store) blockedLocked() []string {
	if len(s.blocked) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.blocked))
	for reason := range s.blocked {
		out = append(out, string(reason))
	}
	sort.Strings(out)
	return out
}

// State 返回只读的瞬时状态。
func (s *Store) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return State{
		Closed:    s.closed,
		SlowState: s.slow,
		Blocked:   s.blockedLocked(),
		Writing:   s.writers,
		Live:      s.live,
		Cleaning:  s.cleaning,
		Files:     s.files,
		LiveBytes: s.liveBytes,
		DiskBytes: s.diskBytes,
	}
}

// ---- 挂载点剩余空间 ----

func (s *Store) sampleLoop() {
	ticker := time.NewTicker(diskSampleEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.sampleOnce()
		}
	}
}

// sampleOnce 采样一次。statfs 在锁外调用；采样期间准入的预留同时计入生效扣减
// 量与候选扣减量，采样成功时原子切换，所以已写完的文件只有在一次「开始于其写
// 完之后」的采样成功后才不再被扣。
func (s *Store) sampleOnce() {
	s.mu.Lock()
	if s.sampling {
		s.mu.Unlock()
		return
	}
	s.sampling = true
	s.candidate = s.writingBytes
	s.mu.Unlock()

	free, err := s.fs.statfs(s.cfg.Dir)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sampling = false
	if err != nil {
		s.diskSampled = false
		return
	}
	s.diskSampled = true
	s.diskFree = free
	s.diskAt = s.clk.Now()
	s.diskDeduct = s.candidate
}

func (s *Store) diskKnownLocked() bool {
	return s.diskSampled && s.clk.Now().Sub(s.diskAt) <= diskSampleStale
}

// ---- 准入 ----

// Spill 申请把一份正文落盘。它不阻塞：全部闸门通过则预留资源、启动写协程并
// 返回 Handle；否则返回被拒原因，不预留、不调用 Hold。
func (s *Store) Spill(req SpillRequest) (*Handle, Reject) {
	n := int64(len(req.Plain))
	held := max(req.HeldBytes, int64(cap(req.Plain)))
	reserve := reservedSize(n)

	s.mu.Lock()
	reject, trial := s.admitLocked(req.UserID, n, held, reserve)
	if reject != RejectNone {
		s.bucketLocked().reject(reject)
		s.mu.Unlock()
		return nil, reject
	}

	fileID := make([]byte, fileIDBytes)
	if _, err := rand.Read(fileID); err != nil {
		// 取不到随机数时不落盘；按写盘名额不足处理，不占任何资源。
		s.bucketLocked().reject(RejectWriters)
		s.mu.Unlock()
		return nil, RejectWriters
	}

	s.diskBytes += reserve
	s.userBytes[req.UserID] += reserve
	s.files++
	s.writers++
	s.writingBytes += reserve
	s.diskDeduct += reserve
	if s.sampling {
		s.candidate += reserve
	}
	s.bucketLocked().stats.Admitted++

	h := &Handle{
		s:         s,
		res:       &resource{s: s, user: req.UserID, reserved: reserve, refs: 2},
		group:     req.GroupID,
		plainSize: n,
		cipher:    cipherSize(n),
		fileID:    fileID,
		admitted:  s.clk.Now(),
		done:      make(chan struct{}),
		ownerHeld: true,
	}
	if trial {
		s.slow = slowTrial
		s.slowGen++
		h.trial = true
		h.trialGen = s.slowGen
	}
	trialGen := h.trialGen
	s.mu.Unlock()

	h.mu.Lock()
	h.stopAbandon = s.clk.AfterFunc(s.cfg.WriteTimeout, h.abandon)
	h.mu.Unlock()
	if trial {
		s.clk.AfterFunc(s.cfg.SlowWrite, func() { s.trialExpired(trialGen) })
	}
	go h.run(req.Plain, req.Hold)
	return h, RejectNone
}

// admitLocked 依次判断各闸门。trial 为真表示本次准入将取得唯一的试写令牌。
func (s *Store) admitLocked(user, n, held, reserve int64) (reject Reject, trial bool) {
	switch {
	case s.closed:
		return RejectClosed, false
	case len(s.blocked) > 0:
		return RejectBlocked, false
	case n == 0:
		return RejectEmpty, false
	case held > s.cfg.MaxBodyBytes:
		return RejectTooLarge, false
	}
	switch s.slow {
	case slowPaused:
		return RejectSlowPaused, false
	case slowTrial:
		return RejectTrialBusy, false
	case slowTrialReady:
		trial = true
	}
	switch {
	case s.writers >= s.cfg.MaxWriters:
		return RejectWriters, false
	case s.files >= s.cfg.MaxFiles:
		return RejectFiles, false
	case s.diskBytes+reserve > s.cfg.MaxBytes:
		return RejectQuotaGlobal, false
	case s.userBytes[user]+reserve > s.userCap:
		return RejectQuotaUser, false
	case !s.diskKnownLocked():
		return RejectDiskUnknown, false
	case s.diskFree-s.diskDeduct-reserve < s.cfg.MinFreeBytes:
		return RejectDiskFree, false
	}
	return RejectNone, trial
}

// ---- 慢写状态机 ----

// watch 执行一次可能阻塞的文件调用。调用超过慢写阈值即触发暂停：调用还没返回
// 时由定时器触发；定时器回调被调度延迟时，由返回后的耗时复核触发。每次调用的
// 看门狗状态是这次调用私有的，最多触发一次。
func (s *Store) watch(call func() error) error {
	start := s.clk.Now()
	var mu sync.Mutex
	finished, tripped := false, false
	stop := s.clk.AfterFunc(s.cfg.SlowWrite, func() {
		mu.Lock()
		fire := !finished && !tripped
		if fire {
			tripped = true
		}
		mu.Unlock()
		if fire {
			s.tripSlow()
		}
	})
	err := call()
	mu.Lock()
	finished = true
	late := !tripped && s.clk.Now().Sub(start) > s.cfg.SlowWrite
	if late {
		tripped = true
	}
	mu.Unlock()
	stop()
	if late {
		s.tripSlow()
	}
	return err
}

// tripSlow 把状态置为暂停。已处于暂停时不重置恢复计时；试写在途时算试写失败。
func (s *Store) tripSlow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bucketLocked().stats.SlowTrips++
	switch s.slow {
	case slowPaused:
		return
	case slowTrial:
		s.bucketLocked().stats.TrialFailed++
	}
	s.pauseLocked()
}

func (s *Store) pauseLocked() {
	s.slow = slowPaused
	s.slowGen++
	gen := s.slowGen
	s.clk.AfterFunc(s.cfg.SlowRecovery, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.slowGen == gen && s.slow == slowPaused {
			s.slow = slowTrialReady
			s.slowGen++
		}
	})
}

// trialExpired 在试写准入后满一个慢写阈值时触发：试写仍未成功即判失败。
func (s *Store) trialExpired(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slowGen != gen || s.slow != slowTrial {
		return
	}
	s.bucketLocked().stats.TrialFailed++
	s.pauseLocked()
}

// resolveTrialLocked 在试写的写盘结果确定时调用。
func (s *Store) resolveTrialLocked(gen uint64, ok bool, elapsed time.Duration) {
	if s.slowGen != gen || s.slow != slowTrial {
		return
	}
	if ok && elapsed <= s.cfg.SlowWrite {
		s.bucketLocked().stats.TrialOK++
		s.slow = slowNormal
		s.slowGen++
		return
	}
	s.bucketLocked().stats.TrialFailed++
	s.pauseLocked()
}

// ---- 资源引用 ----

// resource 持有一个落盘文件的磁盘额度、文件名额与（建成后的）文件。它从准入起
// 就存在，不依赖文件是否已建成。refs、file、cleaning 由 Store.mu 保护。
type resource struct {
	s        *Store
	user     int64
	reserved int64
	refs     int
	file     spillFile
	cleaning bool
}

func (r *resource) retain() {
	r.s.mu.Lock()
	r.refs++
	r.s.mu.Unlock()
}

// release 释放一份引用。归零时由后台关闭文件，关闭返回后才归还额度与名额：
// 文件系统的关闭可能阻塞，不能发生在调用方协程上。
func (r *resource) release() {
	s := r.s
	s.mu.Lock()
	r.refs--
	if r.refs > 0 {
		s.mu.Unlock()
		return
	}
	file := r.file
	r.file = nil
	if file == nil {
		r.giveBackLocked()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	go func() {
		_ = file.Close()
		s.mu.Lock()
		r.giveBackLocked()
		s.mu.Unlock()
	}()
}

// releaseOwner 释放「调用方引用」。此后若还有其它引用，这份资源就处于后台清理中。
func (r *resource) releaseOwner() {
	s := r.s
	s.mu.Lock()
	if r.refs > 1 {
		r.markCleaningLocked()
	}
	s.mu.Unlock()
	r.release()
}

// markCleaningLocked 把这份资源记为后台清理中；重复调用只计一次。
func (r *resource) markCleaningLocked() {
	if !r.cleaning {
		r.cleaning = true
		r.s.cleaning++
	}
}

func (r *resource) giveBackLocked() {
	s := r.s
	if r.cleaning {
		r.cleaning = false
		s.cleaning--
	}
	s.diskBytes -= r.reserved
	s.files--
	if left := s.userBytes[r.user] - r.reserved; left > 0 {
		s.userBytes[r.user] = left
	} else {
		delete(s.userBytes, r.user)
	}
}
