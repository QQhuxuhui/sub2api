//go:build unit && linux

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type bodySpillTestSettings struct {
	service.SettingRepository
	mu     sync.Mutex
	values map[string]string
}

func (s *bodySpillTestSettings) GetValue(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return value, nil
}

func (s *bodySpillTestSettings) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

// bodySpillHandlerFixture 用真实的落盘组件（临时目录）和真实的 Responses 换号
// 循环。上游桩在每次被调用时执行 onAttempt，用来在「等上游」期间观察与操纵状态。
type bodySpillHandlerFixture struct {
	t        *testing.T
	h        *OpenAIGatewayHandler
	upstream *astraProCapturedUpstream
	budget   *pkghttputil.BodyMemoryBudget
	control  *service.RequestBodySpillControl
	dir      string
}

type bodySpillHookedUpstream struct {
	*astraProCapturedUpstream
	onAttempt func(n int)
	mu        sync.Mutex
	calls     int
}

func (u *bodySpillHookedUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	u.mu.Lock()
	u.calls++
	n, hook := u.calls, u.onAttempt
	u.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return u.astraProCapturedUpstream.Do(req, proxyURL, accountID, concurrency)
}

// newBodySpillHandlerFixture：component 为假时落盘组件不开启；enabled 与 groups 是
// 运营设置。
func newBodySpillHandlerFixture(t *testing.T, component, enabled bool, groups []int64, onAttempt func(fx *bodySpillHandlerFixture, n int), answers ...*http.Response) *bodySpillHandlerFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	fx := &bodySpillHandlerFixture{t: t, upstream: newAstraProCapturedUpstream(answers...), dir: filepath.Join(t.TempDir(), "spill")}
	hooked := &bodySpillHookedUpstream{astraProCapturedUpstream: fx.upstream}
	if onAttempt != nil {
		hooked.onAttempt = func(n int) { onAttempt(fx, n) }
	}
	fx.h = newOpenAIResponsesFailoverTestHandler(t, hooked)
	enableFailoverPolicy(t, fx.h, []int64{failoverTestGroupID})

	cfg := &config.Config{}
	cfg.Gateway.MaxBodySize = 64 << 20
	cfg.Gateway.RequestBodySpill = config.RequestBodySpillConfig{
		Enabled: component, Dir: fx.dir,
		MaxBytes: 1 << 30, MaxUserBytes: 1 << 30, MinFreeBytes: 1,
		WriteTimeoutSeconds: 5, SlowWriteMS: 4000, SlowRecoverySeconds: 30,
		MaxWriters: 4, MaxFiles: 16, MaxReaders: 4,
		HighWatermarkPercent: 1, LowWatermarkPercent: 0, MinBodyBytes: 16,
		ReadTimeoutSeconds: 1, ReadReservePercent: 10,
	}
	settings := &bodySpillTestSettings{}
	spill := service.ProvideRequestBodySpill(cfg, nil, settings, fx.h.gatewayService)
	t.Cleanup(spill.Stop)
	fx.control = spill.Control()
	fx.budget = pkghttputil.NewBodyMemoryBudget(1 << 20)
	fx.control.AttachBudget(fx.budget)
	require.NoError(t, fx.control.UpdateSettings(context.Background(), service.BodySpillSettings{Enabled: enabled, GroupIDs: groups}))
	return fx
}

// serve 走一遍与线上相同的入口：预算预留 → 入口读入并回填为预读体 → 处理器。
func (fx *bodySpillHandlerFixture) serve(body string) *httptest.ResponseRecorder {
	fx.t.Helper()
	c, rec := newAstraProFailoverContext(fx.t, body)
	ctx, release := pkghttputil.WithRequestBodyMemoryBudget(c.Request.Context(), fx.budget)
	defer release()
	c.Request = c.Request.WithContext(ctx)
	read, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(fx.t, err)
	requestmodel.ResetRequestBody(c.Request, read)
	fx.h.Responses(c)
	return rec
}

func (fx *bodySpillHandlerFixture) used() int64 {
	used, _ := fx.budget.Usage()
	return used
}

func (fx *bodySpillHandlerFixture) files() []string {
	entries, err := os.ReadDir(fx.dir)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(fx.t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition never held: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// bodySpillBigBody 是一份足够大的请求体，带会话字段。
func bodySpillBigBody() string {
	return `{"model":"gpt-6-astra","stream":false,"prompt_cache_key":"cache-1","input":"` + strings.Repeat("hello ", 2000) + `","reasoning":{"mode":"pro","effort":"max"}}`
}

// bodySpillUsedWithoutSpill 返回关闭落盘时、第一次转发挂在上游期间的预算占用：
// 入口原文加改写副本。
func bodySpillUsedWithoutSpill(t *testing.T, body string) int64 {
	t.Helper()
	var held int64
	fx := newBodySpillHandlerFixture(t, false, false, nil, func(fx *bodySpillHandlerFixture, n int) {
		if n == 1 {
			held = fx.used()
		}
	}, astra200())
	fx.run(body)
	require.Greater(t, held, int64(len(body)))
	return held
}

// originalReleased 报告原文是否已经离开预算：占用比关闭落盘时少了一份原文。
func (fx *bodySpillHandlerFixture) originalReleased(withoutSpill int64, body string) bool {
	return fx.used() <= withoutSpill-int64(len(body))
}

type bodySpillRun struct {
	status   int
	response string
	accounts []int64
	bodies   [][]byte
	switches int64
}

func (fx *bodySpillHandlerFixture) run(body string) bodySpillRun {
	before := fx.h.gatewayService.SnapshotOpenAIAccountSchedulerMetrics().AccountSwitchTotal
	rec := fx.serve(body)
	_, accounts, bodies := fx.upstream.snapshot()
	return bodySpillRun{
		status: rec.Code, response: rec.Body.String(), accounts: accounts, bodies: bodies,
		switches: fx.h.gatewayService.SnapshotOpenAIAccountSchedulerMetrics().AccountSwitchTotal - before,
	}
}

// 基线：组件不开启时的一次「先失败换号、再成功」。
func bodySpillBaseline(t *testing.T, body string) bodySpillRun {
	t.Helper()
	fx := newBodySpillHandlerFixture(t, false, false, nil, nil, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
	run := fx.run(body)
	require.Equal(t, http.StatusOK, run.status)
	require.Len(t, run.bodies, 2)
	require.Zero(t, fx.used())
	return run
}

// 各种关闭条件下，行为与组件不存在时逐项相同，且不产生任何文件。
func TestBodySpillResponsesOffIsIdentical(t *testing.T) {
	body := bodySpillBigBody()
	baseline := bodySpillBaseline(t, body)

	for name, build := range map[string]func() *bodySpillHandlerFixture{
		"operator off": func() *bodySpillHandlerFixture {
			return newBodySpillHandlerFixture(t, true, false, []int64{failoverTestGroupID}, nil, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		},
		"group not selected": func() *bodySpillHandlerFixture {
			return newBodySpillHandlerFixture(t, true, true, []int64{1}, nil, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		},
		"component off but operator on": func() *bodySpillHandlerFixture {
			return newBodySpillHandlerFixture(t, false, true, []int64{failoverTestGroupID}, nil, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := build()
			run := fx.run(body)
			require.Equal(t, baseline.status, run.status)
			require.Equal(t, baseline.response, run.response)
			require.Equal(t, baseline.accounts, run.accounts)
			require.Equal(t, baseline.bodies, run.bodies)
			require.Equal(t, baseline.switches, run.switches)
			require.Zero(t, fx.used())
			require.Empty(t, fx.files())
			require.Zero(t, fx.control.Status().State.Files)
		})
	}

	t.Run("watermark off", func(t *testing.T) {
		fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, nil, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())
		fx.budget.SetWatermarks(99, 98)
		// 之前请求的占用把水位抬起来过；重新建一个预算保证水位从未开启。
		fx.budget = pkghttputil.NewBodyMemoryBudget(1 << 30)
		fx.budget.SetWatermarks(99, 98)
		run := fx.run(body)
		require.Equal(t, baseline.response, run.response)
		require.Equal(t, baseline.bodies, run.bodies)
		require.Zero(t, fx.control.Status().State.Files)
	})
}

// 开启后：第一个账号的请求挂在上游期间，原文已经离开内存；换号时读回，第二次
// 发出的正文与关闭落盘时逐字节相同。
func TestBodySpillResponsesReleasesAndReadsBack(t *testing.T) {
	body := bodySpillBigBody()
	baseline := bodySpillBaseline(t, body)

	withoutSpill := bodySpillUsedWithoutSpill(t, body)
	var usedWhileWaiting, usedOnSecond int64
	var liveWhileWaiting int
	var holders int64
	fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, func(fx *bodySpillHandlerFixture, n int) {
		switch n {
		case 1:
			// 等原文被释放：预算里只剩改写副本，不再有入口那一份。
			waitFor(fx.t, func() bool { return fx.control.Status().State.Live == 1 && fx.budget.ReadBackHolders() == 1 }, "the body reaches disk")
			waitFor(fx.t, func() bool { return fx.originalReleased(withoutSpill, body) }, "the original leaves memory")
			usedWhileWaiting = fx.used()
			liveWhileWaiting = fx.control.Status().State.Live
			holders = fx.budget.ReadBackHolders()
		case 2:
			usedOnSecond = fx.used()
		}
	}, upstreamJSON(http.StatusBadRequest, encryptedErrorBody), astra200())

	run := fx.run(body)
	require.Equal(t, baseline.status, run.status)
	require.Equal(t, baseline.response, run.response)
	require.Equal(t, baseline.accounts, run.accounts)
	require.Equal(t, baseline.bodies, run.bodies, "every attempt sends exactly what it sends without spilling")
	require.Equal(t, baseline.switches, run.switches)

	require.LessOrEqual(t, usedWhileWaiting, withoutSpill-int64(len(body)), "the ingress copy is no longer charged while waiting on the upstream")
	require.Positive(t, usedWhileWaiting, "the patched copy is still held")
	require.Equal(t, 1, liveWhileWaiting)
	require.EqualValues(t, 1, holders)
	require.GreaterOrEqual(t, usedOnSecond, int64(0))

	// 结束后：预算、预留、文件全部归零；磁盘上没有带名字的文件。
	waitFor(t, func() bool { return fx.used() == 0 }, "budget returns to zero")
	waitFor(t, func() bool { s := fx.control.Status().State; return s.Files == 0 && s.Live == 0 && s.DiskBytes == 0 }, "store returns every resource")
	require.Zero(t, fx.budget.ReadBackHolders())
	require.Empty(t, fx.files())
}

// 一次成功、没有换号：原文同样在等待期间释放，响应与基线相同。
func TestBodySpillResponsesSingleAttempt(t *testing.T) {
	body := bodySpillBigBody()
	base := newBodySpillHandlerFixture(t, false, false, nil, nil, astra200())
	baseline := base.run(body)

	withoutSpill := bodySpillUsedWithoutSpill(t, body)
	released := false
	fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, func(fx *bodySpillHandlerFixture, n int) {
		waitFor(fx.t, func() bool { return fx.originalReleased(withoutSpill, body) }, "the original leaves memory")
		released = true
	}, astra200())
	run := fx.run(body)
	require.True(t, released)
	require.Equal(t, baseline.status, run.status)
	require.Equal(t, baseline.response, run.response)
	require.Equal(t, baseline.bodies, run.bodies)
	waitFor(t, func() bool { return fx.used() == 0 && fx.control.Status().State.Files == 0 }, "everything is returned")
}

// 读回失败：可重试的 503，不换号，第二个账号从未被调用，故障记入熔断窗口。
func TestBodySpillResponsesReadBackFault(t *testing.T) {
	body := bodySpillBigBody()
	withoutSpill := bodySpillUsedWithoutSpill(t, body)
	fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, func(fx *bodySpillHandlerFixture, n int) {
		if n != 1 {
			return
		}
		waitFor(fx.t, func() bool { return fx.originalReleased(withoutSpill, body) }, "the original leaves memory")
		// 让接下来的读回必然超时。
		fx.control.SetReadTimeout(time.Nanosecond)
	}, astra403(), astra200())

	c, rec := newAstraProFailoverContext(t, body)
	ctx, release := pkghttputil.WithRequestBodyMemoryBudget(c.Request.Context(), fx.budget)
	c.Request = c.Request.WithContext(ctx)
	read, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(t, err)
	requestmodel.ResetRequestBody(c.Request, read)
	fx.h.Responses(c)
	release()

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "1", rec.Header().Get("Retry-After"))
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, "service_unavailable", payload.Error.Type)
	require.Contains(t, payload.Error.Message, "could not be restored")
	_, accounts, _ := fx.upstream.snapshot()
	require.Equal(t, []int64{1}, accounts, "the second account is never tried")
	require.True(t, c.GetBool(openAIBodySpillLocalFaultKey), "the ops record will carry no upstream attribution")
	// 访问日志从请求 ctx 取账号：不再是第一个账号。
	accountID, _ := c.Request.Context().Value(ctxkey.AccountID).(int64)
	require.Zero(t, accountID)
	opsAccount, _ := c.Get(opsAccountIDKey)
	require.EqualValues(t, 0, opsAccount)

	status := fx.control.Status()
	require.EqualValues(t, 1, status.State.Breaker.Faults)
	require.EqualValues(t, 1, status.State.Breaker.Ended)
	require.EqualValues(t, 1, status.State.Breaker.Reads)
	waitFor(t, func() bool { return fx.used() == 0 && fx.control.Status().State.Files == 0 }, "everything is returned")
	require.Zero(t, fx.budget.ReadBackHolders())
}

// 换号上限已到：直接结束，不读回；最终响应与切号统计都与关闭落盘时相同。
func TestBodySpillResponsesSwitchLimitDoesNotReadBack(t *testing.T) {
	body := bodySpillBigBody()
	base := newBodySpillHandlerFixture(t, false, false, nil, nil, astra403(), astra200())
	base.h.maxAccountSwitches = 0
	baseline := base.run(body)
	require.Equal(t, []int64{1}, baseline.accounts)

	withoutSpill := bodySpillUsedWithoutSpill(t, body)
	fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, func(fx *bodySpillHandlerFixture, n int) {
		waitFor(fx.t, func() bool { return fx.originalReleased(withoutSpill, body) }, "the original leaves memory")
	}, astra403(), astra200())
	fx.h.maxAccountSwitches = 0
	run := fx.run(body)
	require.Equal(t, baseline.status, run.status)
	require.Equal(t, baseline.response, run.response)
	require.Equal(t, baseline.accounts, run.accounts)
	require.Equal(t, baseline.bodies, run.bodies)
	require.Equal(t, baseline.switches, run.switches)
	require.Zero(t, fx.control.Status().State.Breaker.Reads, "a request that will not be retried is not read back")
	waitFor(t, func() bool { return fx.used() == 0 && fx.control.Status().State.Files == 0 }, "everything is returned")
}

// 两个账号都失败：每次换号前读回一次，逐次发出的正文与最终响应同基线。
func TestBodySpillResponsesAllAccountsFail(t *testing.T) {
	body := bodySpillBigBody()
	answers := func() []*http.Response { return []*http.Response{astra403(), astra403()} }
	base := newBodySpillHandlerFixture(t, false, false, nil, nil, answers()...)
	baseline := base.run(body)

	withoutSpill := bodySpillUsedWithoutSpill(t, body)
	fx := newBodySpillHandlerFixture(t, true, true, []int64{failoverTestGroupID}, func(fx *bodySpillHandlerFixture, n int) {
		waitFor(fx.t, func() bool { return fx.originalReleased(withoutSpill, body) }, "the original leaves memory")
	}, answers()...)
	run := fx.run(body)
	require.Equal(t, baseline.status, run.status)
	require.Equal(t, baseline.response, run.response)
	require.Equal(t, baseline.accounts, run.accounts)
	require.Equal(t, baseline.bodies, run.bodies)
	require.Equal(t, baseline.switches, run.switches)
	// 第二次失败后仍会为「下一次尝试」读回，之后才发现没有可选账号。
	require.EqualValues(t, 2, fx.control.Status().State.Breaker.Reads)
	require.Zero(t, fx.control.Status().State.Breaker.Faults)
	waitFor(t, func() bool { return fx.used() == 0 && fx.control.Status().State.Files == 0 }, "everything is returned")
}

// 本地故障的 ops 记录不带任何上游归因，分类也不指向上游。
func TestBodySpillLocalFaultOpsAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account, status, message := int64(7), 502, "upstream said no"
	build := func() *service.OpsInsertErrorLogInput {
		return &service.OpsInsertErrorLogInput{
			AccountID: &account, UpstreamEndpoint: "/v1/responses", UpstreamModel: "gpt",
			UpstreamStatusCode: &status, UpstreamErrorMessage: &message, UpstreamErrorDetail: &message,
			ErrorPhase: "upstream", ErrorOwner: "provider", ErrorSource: "upstream_http",
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	untouched := build()
	suppressOpsUpstreamAttributionForLocalSpillFault(c, untouched)
	require.Equal(t, build(), untouched, "without the mark nothing changes")

	c.Set(openAIBodySpillLocalFaultKey, true)
	entry := build()
	suppressOpsUpstreamAttributionForLocalSpillFault(c, entry)
	require.Nil(t, entry.AccountID)
	require.Empty(t, entry.UpstreamEndpoint)
	require.Empty(t, entry.UpstreamModel)
	require.Nil(t, entry.UpstreamStatusCode)
	require.Nil(t, entry.UpstreamErrorMessage)
	require.Nil(t, entry.UpstreamErrorDetail)
	require.Nil(t, entry.UpstreamErrors)
	require.Equal(t, "internal", entry.ErrorPhase)
	require.Equal(t, "platform", entry.ErrorOwner)
	require.Equal(t, "gateway", entry.ErrorSource)
	suppressOpsUpstreamAttributionForLocalSpillFault(nil, entry)
	suppressOpsUpstreamAttributionForLocalSpillFault(c, nil)
}

// 挂点位置：换一种写法挪动它们会让这些断言失败。
func TestBodySpillHookPlacement(t *testing.T) {
	read := func(name string) []string {
		raw, err := os.ReadFile(name)
		require.NoError(t, err)
		lines := strings.Split(string(raw), "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(lines[i])
		}
		return lines
	}
	indexOf := func(lines []string, text string, from int) int {
		for i := from; i < len(lines); i++ {
			if lines[i] == text {
				return i
			}
		}
		return -1
	}
	handler := read("openai_gateway_handler.go")
	forward := indexOf(handler, "return h.gatewayService.Forward(forwardCtx, c, account, takeBytes(&attemptBody))", 0)
	require.Positive(t, forward)
	park := indexOf(handler, "parkCtx := h.parkResponsesBodySpill(c, bodySpill, apiKey.ID, &body, &sessionHashBody, &forwardBody, &callIDShortener)", 0)
	require.Positive(t, park)
	require.Less(t, park, forward)
	require.Less(t, forward-park, 30, "Park sits right before the Forward call")
	// Forward 的 ctx 以 park 返回的 ctx 为底（池平台、video lease 叠加其上），不能被别的 ctx 覆盖。
	base := indexOf(handler, "forwardCtx := parkCtx", park)
	require.Positive(t, base)
	require.Less(t, base, forward)
	require.Equal(t, -1, indexOf(handler[base+1:forward], "forwardCtx := c.Request.Context()", 0))
	require.Equal(t, "bodySpill.EndAttempt()", handler[forward+2], "EndAttempt follows the Forward call")

	restore := "if !h.restoreResponsesBodySpill(c, bodySpill, streamStarted, &body, &sessionHashBody, &forwardBody) {"
	first := indexOf(handler, restore, 0)
	selecting := indexOf(handler, `reqLog.Debug("openai.account_selecting", zap.Int("excluded_account_count", len(failedAccountIDs)))`, first)
	require.Positive(t, first)
	require.Equal(t, first+4, selecting, "the body is restored right before account selection")
	second := indexOf(handler, restore, first+1)
	require.Positive(t, second, "and again on the failover branch")
	require.Equal(t, "h.gatewayService.RecordOpenAIAccountSwitch()", handler[second+3], "the switch is reported only after the body is back")

	logger := read("ops_error_logger.go")
	count := 0
	for i, line := range logger {
		if line == "suppressOpsUpstreamAttributionForLocalSpillFault(c, entry)" {
			count++
			require.Equal(t, "enqueueOpsErrorLog(ops, entry)", logger[i+1])
		}
	}
	require.Equal(t, 2, count, "both final ops records pass through the cleanup")

	forwardFile := read("../service/openai_gateway_forward.go")
	arm := indexOf(forwardFile, "bodySpillArm(ctx, c, body, lineageEntryBody, requestView.body, &originalBody, &canonicalImageIntentBody)", 0)
	require.Positive(t, arm, "the spill is armed right after the request is built, with no extra references kept")
	wait := indexOf(forwardFile, "upstreamWait := bodyobs.BeginUpstreamWait(&upstreamReq)", arm)
	require.Positive(t, wait, "the upstream wait starts after the spill is armed")
}

// 上一个账号的错误命中免监控规则时，本地读回故障的记录仍然要留下。
func TestBodySpillLocalFaultIsNotSkippedByPreviousAccountRule(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{SkipMonitoring: true}})
	require.True(t, shouldSkipFinalOpsFailure(c), "without a local fault the previous rule applies")
	c.Set(service.OpsSkipPassthroughKey, true)
	c.Set(openAIBodySpillLocalFaultKey, true)
	require.False(t, shouldSkipFinalOpsFailure(c), "a local read back fault is always recorded")
}
