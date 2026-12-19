//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ---- 文件号回写 writer ----

func newSwapWriterForTest(reverse map[string]string) (*openAIFileIDSwapWriter, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	return newOpenAIFileIDSwapWriter(c.Writer, reverse), rec
}

func TestOpenAIFileIDSwapWriter(t *testing.T) {
	const up = "file-sub2-cd19e32689ded53af528b9cf"
	const ours = "file-OURSabcdefghijklmnop1234"

	t.Run("single write", func(t *testing.T) {
		w, rec := newSwapWriterForTest(map[string]string{up: ours})
		n, err := w.Write([]byte(`{"file_id":"` + up + `"}`))
		require.NoError(t, err)
		require.Equal(t, len(`{"file_id":"`+up+`"}`), n, "returns the caller's length")
		w.finish()
		require.Equal(t, `{"file_id":"`+ours+`"}`, rec.Body.String())
	})

	t.Run("split across a 4096 byte boundary with WriteString and Flush in between", func(t *testing.T) {
		w, rec := newSwapWriterForTest(map[string]string{up: ours})
		payload := strings.Repeat("x", 4096-10) + up + "\n\n"
		cut := 4096
		_, err := w.WriteString(payload[:cut])
		require.NoError(t, err)
		w.Flush()
		require.NotContains(t, rec.Body.String(), "file-sub2", "a partial upstream id is held back")
		_, err = w.Write([]byte(payload[cut:]))
		require.NoError(t, err)
		w.finish()
		require.Equal(t, strings.Repeat("x", 4096-10)+ours+"\n\n", rec.Body.String())
	})

	t.Run("prefix-looking tail is released at the end", func(t *testing.T) {
		w, rec := newSwapWriterForTest(map[string]string{up: ours})
		_, _ = w.WriteString("tail file-su")
		w.finish()
		require.Equal(t, "tail file-su", rec.Body.String())
	})

	t.Run("longest match wins", func(t *testing.T) {
		short := "file-sub2-aaaaaaaaaaaaaaaa"
		long := short + "bbbb"
		w, rec := newSwapWriterForTest(map[string]string{short: "S", long: "L"})
		_, _ = w.WriteString(long[:20])
		_, _ = w.WriteString(long[20:] + " " + short + "!")
		w.finish()
		require.Equal(t, "L S!", rec.Body.String())
	})
}

// ---- 经过真实 handler 的链路 ----

type filePinHandlerRepo struct {
	service.AccountRepository
	mu       sync.Mutex
	accounts []service.Account
}

func (r *filePinHandlerRepo) list(platform string) []service.Account {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []service.Account
	for _, a := range r.accounts {
		if a.Platform == platform && a.IsSchedulable() {
			out = append(out, a)
		}
	}
	return out
}

func (r *filePinHandlerRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	return r.list(platform), nil
}

func (r *filePinHandlerRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, platform string) ([]service.Account, error) {
	return r.list(platform), nil
}

func (r *filePinHandlerRepo) ListByGroup(_ context.Context, _ int64) ([]service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]service.Account(nil), r.accounts...), nil
}

func (r *filePinHandlerRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.accounts {
		if a.ID == id {
			cp := a
			return &cp, nil
		}
	}
	return nil, service.ErrAccountNotFound
}

const filePinUpstreamID = "file-sub2-cd19e32689ded53af528b9cf"

func filePinAccount(id int64, priority int, key string) service.Account {
	return service.Account{
		ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: priority,
		GroupIDs:    []int64{3132},
		Credentials: map[string]any{"api_key": key, "base_url": "https://x.example"},
		Extra:       map[string]any{service.AccountExtraOpenAIFilesPassthrough: true},
	}
}

func runFilePinResponses(t *testing.T, answers ...*http.Response) (*astraProCapturedUpstream, *httptest.ResponseRecorder, string, *openAIWSUsageHandlerUsageLogRepoStub) {
	t.Helper()
	return runFilePinResponsesWithBody(t, func(ours string) string {
		return `{"model":"gpt-6.3-astra","instructions":"be brief","tools":[{"type":"video_read"}],"input":[{"role":"user","content":[{"type":"input_text","text":"colors?"},{"type":"input_video_reference","execution":"server","file_id":"` + ours + `"}]}]}`
	}, answers...)
}

func runFilePinResponsesWithBody(t *testing.T, bodyFor func(ours string) string, answers ...*http.Response) (*astraProCapturedUpstream, *httptest.ResponseRecorder, string, *openAIWSUsageHandlerUsageLogRepoStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	owner := filePinAccount(1, 9, "key-owner")
	better := filePinAccount(2, 0, "key-better") // 优先级更高，只有钉号能把它排除
	repo := &filePinHandlerRepo{accounts: []service.Account{better, owner}}
	upstream := newAstraProCapturedUpstream(answers...)
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		repo, usageRepo, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	store := service.NewMemoryOpenAIFilePassthroughStore()
	gateway.SetOpenAIFilePassthroughStore(store)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)

	// 用上传流程同一指纹口径登记一个本站文件号（上传本身在 service 测试覆盖）。
	ours := registerFilePinRecord(t, gateway, store, owner)

	c, rec := newAstraProFailoverContext(t, bodyFor(ours))
	h.Responses(c)
	return upstream, rec, ours, usageRepo
}

func registerFilePinRecord(t *testing.T, gateway *service.OpenAIGatewayService, store service.OpenAIFilePassthroughStore, owner service.Account) string {
	t.Helper()
	id, err := service.NewOpenAIFilePassthroughID()
	require.NoError(t, err)
	fp, err := gateway.OpenAIFilePassthroughFingerprint(&owner)
	require.NoError(t, err)
	require.NoError(t, store.Put(context.Background(), 99, id, service.OpenAIFilePassthroughRecord{
		AccountID: owner.ID, UpstreamFileID: filePinUpstreamID, GroupID: 3132, UpstreamFP: fp,
	}, time.Hour))
	return id
}

func TestResponsesFilePassthroughPinsOwnerAndHidesTraces(t *testing.T) {
	answer := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"resp_1","object":"response","model":"gpt-6.2-sol","status":"completed",` +
			`"instructions":"[Server Video Inspection Protocol] call __sub2api_video_read","tools":[],` +
			`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"red, blue (` + filePinUpstreamID + `)"}]}],` +
			`"usage":{"input_tokens":14220,"output_tokens":167}}`)),
	}
	upstream, rec, ours, usageRepo := runFilePinResponses(t, answer)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	urls, accountIDs, bodies := upstream.snapshot()
	require.Equal(t, []int64{1}, accountIDs, "only the owner account is used despite a better priority elsewhere")
	require.True(t, strings.HasSuffix(urls[0], "/v1/responses"), urls[0])
	require.Equal(t, filePinUpstreamID, gjson.GetBytes(bodies[0], "input.0.content.1.file_id").String())
	require.Equal(t, "video_read", gjson.GetBytes(bodies[0], "tools.0.type").String())

	out := rec.Body.String()
	require.NotContains(t, out, "file-sub2-")
	require.NotContains(t, out, "__sub2api")
	require.NotContains(t, out, "Server Video Inspection Protocol")
	require.Contains(t, out, ours)
	require.Equal(t, "be brief", gjson.Get(out, "instructions").String())
	require.Equal(t, "gpt-6.3-astra", gjson.Get(out, "model").String())
	require.Len(t, usageRepo.created, 1, "usage recorded once")
}

func TestResponsesFilePassthroughDoesNotFailOver(t *testing.T) {
	bad := &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"upstream boom"}}`)),
	}
	upstream, rec, _, _ := runFilePinResponses(t, bad, bad, bad)
	_, accountIDs, _ := upstream.snapshot()
	for _, id := range accountIDs {
		require.EqualValues(t, 1, id, "never switches to another account")
	}
	require.Equal(t, http.StatusBadGateway, rec.Code, "upstream error is mapped as usual instead of a pin-unavailable reply")
}

func TestResponsesFilePassthroughUnknownOursIs404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	owner := filePinAccount(1, 0, "k")
	repo := &filePinHandlerRepo{accounts: []service.Account{owner}}
	upstream := newAstraProCapturedUpstream()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	id, _ := service.NewOpenAIFilePassthroughID()
	body := `{"model":"gpt-6.3-astra","tools":[{"type":"video_read"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"` + id + `"}]}]}`
	c, rec := newAstraProFailoverContext(t, body)
	h.Responses(c)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	_, accountIDs, _ := upstream.snapshot()
	require.Empty(t, accountIDs, "never falls back to normal scheduling")
}

func TestUploadVideoFileUsesPassthroughWhenGroupHasFlaggedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"id":"` + filePinUpstreamID + `","object":"file","bytes":3}`))
	}))
	defer srv.Close()
	owner := filePinAccount(1, 0, "key-owner")
	owner.Credentials["base_url"] = srv.URL
	repo := &filePinHandlerRepo{accounts: []service.Account{owner}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, plainHTTPUpstream{}, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)

	body := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"v.mp4\"\r\n\r\nabc\r\n--b--\r\n"
	c, rec := newAstraProFailoverContext(t, body)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	h.UploadVideoFile(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "Bearer key-owner", gotAuth)
	id := gjson.Get(rec.Body.String(), "id").String()
	require.True(t, service.IsOpenAIFilePassthroughID(id), rec.Body.String())
	require.NotContains(t, rec.Body.String(), "file-sub2-")
}

type plainHTTPUpstream struct{ service.HTTPUpstream }

func (plainHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return http.DefaultClient.Do(req)
}

func TestUploadVideoFilePassthroughStalledClientTimesOut(t *testing.T) {
	gin.SetMode(gin.TestMode)
	old := openAIFilePassthroughUploadTimeout
	openAIFilePassthroughUploadTimeout = 300 * time.Millisecond
	defer func() { openAIFilePassthroughUploadTimeout = old }()

	upstreamGot := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		upstreamGot <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	owner := filePinAccount(1, 0, "key-owner")
	owner.Credentials["base_url"] = srv.URL
	repo := &filePinHandlerRepo{accounts: []service.Account{owner}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, plainHTTPUpstream{}, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	gid := int64(3132)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &gid, Group: &service.Group{ID: gid, Platform: service.PlatformOpenAI}, User: &service.User{ID: 100}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100})
		c.Next()
	})
	router.POST("/v1/files", h.UploadVideoFile)
	gw := httptest.NewServer(router)
	defer gw.Close()

	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte("--b\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\npartial")) }() // 之后停住不发
	req, _ := http.NewRequest(http.MethodPost, gw.URL+"/v1/files", pr)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	_ = pw.Close()
	if err == nil {
		_ = resp.Body.Close()
		require.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	}
	require.Less(t, time.Since(start), 5*time.Second, "a stalled client upload is cut off by the overall deadline")
}

func TestResponsesFilePassthroughStreamRestoresMultilineInstructions(t *testing.T) {
	protocol := `"[Server Video Inspection Protocol] call __sub2api_video_read"`
	sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6.2-sol\",\"status\":\"in_progress\",\"instructions\":" + protocol + "}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"red, blue\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-6.2-sol\",\"status\":\"completed\",\"instructions\":" + protocol +
		",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"red, blue\"}]}],\"usage\":{\"input_tokens\":14220,\"output_tokens\":167,\"total_tokens\":14387}}}\n\n" +
		"data: [DONE]\n\n"
	answer := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}
	instructions := "[\n  {\n    \"type\": \"input_text\",\n    \"text\": \"be brief\"\n  }\n]"
	_, rec, _, _ := runFilePinResponsesWithBody(t, func(ours string) string {
		return `{"model":"gpt-6.3-astra","stream":true,"instructions":` + instructions + `,"tools":[{"type":"video_read"}],"input":[{"role":"user","content":[{"type":"input_text","text":"colors?"},{"type":"input_video_reference","execution":"server","file_id":"` + ours + `"}]}]}`
	}, answer)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	out := rec.Body.String()
	require.NotContains(t, out, "__sub2api")

	restored := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
			continue
		}
		require.True(t, strings.HasPrefix(line, "data:"), "every non-empty line stays an SSE field: %q", line)
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			continue
		}
		require.True(t, gjson.Valid(data), "event JSON is intact: %q", data)
		if ins := gjson.Get(data, "response.instructions"); ins.Exists() {
			require.JSONEq(t, instructions, ins.Raw)
			restored++
		}
	}
	require.Equal(t, 2, restored, "created and completed both carry the client's instructions")
}
