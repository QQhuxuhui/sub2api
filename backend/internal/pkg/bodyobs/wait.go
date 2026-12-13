package bodyobs

import (
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// UpstreamWait 跟踪一次上游调用从「请求体发完」到「调用返回」的等待。
// nil 值的所有方法都是空操作。
type UpstreamWait struct {
	r     *Request
	bytes int64

	mu      sync.Mutex
	start   time.Time
	entered bool
	done    bool
}

// BeginUpstreamWait 给 *reqp 叠加只含 WroteRequest 的 httptrace 并把带新 context
// 的请求写回 *reqp。请求的 context 里没有观测对象时不做任何事并返回 nil。
//
// 返回值必须在上游调用返回后调用一次 Done。
func BeginUpstreamWait(reqp **http.Request) *UpstreamWait {
	if reqp == nil || *reqp == nil {
		return nil
	}
	req := *reqp
	r := FromContext(req.Context())
	if r == nil || r.agg == nil {
		return nil
	}
	w := &UpstreamWait{r: r}
	if req.ContentLength > 0 {
		w.bytes = req.ContentLength
	}
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err != nil {
				return
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.done {
				return
			}
			// 重定向、重放时以最后一次成功发送为起点。
			w.start = r.agg.now()
			if !w.entered {
				w.entered = true
				r.agg.waitEnter(r.gen)
			}
		},
	}
	*reqp = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	r.mu.Lock()
	r.waits = append(r.waits, w)
	r.mu.Unlock()
	return w
}

// Done 是这次调用唯一的终结点，只生效一次。err 为上游调用返回的错误。
func (w *UpstreamWait) Done(err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return
	}
	w.done = true
	start, entered := w.start, w.entered
	w.mu.Unlock()

	leave := waitLeave{entered: entered, bytes: w.bytes}
	switch {
	case !entered:
		leave.kind = waitWithoutSend
	case err != nil:
		leave.kind = waitUnpaired
	default:
		leave.kind = waitPaired
		leave.ms = w.r.agg.now().Sub(start).Milliseconds()
		if leave.ms < 0 {
			leave.ms = 0
		}
	}
	w.r.agg.waitLeave(w.r.gen, leave)
}
