//go:build unit

package bodyobs

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 等待跟踪用真实的本地 HTTP 服务器与标准库 Transport 验证；这里用真实时钟，
// 断言只看计数和量级。

func newWaitHarness(t *testing.T) (*Aggregator, context.Context) {
	t.Helper()
	agg := NewAggregator(nil, true)
	_, gen := agg.State()
	return agg, WithRequest(context.Background(), NewRequest(agg, gen))
}

func sealAll(agg *Aggregator) WaitStats {
	var total WaitStats
	for _, snap := range agg.Seal(true) {
		total.Add(snap.Wait)
	}
	return total
}

func doTraced(t *testing.T, client *http.Client, ctx context.Context, method, url, body string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	require.NoError(t, err)
	wait := BeginUpstreamWait(&req)
	require.NotNil(t, wait)
	resp, err := client.Do(req)
	wait.Done(err)
	wait.Done(err) // 重复调用只生效一次
	return resp, err
}

func drain(resp *http.Response) {
	if resp != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func TestBodyBufferWaitHTTP1AndHTTP2(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	for _, h2 := range []bool{false, true} {
		name := "HTTP/1.1"
		if h2 {
			name = "HTTP/2"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(handler)
			srv.EnableHTTP2 = h2
			srv.StartTLS()
			defer srv.Close()

			agg, ctx := newWaitHarness(t)
			body := strings.Repeat("x", 4096)
			resp, err := doTraced(t, srv.Client(), ctx, http.MethodPost, srv.URL, body)
			require.NoError(t, err)
			if h2 {
				require.Equal(t, 2, resp.ProtoMajor)
			} else {
				require.Equal(t, 1, resp.ProtoMajor)
			}
			drain(resp)

			wait := sealAll(agg)
			require.Equal(t, int64(1), wait.Paired)
			require.Zero(t, wait.SendsUnpaired)
			require.Zero(t, wait.CallsWithoutSend)
			require.GreaterOrEqual(t, wait.SumMs, int64(50))
			require.Less(t, wait.SumMs, int64(5000))
			require.InDelta(t, float64(len(body))*float64(wait.SumMs), wait.ByteMs, 0.5)
			require.GreaterOrEqual(t, wait.WaitingMs, int64(50))
		})
	}
}

func TestBodyBufferWaitManyCallsAllKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	agg, ctx := newWaitHarness(t)
	for i := 0; i < 11; i++ {
		resp, err := doTraced(t, srv.Client(), ctx, http.MethodPost, srv.URL, "body")
		require.NoError(t, err)
		drain(resp)
	}
	wait := sealAll(agg)
	require.Equal(t, int64(11), wait.Paired)
	require.Zero(t, wait.SendsUnpaired+wait.CallsWithoutSend)
}

func TestBodyBufferWaitRedirectIsOneSample(t *testing.T) {
	var hits int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		hits++
		mu.Unlock()
		if r.URL.Path == "/first" {
			http.Redirect(w, r, "/second", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	agg, ctx := newWaitHarness(t)
	resp, err := doTraced(t, srv.Client(), ctx, http.MethodPost, srv.URL+"/first", "payload")
	require.NoError(t, err)
	drain(resp)
	require.Equal(t, 2, hits, "同一次调用发送了两次")
	wait := sealAll(agg)
	require.Equal(t, int64(1), wait.Paired)
	require.Zero(t, wait.SendsUnpaired+wait.CallsWithoutSend)
}

func TestBodyBufferWaitInterimResponseDoesNotEndEarly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	agg, ctx := newWaitHarness(t)
	resp, err := doTraced(t, srv.Client(), ctx, http.MethodPost, srv.URL, "payload")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	drain(resp)
	wait := sealAll(agg)
	require.Equal(t, int64(1), wait.Paired)
	require.GreaterOrEqual(t, wait.SumMs, int64(100), "103 之后到最终响应头的时间必须计入")
}

func TestBodyBufferWaitExpectContinue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 读取正文会触发 100 Continue
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	agg, ctx := newWaitHarness(t)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(strings.Repeat("y", 2048)))
	require.NoError(t, err)
	req.Header.Set("Expect", "100-continue")
	wait := BeginUpstreamWait(&req)
	client := srv.Client()
	client.Transport.(*http.Transport).ExpectContinueTimeout = time.Second
	resp, err := client.Do(req)
	wait.Done(err)
	require.NoError(t, err)
	drain(resp)
	stats := sealAll(agg)
	require.Equal(t, int64(1), stats.Paired)
	require.Zero(t, stats.SendsUnpaired+stats.CallsWithoutSend)
	require.GreaterOrEqual(t, stats.SumMs, int64(50))
}

// 上游调用没有正常返回（例如 panic 后被上层恢复）时 Done 不会被调用；请求结算
// 必须兜底终结，否则「在等待的调用数」会一直多算，空闲分钟也在累加等待量。
func TestBodyBufferWaitSettleClosesAbandonedCalls(t *testing.T) {
	clock := newFakeClock(baseTime)
	agg := NewAggregator(clock.Now, true)
	_, gen := agg.State()
	obs := NewRequest(agg, gen)
	ctx := WithRequest(context.Background(), obs)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.invalid", strings.NewReader("x"))
	require.NoError(t, err)
	wait := BeginUpstreamWait(&req)
	// 模拟传输层报告「请求已发完」，随后调用方 panic，Done 没有执行。
	httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
	never := BeginUpstreamWait(&req) // 第二次调用连发送都没发生

	clock.Advance(10 * time.Second) // 11:59:40
	obs.Settle(Settlement{GroupID: 1, Entrance: "POST /v1/responses"})
	wait.Done(nil) // 结算之后迟到的 Done 不再生效
	never.Done(nil)

	clock.Set(time.Date(2026, 12, 13, 12, 3, 0, 0, time.UTC))
	snaps := agg.Seal(false)
	require.Len(t, snaps, 4)
	require.Equal(t, int64(10000), snaps[0].Wait.WaitingMs)
	require.Equal(t, int64(1), snaps[0].Wait.SendsUnpaired)
	require.Equal(t, int64(1), snaps[0].Wait.CallsWithoutSend)
	require.Zero(t, snaps[0].Wait.Paired)
	for _, snap := range snaps[1:] {
		require.Zero(t, snap.Wait.WaitingMs, "空闲分钟不得继续累加等待量")
		require.Zero(t, snap.Wait.SendsUnpaired+snap.Wait.CallsWithoutSend)
	}
}

func TestBodyBufferWaitFailureTerminalStates(t *testing.T) {
	t.Run("发出后失败记未配对", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, _, err := hj.Hijack()
			require.NoError(t, err)
			_ = conn.Close() // 不回任何响应
		}))
		defer srv.Close()
		agg, ctx := newWaitHarness(t)
		resp, err := doTraced(t, srv.Client(), ctx, http.MethodPost, srv.URL, "payload")
		require.Error(t, err)
		drain(resp)
		wait := sealAll(agg)
		require.Zero(t, wait.Paired)
		require.Equal(t, int64(1), wait.SendsUnpaired)
		require.Zero(t, wait.CallsWithoutSend)
	})
	t.Run("未发送即失败记无发送", func(t *testing.T) {
		// 连接一律建立失败。不用「关掉的测试服务器」：它的端口可能被同时运行的别的
		// 测试重新占用，请求就会真的发出去。
		client := &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("connection refused")
			},
		}}
		agg, ctx := newWaitHarness(t)
		resp, err := doTraced(t, client, ctx, http.MethodPost, "http://127.0.0.1:9/", "payload")
		require.Error(t, err)
		drain(resp)
		wait := sealAll(agg)
		require.Zero(t, wait.Paired)
		require.Zero(t, wait.SendsUnpaired)
		require.Equal(t, int64(1), wait.CallsWithoutSend)
		require.Zero(t, wait.WaitingMs)
	})
	t.Run("没有经过标准传输的调用记无发送", func(t *testing.T) {
		agg, ctx := newWaitHarness(t)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin.invalid", strings.NewReader("x"))
		require.NoError(t, err)
		wait := BeginUpstreamWait(&req)
		wait.Done(nil) // 插件接管：没有任何 WroteRequest 回调
		stats := sealAll(agg)
		require.Equal(t, int64(1), stats.CallsWithoutSend)
		require.Zero(t, stats.Paired)
	})
}
