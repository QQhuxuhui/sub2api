package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newUpstreamBodyTestRequest(t *testing.T, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://upstream.invalid/v1/responses", bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	return req
}

func upstreamBodyReleaseCounter() (func(), *atomic.Int32) {
	var n atomic.Int32
	return func() { n.Add(1) }, &n
}

func TestUpstreamBodyGroupReleasesOnceBodyIsRead(t *testing.T) {
	t.Run("read to EOF without close", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		g.install(req)
		require.EqualValues(t, len("payload"), req.ContentLength)
		got, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, "payload", string(got))

		release, n := upstreamBodyReleaseCounter()
		force := g.releaseWhenIdle(release)
		require.EqualValues(t, 1, n.Load(), "a fully read body must not wait for Close")
		_, err = req.Body.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF)
		_, err = req.GetBody()
		require.ErrorIs(t, err, errOpenAIUpstreamBodyReleased)
		require.NoError(t, req.Body.Close())
		force()
		force()
		require.EqualValues(t, 1, n.Load())
	})

	t.Run("WriteTo completes the reader", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		g.install(req)
		writerTo, ok := req.Body.(io.WriterTo)
		require.True(t, ok, "the in-memory fast path must survive wrapping")
		var out bytes.Buffer
		written, err := writerTo.WriteTo(&out)
		require.NoError(t, err)
		require.EqualValues(t, 7, written)
		require.Equal(t, "payload", out.String())
		release, n := upstreamBodyReleaseCounter()
		g.releaseWhenIdle(release)
		require.EqualValues(t, 1, n.Load())
		written, err = writerTo.WriteTo(&out)
		require.NoError(t, err)
		require.Zero(t, written)
	})

	t.Run("closed without reading", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		g.install(req)
		require.NoError(t, req.Body.Close())
		_, err := req.Body.Read(make([]byte, 1))
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
		release, n := upstreamBodyReleaseCounter()
		g.releaseWhenIdle(release)
		require.EqualValues(t, 1, n.Load())
	})

	t.Run("waits for an unread reader then releases once", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		g.install(req)
		release, n := upstreamBodyReleaseCounter()
		force := g.releaseWhenIdle(release)
		require.Zero(t, n.Load(), "the transport still owns the upload")
		_, err := req.GetBody()
		require.NoError(t, err, "replay stays available until the body is released")
		// 上面取到的重放 reader 也算在读。
		got, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, "payload", string(got))
		require.Zero(t, n.Load())
		force()
		require.EqualValues(t, 1, n.Load())
		force()
		require.EqualValues(t, 1, n.Load())
	})

	t.Run("pending release fires when the last reader finishes", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		g.install(req)
		release, n := upstreamBodyReleaseCounter()
		force := g.releaseWhenIdle(release)
		require.Zero(t, n.Load())
		_, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.EqualValues(t, 1, n.Load())
		force()
		require.EqualValues(t, 1, n.Load())
	})

	t.Run("nothing installed", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		release, n := upstreamBodyReleaseCounter()
		g.releaseWhenIdle(release)
		require.EqualValues(t, 1, n.Load())
		g.retire()
		g.releaseWhenIdle(nil)()
	})

	t.Run("bodies without replay are left alone", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		noBody, err := http.NewRequest(http.MethodPost, "http://upstream.invalid", http.NoBody)
		require.NoError(t, err)
		g.install(noBody)
		require.Equal(t, http.NoBody, noBody.Body)

		streamed, err := http.NewRequest(http.MethodPost, "http://upstream.invalid", io.NopCloser(io.LimitReader(bytes.NewReader([]byte("x")), 1)))
		require.NoError(t, err)
		original := streamed.Body
		g.install(streamed)
		require.Nil(t, streamed.GetBody)
		require.True(t, original == streamed.Body)
		require.Empty(t, g.cells)
	})
}

func TestUpstreamBodyGroupInFlightReadDefersRelease(t *testing.T) {
	var g openAIUpstreamBodyGroup
	entered, unblock := make(chan struct{}), make(chan struct{})
	req := newUpstreamBodyTestRequest(t, "payload")
	req.GetBody = func() (io.ReadCloser, error) { return nil, io.ErrUnexpectedEOF }
	req.Body = &blockingUpstreamBody{entered: entered, unblock: unblock}
	g.install(req)

	readDone := make(chan error, 1)
	go func() {
		_, err := req.Body.Read(make([]byte, 8))
		readDone <- err
	}()
	<-entered
	require.NoError(t, req.Body.Close())
	release, n := upstreamBodyReleaseCounter()
	g.releaseWhenIdle(release)
	require.Zero(t, n.Load(), "a read still inside the buffer keeps the reservation")
	close(unblock)
	require.NoError(t, <-readDone)
	require.Eventually(t, func() bool { return n.Load() == 1 }, time.Second, time.Millisecond)
}

type blockingUpstreamBody struct {
	entered, unblock chan struct{}
	once             sync.Once
}

func (b *blockingUpstreamBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.unblock
	return copy(p, "x"), nil
}

func (b *blockingUpstreamBody) Close() error { return nil }

func TestUpstreamBodyGroupReplayInProgressDefersRelease(t *testing.T) {
	var g openAIUpstreamBodyGroup
	req := newUpstreamBodyTestRequest(t, "payload")
	original := req.GetBody
	entered, unblock := make(chan struct{}), make(chan struct{})
	req.GetBody = func() (io.ReadCloser, error) {
		close(entered)
		<-unblock
		return original()
	}
	g.install(req)
	_, err := io.ReadAll(req.Body)
	require.NoError(t, err)

	type replayResult struct {
		body io.ReadCloser
		err  error
	}
	replayed := make(chan replayResult, 1)
	go func() {
		body, err := req.GetBody()
		replayed <- replayResult{body, err}
	}()
	<-entered
	release, n := upstreamBodyReleaseCounter()
	force := g.releaseWhenIdle(release)
	require.Zero(t, n.Load(), "a replay being created already holds the rewritten body")
	close(unblock)
	result := <-replayed
	require.NoError(t, result.err)
	require.Zero(t, n.Load())
	got, err := io.ReadAll(result.body)
	require.NoError(t, err)
	require.Equal(t, "payload", string(got))
	require.EqualValues(t, 1, n.Load())
	force()
	require.EqualValues(t, 1, n.Load())

	t.Run("a failed replay gives its claim back", func(t *testing.T) {
		var g openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "payload")
		req.GetBody = func() (io.ReadCloser, error) { return nil, io.ErrUnexpectedEOF }
		g.install(req)
		require.NoError(t, req.Body.Close())
		release, n := upstreamBodyReleaseCounter()
		_, err := req.GetBody()
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		g.releaseWhenIdle(release)
		require.EqualValues(t, 1, n.Load())
	})
}

func TestUpstreamBodyGroupReplayWithinOneAttempt(t *testing.T) {
	var g openAIUpstreamBodyGroup
	req := newUpstreamBodyTestRequest(t, "payload")
	g.install(req)
	// 标准库回卷与 307/308 都是先关旧 body 再取新的。
	require.NoError(t, req.Body.Close())
	replay, err := req.GetBody()
	require.NoError(t, err)
	got, err := io.ReadAll(replay)
	require.NoError(t, err)
	require.Equal(t, "payload", string(got))
}

func TestUpstreamBodyGroupRetiresEarlierAttempts(t *testing.T) {
	var g openAIUpstreamBodyGroup
	a := newUpstreamBodyTestRequest(t, "attempt-a")
	g.install(a)
	heldA, err := a.GetBody()
	require.NoError(t, err)

	b := newUpstreamBodyTestRequest(t, "attempt-b")
	g.install(b)
	c := newUpstreamBodyTestRequest(t, "attempt-c")
	g.install(c)

	require.Len(t, g.cells, 3)
	require.Nil(t, g.cells[0].factory)
	require.Nil(t, g.cells[1].factory)
	_, err = a.GetBody()
	require.ErrorIs(t, err, errOpenAIUpstreamBodyReleased)
	_, err = b.GetBody()
	require.ErrorIs(t, err, errOpenAIUpstreamBodyReleased)

	replayC, err := c.GetBody()
	require.NoError(t, err)
	got, err := io.ReadAll(replayC)
	require.NoError(t, err)
	require.Equal(t, "attempt-c", string(got))

	// 更早一轮还没读完的 reader 让本次不能提前退账，但不会泄漏：force 仍然退。
	_, err = io.ReadAll(c.Body)
	require.NoError(t, err)
	require.NoError(t, b.Body.Close())
	require.NoError(t, a.Body.Close())
	release, n := upstreamBodyReleaseCounter()
	force := g.releaseWhenIdle(release)
	require.Zero(t, n.Load())

	unfinishedC, err := func() (io.ReadCloser, error) {
		var fresh openAIUpstreamBodyGroup
		req := newUpstreamBodyTestRequest(t, "attempt-c")
		fresh.install(req)
		fresh.retire()
		require.Nil(t, fresh.cells[0].factory)
		_, getErr := req.GetBody()
		require.ErrorIs(t, getErr, errOpenAIUpstreamBodyReleased)
		return req.Body, nil
	}()
	require.NoError(t, err)
	got, err = io.ReadAll(unfinishedC)
	require.NoError(t, err)
	require.Equal(t, "attempt-c", string(got), "retire must not cut a reader that is still uploading")

	got, err = io.ReadAll(heldA)
	require.NoError(t, err)
	require.Equal(t, "attempt-a", string(got), "a reader taken before retirement still reads its own bytes")
	require.EqualValues(t, 1, n.Load(), "the last unfinished reader completes the pending release")
	force()
	require.EqualValues(t, 1, n.Load())
	for _, cell := range g.cells {
		require.Nil(t, cell.factory)
	}
}

func TestUpstreamBodyGroupRealHTTP2ReleasesBeforeRequestBodyClose(t *testing.T) {
	payload := bytes.Repeat([]byte("h2-payload-"), 64<<10/11)
	bodyRead, finish := make(chan []byte, 1), make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		bodyRead <- got
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-finish
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	defer close(finish)

	var g openAIUpstreamBodyGroup
	req, err := http.NewRequest(http.MethodPost, server.URL, bytes.NewReader(payload))
	require.NoError(t, err)
	g.install(req)
	closed := &closeObservingBody{ReadCloser: req.Body}
	req.Body = closed

	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 2, resp.ProtoMajor, "this test must exercise HTTP/2")
	require.Equal(t, payload, <-bodyRead)

	release, n := upstreamBodyReleaseCounter()
	g.releaseWhenIdle(release)
	// HTTP/2 传输层此时还没有 Close 请求体（响应流未结束），但已经读完。
	require.Eventually(t, func() bool { return n.Load() == 1 }, 2*time.Second, time.Millisecond)
	require.False(t, closed.closed.Load(), "the release must not depend on the transport closing the request body")
}

type closeObservingBody struct {
	io.ReadCloser
	closed atomic.Bool
}

func (b *closeObservingBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

func TestUpstreamBodyGroupRealRedirectReplaysBody(t *testing.T) {
	const payload = `{"model":"gpt-5","input":"hi"}`
	var secondHop atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		secondHop.Store(string(got))
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	var g openAIUpstreamBodyGroup
	req, err := http.NewRequest(http.MethodPost, redirect.URL, bytes.NewReader([]byte(payload)))
	require.NoError(t, err)
	g.install(req)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, payload, secondHop.Load())

	release, n := upstreamBodyReleaseCounter()
	force := g.releaseWhenIdle(release)
	require.Eventually(t, func() bool { return n.Load() == 1 }, 2*time.Second, time.Millisecond)
	force()
	require.EqualValues(t, 1, n.Load())
}

// ---- Forward 集成：预算在各时点的占用 ----

type bodyReleaseUpstream struct {
	readBody bool // Do 返回前把请求体读到 EOF（不 Close，模拟 HTTP/2）
	status   int
	err      error
	usedInDo int64
	budget   interface {
		Snapshot() httputil.BodyMemoryBudgetSnapshot
	}
	req        *http.Request
	sent       []byte
	respWriter *io.PipeWriter
	ready      chan struct{} // Do 写完上面的字段后关闭
	stream     bool          // 流式请求，上游回 SSE
	// lenientIngress 让入口真实走一遍"预读 + 控制字符转义规范化"，两份缓冲同时入账。
	lenientIngress bool
}

func (u *bodyReleaseUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	defer close(u.ready)
	u.req = req
	u.usedInDo = u.budget.Snapshot().Used
	if u.err != nil {
		return nil, u.err
	}
	if u.readBody {
		u.sent, _ = io.ReadAll(req.Body)
	}
	reader, writer := io.Pipe()
	u.respWriter = writer
	status := u.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{map[bool]string{false: "application/json", true: "text/event-stream"}[u.stream]}},
		Body:       reader,
		Request:    req,
	}, nil
}

func (u *bodyReleaseUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func setOpenAIPatchedBodyEarlyReleaseForTest(t *testing.T, enabled bool) {
	t.Helper()
	previous := openAIPatchedBodyEarlyReleaseEnabled()
	openAIPatchedBodyEarlyRelease = enabled
	t.Cleanup(func() { openAIPatchedBodyEarlyRelease = previous })
}

type bodyReleaseForwardRun struct {
	upstream *bodyReleaseUpstream
	budget   *httputil.BodyMemoryBudget
	entry    int64 // 改写前的入口占用 P
	done     chan error
}

// startBodyReleaseForward 以真实预算跑一次必触发改写的 Forward，并在上游响应体
// 处暂停，返回后调用方可检查暂停点的预算占用。
func startBodyReleaseForward(t *testing.T, path string, upstream *bodyReleaseUpstream, budgetLimit int64, withBudget bool) *bodyReleaseForwardRun {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5","stream":false,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","content":"hi"}]}`)
	if upstream.stream {
		body = bytes.Replace(body, []byte(`"stream":false`), []byte(`"stream":true`), 1)
	}
	run := &bodyReleaseForwardRun{upstream: upstream, budget: httputil.NewBodyMemoryBudget(budgetLimit), done: make(chan error, 1)}
	upstream.budget = run.budget
	upstream.ready = make(chan struct{})
	ctx := context.Background()
	if withBudget {
		var release func()
		ctx, release = httputil.WithRequestBodyMemoryBudget(ctx, run.budget)
		t.Cleanup(release)
		if upstream.lenientIngress {
			// 字符串里带原始制表符：中间件先预读一份，handler 的宽容读取再转义出第二份。
			raw := bytes.Replace(body, []byte(`"content":"hi"`), []byte("\"content\":\"hi\tthere\""), 1)
			ingress := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewReader(raw)).WithContext(ctx)
			preread, err := httputil.ReadRequestBodyWithPrealloc(ingress)
			require.NoError(t, err)
			ingress.Body = httputil.NewPrereadBody(preread)
			body, err = httputil.ReadLenientJSONRequestBodyWithPrealloc(ingress, 0)
			require.NoError(t, err)
			require.Greater(t, len(body), len(preread), "normalization must have produced a second buffer")
			run.entry = run.budget.Snapshot().Used
			require.GreaterOrEqual(t, run.entry, int64(len(preread)+len(body)), "ingress holds both buffers")
		} else {
			require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, int64(len(body))))
			run.entry = run.budget.Snapshot().Used
		}
	}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 1, Name: "openai-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	go func() {
		_, err := svc.Forward(ctx, c, account, body)
		run.done <- err
	}()
	select {
	case <-upstream.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("Forward did not reach the upstream")
	}
	return run
}

func (r *bodyReleaseForwardRun) used() int64 { return r.budget.Snapshot().Used }

func (r *bodyReleaseForwardRun) finish(t *testing.T) error {
	t.Helper()
	if r.upstream.respWriter != nil {
		payload := `{"usage":{"input_tokens":1,"output_tokens":2}}`
		if r.upstream.stream {
			payload = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}}\n\n"
		}
		_, _ = r.upstream.respWriter.Write([]byte(payload))
		_ = r.upstream.respWriter.Close()
	}
	select {
	case err := <-r.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Forward did not return")
		return nil
	}
}

func isWrappedUpstreamBody(body io.ReadCloser) bool {
	switch body.(type) {
	case *openAIUpstreamBodyReader, *openAIUpstreamBodyWriterToReader:
		return true
	}
	return false
}

func TestPatchedBodyReleasedOnceUpstreamAccepts(t *testing.T) {
	setOpenAIPatchedBodyEarlyReleaseForTest(t, true)
	upstream := &bodyReleaseUpstream{readBody: true}
	run := startBodyReleaseForward(t, "/openai/v1/responses", upstream, 1<<20, true)

	patched := int64(len(upstream.sent))
	require.Positive(t, patched)
	require.Equal(t, run.entry+patched, upstream.usedInDo, "while uploading the budget holds the entry body and the rewritten copy")
	require.True(t, isWrappedUpstreamBody(upstream.req.Body))
	// 上游已返回 200、响应体还没结束：改写副本已归还，只剩入口那份。
	require.Eventually(t, func() bool { return run.used() == run.entry }, 2*time.Second, time.Millisecond)
	_, err := upstream.req.GetBody()
	require.ErrorIs(t, err, errOpenAIUpstreamBodyReleased)

	require.NoError(t, run.finish(t))
	require.Equal(t, run.entry, run.used())
	require.Zero(t, run.budget.Snapshot().PatchUsed)
}

func TestPatchedBodyReleasedDuringStreamingResponse(t *testing.T) {
	setOpenAIPatchedBodyEarlyReleaseForTest(t, true)
	for _, tt := range []struct {
		name    string
		lenient bool
	}{
		{name: "plain JSON keeps one ingress buffer"},
		// 预读后又做了转义规范化的请求，入口同时保留两份；释放改写体后回到这两份的合计。
		{name: "preread plus control-byte normalization keeps two", lenient: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &bodyReleaseUpstream{readBody: true, stream: true, lenientIngress: tt.lenient}
			run := startBodyReleaseForward(t, "/openai/v1/responses", upstream, 1<<20, true)
			require.Equal(t, run.entry+int64(len(upstream.sent)), upstream.usedInDo)
			// SSE 已开始、尚未结束：整个流式期间只剩入口占用。
			_, err := upstream.respWriter.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"))
			require.NoError(t, err)
			require.Eventually(t, func() bool { return run.used() == run.entry }, 2*time.Second, time.Millisecond)
			time.Sleep(20 * time.Millisecond)
			require.Equal(t, run.entry, run.used())
			require.Zero(t, run.budget.Snapshot().PatchUsed)
			select {
			case err := <-run.done:
				t.Fatalf("Forward returned before the stream ended: %v", err)
			default:
			}
			require.NoError(t, run.finish(t))
			require.Equal(t, run.entry, run.used())
		})
	}
}

func TestPatchedBodyKeptWhileUploadUnfinished(t *testing.T) {
	setOpenAIPatchedBodyEarlyReleaseForTest(t, true)
	upstream := &bodyReleaseUpstream{readBody: false}
	run := startBodyReleaseForward(t, "/openai/v1/responses", upstream, 1<<20, true)

	// 响应头先到、请求体还没读：这份改写体仍被传输层持有，不能退账。
	time.Sleep(50 * time.Millisecond)
	held := run.used()
	require.Greater(t, held, run.entry)
	sent, err := io.ReadAll(upstream.req.Body)
	require.NoError(t, err)
	require.Equal(t, run.entry+int64(len(sent)), held)
	require.Eventually(t, func() bool { return run.used() == run.entry }, 2*time.Second, time.Millisecond,
		"finishing the upload returns the rewritten copy")
	require.NoError(t, run.finish(t))
	require.Equal(t, run.entry, run.used())
}

func TestPatchedBodyNotReleasedEarlyOutsideScope(t *testing.T) {
	for _, tt := range []struct {
		name    string
		path    string
		status  int
		enabled bool
		wrapped bool
	}{
		{name: "compact request keeps the current policy", path: "/openai/v1/responses/compact", enabled: true, wrapped: false},
		{name: "final redirect without Location is not acceptance", path: "/openai/v1/responses", status: http.StatusTemporaryRedirect, enabled: true, wrapped: true},
		{name: "switch off", path: "/openai/v1/responses", enabled: false, wrapped: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setOpenAIPatchedBodyEarlyReleaseForTest(t, tt.enabled)
			upstream := &bodyReleaseUpstream{readBody: true, status: tt.status}
			run := startBodyReleaseForward(t, tt.path, upstream, 1<<20, true)
			require.Equal(t, tt.wrapped, isWrappedUpstreamBody(upstream.req.Body))
			time.Sleep(50 * time.Millisecond)
			require.Equal(t, upstream.usedInDo, run.used(), "the rewritten copy stays reserved until Forward returns")
			require.Greater(t, run.used(), run.entry)
			_ = run.finish(t)
			require.Equal(t, run.entry, run.used(), "Forward's exit still returns it")
		})
	}
}

func TestPatchedBodyNotWrappedWithoutBudget(t *testing.T) {
	setOpenAIPatchedBodyEarlyReleaseForTest(t, true)
	for _, tt := range []struct {
		name       string
		limit      int64
		withBudget bool
	}{
		{name: "budget disabled", limit: 0, withBudget: true},
		{name: "no budget in context", limit: 1 << 20, withBudget: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &bodyReleaseUpstream{readBody: true}
			run := startBodyReleaseForward(t, "/openai/v1/responses", upstream, tt.limit, tt.withBudget)
			require.False(t, isWrappedUpstreamBody(upstream.req.Body), "without a reservation the request must be left exactly as before")
			replay, err := upstream.req.GetBody()
			require.NoError(t, err)
			got, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.Equal(t, upstream.sent, got)
			require.NoError(t, run.finish(t))
			require.Zero(t, run.used())
		})
	}
}

func TestPatchedBodyReplayRetiredWhenAttemptFails(t *testing.T) {
	setOpenAIPatchedBodyEarlyReleaseForTest(t, true)
	// v0.2.30 (#9198) 会对首输出前的连接重置（如 io.ErrUnexpectedEOF）同号重放一次，
	// 这里要的是"一次失败就结束"，改用不可重放的传输错误。
	upstream := &bodyReleaseUpstream{err: errors.New("dial tcp: connection refused")}
	run := startBodyReleaseForward(t, "/openai/v1/responses", upstream, 1<<20, true)
	require.Error(t, run.finish(t))
	require.True(t, isWrappedUpstreamBody(upstream.req.Body))
	require.Equal(t, run.entry, run.used(), "a failed attempt returns the rewritten copy when Forward exits")
	_, err := upstream.req.GetBody()
	require.ErrorIs(t, err, errOpenAIUpstreamBodyReleased, "no exit path may leave a replay factory behind")
	// 没交给传输层的 reader 仍能读完自己的报文。
	got, err := io.ReadAll(upstream.req.Body)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

// ---- 行为回归：开关开/关两种情况下，出站报文、结果必须逐字节相同 ----

type bodyReleaseOutcome struct {
	bodies  []string
	errs    []string
	usage   []OpenAIUsage
	accepts int
}

func runBodyReleaseScenario(t *testing.T, enabled bool, body string, accounts []int64, responses func() []*http.Response) bodyReleaseOutcome {
	t.Helper()
	setOpenAIPatchedBodyEarlyReleaseForTest(t, enabled)
	gin.SetMode(gin.TestMode)
	budget := httputil.NewBodyMemoryBudget(1 << 20)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	entry := []byte(body)
	original := bytes.Clone(entry)
	require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, int64(len(entry))))
	upstream := &httpUpstreamRecorder{responses: responses()}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil).WithContext(ctx)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	var out bodyReleaseOutcome
	for _, id := range accounts {
		account := &Account{
			ID: id, Name: "openai-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
			Extra:       map[string]any{"use_responses_api": true},
		}
		// 换号重放：每个账号都从同一份入口原文开始。
		result, err := svc.Forward(ctx, c, account, entry)
		require.Equal(t, original, entry, "the entry body must stay intact for the next account")
		require.EqualValues(t, len(entry), budget.Snapshot().Used, "an attempt must not leave its rewritten copy reserved")
		if err != nil {
			out.errs = append(out.errs, err.Error())
			continue
		}
		out.accepts++
		out.usage = append(out.usage, result.Usage)
	}
	for _, sent := range upstream.bodies {
		out.bodies = append(out.bodies, string(sent))
	}
	return out
}

func jsonUpstreamResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(body))),
	}
}

func TestPatchedBodyEarlyReleaseKeepsRetryAndFailoverBehaviour(t *testing.T) {
	const okBody = `{"usage":{"input_tokens":3,"output_tokens":4}}`
	for _, tt := range []struct {
		name      string
		body      string
		accounts  []int64
		responses func() []*http.Response
		requests  int
		accepts   int
	}{
		{
			name:     "529 on the first account then the next account succeeds",
			body:     `{"model":"gpt-5","stream":false,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","content":"hi"}]}`,
			accounts: []int64{1, 2},
			responses: func() []*http.Response {
				return []*http.Response{
					jsonUpstreamResponse(529, `{"error":{"code":"upstream_pool_busy","message":"Codex upstream capacity is temporarily exhausted","type":"upstream_pool_busy"}}`),
					jsonUpstreamResponse(http.StatusOK, okBody),
				}
			},
			requests: 2,
			accepts:  1,
		},
		{
			name:     "same-account retry after a rejected field",
			body:     `{"model":"gpt-5","stream":false,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","content":"hi"}]}`,
			accounts: []int64{1},
			responses: func() []*http.Response {
				return []*http.Response{
					jsonUpstreamResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: 'max_output_tokens'","param":"max_output_tokens"}}`),
					jsonUpstreamResponse(http.StatusOK, okBody),
				}
			},
			requests: 2,
			accepts:  1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			off := runBodyReleaseScenario(t, false, tt.body, tt.accounts, tt.responses)
			on := runBodyReleaseScenario(t, true, tt.body, tt.accounts, tt.responses)
			require.Len(t, off.bodies, tt.requests, "the scenario must actually exercise the retry")
			require.Equal(t, tt.accepts, off.accepts)
			require.Equal(t, off, on, "early release must not change what is sent upstream or what comes back")
		})
	}
}
