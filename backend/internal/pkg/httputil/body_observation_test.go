//go:build unit

package httputil

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	"github.com/stretchr/testify/require"
)

// 这些用例走真实的读取函数与真实预算，验证入口正文长度的四个记录点。

type observedRead struct {
	size  string
	bytes int64
}

// readObserved 用给定预算读取请求并返回观测到的大小档与字节。
func readObserved(t *testing.T, req *http.Request, budgetBytes int64, read func(*http.Request) ([]byte, error)) (observedRead, error) {
	t.Helper()
	now := time.Date(2026, 12, 13, 12, 0, 10, 0, time.UTC)
	agg := bodyobs.NewAggregator(func() time.Time { return now }, true)
	_, gen := agg.State()
	obs := bodyobs.NewRequest(agg, gen)
	ctx := bodyobs.WithRequest(req.Context(), obs)
	ctx, release := WithRequestBodyMemoryBudget(ctx, NewBodyMemoryBudget(budgetBytes))
	defer release()
	req = req.WithContext(ctx)

	_, err := read(req)
	obs.Settle(bodyobs.Settlement{GroupID: 1, Entrance: "POST /v1/responses"})
	snaps := agg.Seal(true)
	require.Len(t, snaps, 1)
	require.Len(t, snaps[0].Totals, 1)
	return observedRead{size: snaps[0].Totals[0].Size, bytes: snaps[0].Totals[0].Bytes}, err
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write(raw)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestBodyObservationIngressLength(t *testing.T) {
	const sixMiB = 6 << 20
	plain := bytes.Repeat([]byte("a"), sixMiB)

	t.Run("未压缩正文读完后在拼接预留时被拒仍记下长度", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(plain))
		// 预算够分块读完 6MiB，但不够再申请 6MiB 的拼接缓冲。
		got, err := readObserved(t, req, 9<<20, ReadRequestBodyWithPrealloc)
		require.ErrorIs(t, err, ErrRequestBodyMemoryBudget)
		require.Equal(t, observedRead{size: "gt_5m", bytes: sixMiB}, got)
	})

	t.Run("未压缩正文正常读取", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(plain[:2<<20]))
		got, err := readObserved(t, req, 64<<20, ReadRequestBodyWithPrealloc)
		require.NoError(t, err)
		require.Equal(t, observedRead{size: "le_5m", bytes: 2 << 20}, got)
	})

	t.Run("压缩正文取解压后的长度", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(gzipBytes(t, plain)))
		req.Header.Set("Content-Encoding", "gzip")
		got, err := readObserved(t, req, 64<<20, ReadRequestBodyWithPrealloc)
		require.NoError(t, err)
		require.Equal(t, observedRead{size: "gt_5m", bytes: sixMiB}, got)
	})

	t.Run("压缩正文完整解码后在拼接预留时被拒仍记下解压长度", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(gzipBytes(t, plain)))
		req.Header.Set("Content-Encoding", "gzip")
		got, err := readObserved(t, req, 9<<20, ReadRequestBodyWithPrealloc)
		require.ErrorIs(t, err, ErrRequestBodyMemoryBudget)
		require.Equal(t, observedRead{size: "gt_5m", bytes: sixMiB}, got)
	})

	t.Run("压缩流损坏为未知", func(t *testing.T) {
		broken := gzipBytes(t, plain)
		broken = broken[:len(broken)/2]
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(broken))
		req.Header.Set("Content-Encoding", "gzip")
		got, err := readObserved(t, req, 64<<20, ReadRequestBodyWithPrealloc)
		require.Error(t, err)
		require.Equal(t, observedRead{size: "unknown"}, got)
	})

	t.Run("预读后再读与规范化不改变已记录的长度", func(t *testing.T) {
		body := []byte("{\"model\":\"m\",\"input\":\"a\tb\"}") // 字符串里的裸制表符会被规范化转义
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		got, err := readObserved(t, req, 64<<20, func(r *http.Request) ([]byte, error) {
			first, err := ReadRequestBodyWithPrealloc(r)
			if err != nil {
				return nil, err
			}
			// 模拟业务改写后回填，再由 handler 宽松读取并规范化。
			rewritten := append(bytes.Repeat([]byte(" "), 100), first...)
			r.Body = NewPrereadBody(rewritten)
			return ReadLenientJSONRequestBodyWithPrealloc(r, 64<<20)
		})
		require.NoError(t, err)
		require.Equal(t, observedRead{size: "le_1m", bytes: int64(len(body))}, got)
	})

	t.Run("只有回填正文时取回填长度", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Body = NewPrereadBody(plain[:1024])
		got, err := readObserved(t, req, 64<<20, ReadRequestBodyWithPrealloc)
		require.NoError(t, err)
		require.Equal(t, observedRead{size: "le_1m", bytes: 1024}, got)
	})

	t.Run("没有观测对象时读取行为不变", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(plain[:1024]))
		ctx, release := WithRequestBodyMemoryBudget(context.Background(), NewBodyMemoryBudget(64<<20))
		defer release()
		body, err := ReadRequestBodyWithPrealloc(req.WithContext(ctx))
		require.NoError(t, err)
		require.Len(t, body, 1024)
	})
}

func TestBodyMemoryBudgetUsageIsReadOnly(t *testing.T) {
	budget := NewBodyMemoryBudget(1000)
	ctx, release := WithRequestBodyMemoryBudget(context.Background(), budget)
	require.NoError(t, ReserveRequestBodyMemory(ctx, 600))
	require.Error(t, ReserveRequestBodyMemory(ctx, 600))

	used, limit := budget.Usage()
	require.Equal(t, int64(600), used)
	require.Equal(t, int64(1000), limit)
	_, _ = budget.Usage()

	// Usage 不得清掉 Snapshot 的窗口统计。
	snapshot := budget.Snapshot()
	require.Equal(t, int64(600), snapshot.Peak)
	require.Equal(t, int64(1), snapshot.IngressRejected)

	release()
	used, _ = budget.Usage()
	require.Zero(t, used)
	var nilBudget *BodyMemoryBudget
	used, limit = nilBudget.Usage()
	require.Zero(t, used+limit)
}
