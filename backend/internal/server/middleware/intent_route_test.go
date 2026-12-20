//go:build unit

package middleware

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	_ "modernc.org/sqlite"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestIsIntentRoutableRequest(t *testing.T) {
	newReq := func(method, path, contentType string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		return r
	}
	for _, path := range []string{"/v1/messages", "/v1/chat/completions", "/v1/responses", "/v1/responses/",
		"/v1beta/models/gemini-2.5-pro:generateContent", "/v1beta/models/gemini-2.5-pro:streamGenerateContent"} {
		require.True(t, isIntentRoutableRequest(newReq(http.MethodPost, path, "application/json; charset=utf-8")), path)
	}
	for _, path := range []string{"/v1/messages/count_tokens", "/v1/images/generations", "/v1/embeddings", "/v1/models",
		"/v1beta/models/gemini-2.5-pro:countTokens", "/v1/audio/speech",
		// Gemini Interactions 两个入口不参与意图路由（会话绑定账号）。
		"/v1beta/interactions", "/v1/interactions"} {
		require.False(t, isIntentRoutableRequest(newReq(http.MethodPost, path, "application/json")), path)
	}
	require.False(t, isIntentRoutableRequest(newReq(http.MethodGet, "/v1/messages", "application/json")))
	require.False(t, isIntentRoutableRequest(newReq(http.MethodPost, "/v1/chat/completions", "multipart/form-data; boundary=x")))

	own := newReq(http.MethodPost, "/v1/chat/completions", "application/json")
	own.Header.Set(service.IntentRouteInternalHeader, "1")
	require.False(t, isIntentRoutableRequest(own), "the classifier's own call is never classified")
}

// Without a router service (or for groups that do not use the feature) the
// middleware must be a transparent pass-through.
func TestIntentRoute_PassesThroughUntouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"claude","messages":[{"role":"user","content":"hello"}]}`

	for name, install := range map[string]func(*gin.Context){
		"no service":    func(*gin.Context) {},
		"no api key":    func(*gin.Context) {},
		"key w/o group": func(c *gin.Context) { c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 1}) },
	} {
		t.Run(name, func(t *testing.T) {
			var router *service.IntentRouterService
			if name != "no service" {
				router = &service.IntentRouterService{}
			}
			w := httptest.NewRecorder()
			c, engine := gin.CreateTestContext(w)
			var seen []byte
			engine.POST("/v1/messages", func(c *gin.Context) { install(c); c.Next() }, IntentRoute(router), func(c *gin.Context) {
				seen, _ = io.ReadAll(c.Request.Body)
				require.Nil(t, service.IntentRouteDecisionFromContext(c.Request.Context()))
				c.Status(http.StatusNoContent)
			})
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			engine.HandleContext(c)
			require.Equal(t, http.StatusNoContent, w.Code)
			require.Equal(t, body, string(seen))
		})
	}
}

// The handler must read exactly the bytes the client sent, and still hit the
// original reader's error (e.g. the body size limit) where it would have.
func TestReplayReadCloser(t *testing.T) {
	failing := &erroringReader{data: []byte("-tail"), err: io.ErrUnexpectedEOF}
	head := []byte("head")
	rc := &replayReadCloser{Reader: io.MultiReader(bytes.NewReader(head), failing), closer: failing}

	got, err := io.ReadAll(rc)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, "head-tail", string(got))
	require.NoError(t, rc.Close())
	require.True(t, failing.closed, "closing reaches the original body")
}

type erroringReader struct {
	data   []byte
	err    error
	closed bool
}

func (r *erroringReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *erroringReader) Close() error { r.closed = true; return nil }

// Root aliases wrap their handler instead of joining a route group; the wrapper
// must hand the request on untouched and run the handler exactly once.
func TestWithIntentRoute_RunsTheHandlerOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"gpt","input":"hello"}`
	calls := 0
	var seen []byte
	handler := WithIntentRoute(nil, func(c *gin.Context) {
		calls++
		seen, _ = io.ReadAll(c.Request.Body)
		c.Status(http.StatusNoContent)
	})

	w := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(w)
	engine.POST("/responses", handler)
	c.Request = httptest.NewRequest(http.MethodPost, "/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	engine.HandleContext(c)

	require.Equal(t, 1, calls)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Equal(t, body, string(seen))
}

func TestIntentRoute_OversizedRequestKeepsScope(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:intent_middleware_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	group, err := client.Group.Create().SetName("intent-group").SetPlatform("openai").Save(ctx)
	require.NoError(t, err)
	_, err = client.IntentRouter.Create().SetGroupID(group.ID).SetEnabled(true).SetClassifierAPIKey("test-key").SetClassifierModel("test-model").SetRules([]domain.IntentRule{{Name: "coding", Enabled: true, AccountIDs: []int64{42}}}).Save(ctx)
	require.NoError(t, err)
	router := service.NewIntentRouterService(client, nil, nil)
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("chunked=%v", chunked), func(t *testing.T) {
			body := `{"previous_response_id":"resp_old","input":"` + strings.Repeat("x", int(router.MaxBodyBytes())) + `"}`
			engine := gin.New()
			engine.POST("/responses", func(c *gin.Context) {
				c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID})
				c.Next()
			}, IntentRoute(router), func(c *gin.Context) {
				got, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				require.Equal(t, body, string(got))
				d := service.IntentRouteDecisionFromContext(c.Request.Context())
				require.NotNil(t, d, "classification bypass must retain response ownership scope")
				require.Empty(t, d.AccountIDs)
				require.Equal(t, []int64{42}, d.ScopeAccountIDs)
			})
			req := httptest.NewRequest(http.MethodPost, "/responses", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if chunked {
				req.ContentLength = -1
			}
			engine.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
}

type stubProbeAvailability struct{ ok bool }

func (s stubProbeAvailability) HasServableAccountNow(context.Context, int64, string, string) bool {
	return s.ok
}

// A group that answers channel-monitor challenges replies itself — the handler
// never runs — after a short delay, without an intent router, and only for the
// challenge, in scope, when the group could serve the model.
func TestIntentRoute_AnswersMonitorChallenge(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:intent_monitor_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	group, err := client.Group.Create().SetName("monitor-group").SetPlatform("anthropic").Save(ctx)
	require.NoError(t, err)
	router := service.NewIntentRouterService(client, nil, nil)
	_, err = router.SaveMonitorProbeAnswer(ctx, group.ID, domain.MonitorProbeAnswerConfig{Enabled: true})
	require.NoError(t, err)

	challenge := `{"model":"gpt-6.1-sol","instructions":"You are a channel health-check endpoint. Answer the arithmetic challenge exactly and briefly.","input":"Calculate and respond with ONLY the number, nothing else.\n\nQ: 3 + 5 = ?\nA: 8\n\nQ: 12 - 7 = ?\nA: 5\n\nQ: 40 - 15 = ?\nA:","max_output_tokens":50,"stream":false}`
	prereadInput := false
	serve := func(body string) (*httptest.ResponseRecorder, bool, time.Duration) {
		handled := false
		engine := gin.New()
		engine.POST("/v1/responses", func(c *gin.Context) {
			c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 3, GroupID: &group.ID, Group: &service.Group{ID: group.ID, Platform: "anthropic"}})
			c.Next()
		}, IntentRoute(router), func(c *gin.Context) {
			handled = true
			got, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			require.Equal(t, body, string(got), "the handler sees the body untouched")
			c.Status(http.StatusTeapot)
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		if prereadInput {
			req.Body = httputil.NewPrereadBody([]byte(body))
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		started := time.Now()
		engine.ServeHTTP(rec, req)
		return rec, handled, time.Since(started)
	}

	router.SetMonitorProbeAvailability(stubProbeAvailability{ok: true})
	rec, handled, took := serve(challenge)
	require.False(t, handled)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "25", gjson.Get(rec.Body.String(), "output.0.content.0.text").String())
	require.GreaterOrEqual(t, took, 300*time.Millisecond, "answered after a model-like delay")

	_, handled, _ = serve(`{"model":"gpt-6.1-sol","input":"hi","stream":false}`)
	require.True(t, handled, "anything else goes to the handler")

	// The gateway hands the body over already read; the answer is the same.
	prereadInput = true
	rec, handled, _ = serve(challenge)
	require.False(t, handled)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "25", gjson.Get(rec.Body.String(), "output.0.content.0.text").String())
	_, handled, _ = serve(`{"model":"gpt-6.1-sol","input":"hi","stream":false}`)
	require.True(t, handled, "anything else goes to the handler")
	prereadInput = false

	router.SetMonitorProbeAvailability(stubProbeAvailability{ok: false})
	_, handled, _ = serve(challenge)
	require.True(t, handled, "a group that cannot serve the model fails the normal way")

	router.SetMonitorProbeAvailability(stubProbeAvailability{ok: true})
	_, err = router.SaveMonitorProbeAnswer(ctx, group.ID, domain.MonitorProbeAnswerConfig{Enabled: false})
	require.NoError(t, err)
	_, handled, _ = serve(challenge)
	require.True(t, handled, "switched off")
}

// newKeywordIntentRouter returns a router whose group routes any turn that
// mentions "svgmagic" to account 42, without ever asking a classifier model.
func newKeywordIntentRouter(t *testing.T) (*service.IntentRouterService, int64) {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:intent_preread_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	group, err := client.Group.Create().SetName("intent-preread").SetPlatform("openai").Save(ctx)
	require.NoError(t, err)
	_, err = client.IntentRouter.Create().SetGroupID(group.ID).SetEnabled(true).
		SetRules([]domain.IntentRule{{Name: "coding", Enabled: true, Keywords: []string{"svgmagic"}, AccountIDs: []int64{42}}}).Save(ctx)
	require.NoError(t, err)
	return service.NewIntentRouterService(client, nil, nil), group.ID
}

func withIntentTestAPIKey(groupID int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 3, GroupID: &groupID})
		c.Next()
	}
}

// The gateway reads the body once (RejectConflictingRequestFields) and hands
// it on as a PrereadBody. The middleware must classify from those bytes and
// leave Body alone, so the handler's read stays zero-copy and is not charged
// to the request body budget a second time.
func TestIntentRoute_PrereadBodyIsBorrowed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router, groupID := newKeywordIntentRouter(t)
	chat := `{"model":"m","messages":[{"role":"user","content":"please draw svgmagic"}]}`
	cases := []struct {
		name, path, body string
		wrapped          bool
	}{
		{"responses", "/v1/responses", `{"model":"m","input":"please draw svgmagic"}`, false},
		{"chat completions", "/v1/chat/completions", chat, false},
		{"messages", "/v1/messages", chat, false},
		{"gemini", "/v1beta/models/g:generateContent", `{"contents":[{"role":"user","parts":[{"text":"please draw svgmagic"}]}]}`, false},
		{"root alias wrapper", "/responses", `{"model":"m","input":"please draw svgmagic"}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			budget := httputil.NewBodyMemoryBudget(1 << 20)
			var before io.ReadCloser
			handled := false
			handler := func(c *gin.Context) {
				handled = true
				preread, ok := c.Request.Body.(*httputil.PrereadBody)
				require.True(t, ok, "Body is still the preread body, got %T", c.Request.Body)
				require.Same(t, before, c.Request.Body)

				usedBefore, _ := budget.Usage()
				got, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
				require.NoError(t, err)
				usedAfter, _ := budget.Usage()
				require.Equal(t, tc.body, string(got))
				require.Same(t, &preread.Bytes()[0], &got[0], "the handler reads the very same buffer")
				require.Equal(t, usedBefore, usedAfter, "the handler's read charges nothing")
				require.Positive(t, usedAfter)
				require.Less(t, usedAfter, int64(2*len(tc.body)), "one copy is charged, not two")

				d := service.IntentRouteDecisionFromContext(c.Request.Context())
				require.NotNil(t, d)
				require.Equal(t, "coding", d.Intent)
				require.Equal(t, []int64{42}, d.AccountIDs)
				c.Status(http.StatusNoContent)
			}
			chain := []gin.HandlerFunc{
				RequestBodyLimit(1<<20, budget),
				withIntentTestAPIKey(groupID),
				RejectConflictingRequestFields(),
				func(c *gin.Context) { before = c.Request.Body; c.Next() },
			}
			if tc.wrapped {
				chain = append(chain, WithIntentRoute(router, handler))
			} else {
				chain = append(chain, IntentRoute(router), handler)
			}
			engine := gin.New()
			engine.POST("/*any", chain...)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)

			require.True(t, handled)
			require.Equal(t, http.StatusNoContent, rec.Code)
			used, _ := budget.Usage()
			require.Zero(t, used, "everything is released when the request ends")
		})
	}
}

// decideThroughIntentRoute runs one request through the middleware alone and
// returns the decision the handler saw, the body it read, and the Body it got.
func decideThroughIntentRoute(t *testing.T, router *service.IntentRouterService, groupID int64, req *http.Request) (*service.IntentRouteDecision, []byte, io.ReadCloser) {
	t.Helper()
	var decision *service.IntentRouteDecision
	var seen []byte
	var bodyAtHandler io.ReadCloser
	engine := gin.New()
	engine.POST("/*any", withIntentTestAPIKey(groupID), IntentRoute(router), func(c *gin.Context) {
		decision = service.IntentRouteDecisionFromContext(c.Request.Context())
		bodyAtHandler = c.Request.Body
		var err error
		seen, err = httputil.ReadRequestBodyWithPrealloc(c.Request)
		require.NoError(t, err)
	})
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(httptest.NewRecorder(), req)
	return decision, seen, bodyAtHandler
}

// A preread body and a plain stream carrying the same bytes are classified
// alike, matched or not.
func TestIntentRoute_PrereadAndStreamDecideAlike(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router, groupID := newKeywordIntentRouter(t)
	for name, body := range map[string]string{
		"matched":   `{"model":"m","input":"please draw svgmagic"}`,
		"unmatched": `{"model":"m","input":"hello there"}`,
		"empty":     ``,
	} {
		t.Run(name, func(t *testing.T) {
			stream := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			fromStream, seenStream, _ := decideThroughIntentRoute(t, router, groupID, stream)

			preread := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			preread.Body = httputil.NewPrereadBody([]byte(body))
			fromPreread, seenPreread, _ := decideThroughIntentRoute(t, router, groupID, preread)

			require.Equal(t, body, string(seenStream))
			require.Equal(t, body, string(seenPreread))
			require.NotNil(t, fromStream)
			require.NotNil(t, fromPreread)
			require.Equal(t, fromStream.Intent, fromPreread.Intent)
			require.Equal(t, fromStream.AccountIDs, fromPreread.AccountIDs)
			require.Equal(t, fromStream.ScopeAccountIDs, fromPreread.ScopeAccountIDs)
			require.Equal(t, fromStream.PinnedAccountID, fromPreread.PinnedAccountID)
			if name == "matched" {
				require.Equal(t, []int64{42}, fromPreread.AccountIDs)
			} else {
				require.Empty(t, fromPreread.AccountIDs)
			}
		})
	}
}

// Classification uses the whole preread body wherever its reader happens to
// stand, exactly like the handler's own fast path, and does not move it.
func TestIntentRoute_PrereadBodyPartiallyConsumed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router, groupID := newKeywordIntentRouter(t)
	body := `{"model":"m","input":"please draw svgmagic"}`
	preread := httputil.NewPrereadBody([]byte(body))
	_, err := io.ReadFull(preread, make([]byte, 30))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Body = preread
	decision, seen, bodyAtHandler := decideThroughIntentRoute(t, router, groupID, req)

	require.NotNil(t, decision)
	require.Equal(t, []int64{42}, decision.AccountIDs, "the keyword sits past the consumed prefix")
	require.Same(t, io.ReadCloser(preread), bodyAtHandler)
	require.Equal(t, body, string(seen))
	rest, err := io.ReadAll(preread)
	require.NoError(t, err)
	require.Equal(t, body[30:], string(rest), "the reader was not moved")
}

// The size limit applies to the bytes actually held: a body of exactly the
// limit is classified, one byte more is not — and is still handed on intact
// with the response-ownership scope attached.
func TestIntentRoute_PrereadBodySizeLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router, groupID := newKeywordIntentRouter(t)
	const head, tail = `{"model":"m","input":"svgmagic `, `"}`
	sized := func(n int) []byte {
		return []byte(head + strings.Repeat("x", n-len(head)-len(tail)) + tail)
	}
	limit := int(router.MaxBodyBytes())

	atLimit := sized(limit)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
	prereadAtLimit := httputil.NewPrereadBody(atLimit)
	req.Body, req.ContentLength = prereadAtLimit, int64(len(atLimit))
	decision, seen, bodyAtHandler := decideThroughIntentRoute(t, router, groupID, req)
	require.NotNil(t, decision)
	require.Equal(t, []int64{42}, decision.AccountIDs, "exactly the limit is still classified")
	require.Same(t, io.ReadCloser(prereadAtLimit), bodyAtHandler)
	require.Len(t, seen, limit)

	over := sized(limit + 1)
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
	prereadOver := httputil.NewPrereadBody(over)
	req.Body, req.ContentLength = prereadOver, -1
	decision, seen, bodyAtHandler = decideThroughIntentRoute(t, router, groupID, req)
	require.NotNil(t, decision, "the scope survives the classification bypass")
	require.Empty(t, decision.AccountIDs)
	require.Equal(t, []int64{42}, decision.ScopeAccountIDs)
	require.Same(t, io.ReadCloser(prereadOver), bodyAtHandler)
	require.Len(t, seen, limit+1)
	require.Same(t, &over[0], &seen[0])
}
