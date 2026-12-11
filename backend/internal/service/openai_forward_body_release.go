package service

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

// 上游接受请求后提前释放改写副本。
//
// Forward 为每次上游尝试按账号改写请求体，改写结果在预算里另记一份，原本要到
// Forward 返回（流式响应结束）才归还。上游一旦返回成功，这份改写体就不再需要：
// 换号重放用的是 handler 持有的入口原文。这里把发往上游的请求体包一层，用来
// 知道传输层何时读完它，从而在"上游已接受且请求体已读完"时归还预算并断开引用。
//
// 最坏情况与不做提前释放相同：Forward 返回时由既有的 defer 归还。

// openAIPatchedBodyEarlyReleaseEnv 关闭提前释放的开关；未设置时开启。
const openAIPatchedBodyEarlyReleaseEnv = "GATEWAY_OPENAI_PATCHED_BODY_EARLY_RELEASE"

var (
	openAIPatchedBodyEarlyReleaseOnce sync.Once
	openAIPatchedBodyEarlyRelease     bool
)

func openAIPatchedBodyEarlyReleaseEnabled() bool {
	openAIPatchedBodyEarlyReleaseOnce.Do(func() {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(openAIPatchedBodyEarlyReleaseEnv))) {
		case "false", "0", "off":
			openAIPatchedBodyEarlyRelease = false
		default:
			openAIPatchedBodyEarlyRelease = true
		}
	})
	return openAIPatchedBodyEarlyRelease
}

var errOpenAIUpstreamBodyReleased = errors.New("openai upstream request body already released")

// openAIUpstreamBodyGroup 跟踪一次 Forward 内所有被包装的上游请求体。零值可用。
type openAIUpstreamBodyGroup struct {
	mu      sync.Mutex
	cells   []*openAIUpstreamBodyCell
	pending func()
}

// openAIUpstreamBodyCell 是一个上游请求对请求体的持有：它自己的重放工厂，以及
// 尚未读完的 reader 数。字段都在 group.mu 下读写。
type openAIUpstreamBodyCell struct {
	group   *openAIUpstreamBodyGroup
	factory func() (io.ReadCloser, error)
	busy    int
	cleared bool
}

// install 包装 req 的 Body 与 GetBody。此前安装的请求已经结束（上一轮 Do 已
// 返回并决定重试），它们的重放工厂在这里退役，避免多轮重试的报文同时存活。
func (g *openAIUpstreamBodyGroup) install(req *http.Request) {
	if g == nil || req == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, cell := range g.cells {
		cell.cleared = true
		cell.factory = nil
	}
	if req.Body == nil || req.Body == http.NoBody || req.GetBody == nil {
		return
	}
	cell := &openAIUpstreamBodyCell{group: g, factory: req.GetBody}
	g.cells = append(g.cells, cell)
	req.Body = cell.newReaderLocked(req.Body)
	req.GetBody = cell.getBody
}

func (c *openAIUpstreamBodyCell) getBody() (io.ReadCloser, error) {
	g := c.group
	g.mu.Lock()
	factory := c.factory
	if c.cleared || factory == nil {
		g.mu.Unlock()
		return nil, errOpenAIUpstreamBodyReleased
	}
	// 先登记再创建：工厂运行期间这份报文已经有了新的使用者，不能被判为空闲。
	c.busy++
	g.mu.Unlock()

	inner, err := factory()

	g.mu.Lock()
	if err != nil {
		c.busy--
		run := g.takeIdleReleaseLocked()
		g.mu.Unlock()
		if run != nil {
			run()
		}
		return nil, err
	}
	reader := c.wrapLocked(inner)
	g.mu.Unlock()
	return reader, nil
}

// newReaderLocked 包装一个新 reader 并把它计入 busy。
func (c *openAIUpstreamBodyCell) newReaderLocked(inner io.ReadCloser) io.ReadCloser {
	c.busy++
	return c.wrapLocked(inner)
}

// wrapLocked 包装一个 reader；调用方已经为它计过 busy。
func (c *openAIUpstreamBodyCell) wrapLocked(inner io.ReadCloser) io.ReadCloser {
	reader := &openAIUpstreamBodyReader{cell: c, inner: inner}
	if _, ok := inner.(io.WriterTo); ok {
		return &openAIUpstreamBodyWriterToReader{openAIUpstreamBodyReader: reader}
	}
	return reader
}

// releaseWhenIdle 在上游接受请求后调用：所有 reader 都已读完时立即清空重放
// 工厂并执行 release，否则等最后一个 reader 读完或关闭。返回的函数无条件完成
// 同样的动作；release 只执行一次。
func (g *openAIUpstreamBodyGroup) releaseWhenIdle(release func()) func() {
	if release == nil {
		release = func() {}
	}
	g.mu.Lock()
	g.pending = release
	run := g.takeIdleReleaseLocked()
	g.mu.Unlock()
	if run != nil {
		run()
	}
	return g.forceRelease
}

func (g *openAIUpstreamBodyGroup) forceRelease() {
	g.mu.Lock()
	run := g.pending
	g.pending = nil
	g.clearLocked()
	g.mu.Unlock()
	if run != nil {
		run()
	}
}

// retire 丢掉全部重放工厂。仍在读取的 reader 只保留它自己的内层引用。
func (g *openAIUpstreamBodyGroup) retire() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.clearLocked()
	g.mu.Unlock()
}

func (g *openAIUpstreamBodyGroup) clearLocked() {
	for _, cell := range g.cells {
		cell.cleared = true
		cell.factory = nil
	}
}

// takeIdleReleaseLocked 在没有任何 reader 仍在读取时取走待执行的 release。
func (g *openAIUpstreamBodyGroup) takeIdleReleaseLocked() func() {
	if g.pending == nil {
		return nil
	}
	for _, cell := range g.cells {
		if cell.busy > 0 {
			return nil
		}
	}
	run := g.pending
	g.pending = nil
	g.clearLocked()
	return run
}

// openAIUpstreamBodyReader 包装一个上游请求体 reader。读到 EOF 即视为读完，
// 不等 Close：HTTP/2 传输层要到响应流结束才关闭请求体。
type openAIUpstreamBodyReader struct {
	cell        *openAIUpstreamBodyCell
	inner       io.ReadCloser
	inFlight    int
	done        bool // 已读到 EOF
	closed      bool
	innerClosed bool
	settled     bool // 已从 cell.busy 中扣除
}

func (r *openAIUpstreamBodyReader) begin() (io.ReadCloser, error) {
	r.cell.group.mu.Lock()
	defer r.cell.group.mu.Unlock()
	if r.closed {
		return nil, http.ErrBodyReadAfterClose
	}
	if r.done {
		return nil, io.EOF
	}
	r.inFlight++
	return r.inner, nil
}

func (r *openAIUpstreamBodyReader) end(finished bool) {
	g := r.cell.group
	g.mu.Lock()
	r.inFlight--
	if finished {
		r.done = true
	}
	inner, run := r.settleLocked()
	g.mu.Unlock()
	if inner != nil {
		_ = inner.Close()
	}
	if run != nil {
		run()
	}
}

// settleLocked 在 reader 已读完或已关闭、且没有在途调用时，丢弃内层引用并把
// 自己从 cell.busy 中扣除。返回尚未关闭、需要调用方在锁外关闭的内层，以及
// 全组空闲时待执行的 release。
func (r *openAIUpstreamBodyReader) settleLocked() (io.ReadCloser, func()) {
	if r.settled || r.inFlight > 0 || (!r.done && !r.closed) {
		return nil, nil
	}
	r.settled = true
	inner := r.inner
	r.inner = nil
	if r.innerClosed {
		inner = nil
	}
	r.innerClosed = true
	r.cell.busy--
	return inner, r.cell.group.takeIdleReleaseLocked()
}

func (r *openAIUpstreamBodyReader) Read(p []byte) (int, error) {
	inner, err := r.begin()
	if err != nil {
		return 0, err
	}
	n, err := inner.Read(p)
	r.end(errors.Is(err, io.EOF))
	return n, err
}

func (r *openAIUpstreamBodyReader) Close() error {
	g := r.cell.group
	g.mu.Lock()
	if r.closed {
		g.mu.Unlock()
		return nil
	}
	r.closed = true
	var toClose io.ReadCloser
	if !r.innerClosed && r.inner != nil {
		// 与标准库一致：Close 可以打断仍在进行的读取。
		toClose = r.inner
		r.innerClosed = true
	}
	_, run := r.settleLocked()
	g.mu.Unlock()
	var err error
	if toClose != nil {
		err = toClose.Close()
	}
	if run != nil {
		run()
	}
	return err
}

// openAIUpstreamBodyWriterToReader 在内层支持 io.WriterTo 时保留这条快路径。
type openAIUpstreamBodyWriterToReader struct {
	*openAIUpstreamBodyReader
}

func (r *openAIUpstreamBodyWriterToReader) WriteTo(w io.Writer) (int64, error) {
	inner, err := r.begin()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, nil
		}
		return 0, err
	}
	n, err := inner.(io.WriterTo).WriteTo(w)
	r.end(err == nil)
	return n, err
}
