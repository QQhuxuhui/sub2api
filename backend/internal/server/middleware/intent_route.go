package middleware

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// IntentRoute classifies chat-style requests of groups that opted into intent
// routing and attaches the resulting decision to the request context, where
// account selection picks it up. It must run after API key authentication.
//
// It is a pure add-on: for groups without a usable router it costs one map
// lookup, and nothing it does can fail a request — the body is always handed on
// exactly as it arrived, and every classification problem just means the
// request is scheduled normally.
func IntentRoute(router *service.IntentRouterService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if applyIntentRoute(c, router) {
			c.Abort()
			return
		}
		c.Next()
	}
}

// WithIntentRoute is IntentRoute for routes registered with an explicit handler
// chain instead of a route group: it classifies, then runs the handler.
func WithIntentRoute(router *service.IntentRouterService, handler gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if applyIntentRoute(c, router) {
			return
		}
		handler(c)
	}
}

// applyIntentRoute reports whether it answered the request itself (a channel
// monitor challenge), in which case the handler must not run.
func applyIntentRoute(c *gin.Context, router *service.IntentRouterService) bool {
	if router == nil || !isIntentRoutableRequest(c.Request) {
		return false
	}
	apiKey, ok := GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.GroupID == nil {
		return false
	}
	ctx := c.Request.Context()
	// Preserve response ownership even when classification is disabled or
	// skipped for a large body. Scope lookup never consumes the request body.
	if scope := router.ScopeOnly(ctx, *apiKey.GroupID); scope != nil {
		ctx = service.WithIntentRouteDecision(ctx, scope)
		c.Request = c.Request.WithContext(ctx)
	}
	enabled := router.Enabled(ctx, *apiKey.GroupID)
	answerProbes := router.AnswersMonitorProbes(ctx, *apiKey.GroupID)
	if !enabled && !answerProbes {
		return false
	}

	if c.Request.ContentLength > router.MaxBodyBytes() || c.Request.Body == nil {
		return false
	}

	var body []byte
	if preread, ok := c.Request.Body.(*httputil.PrereadBody); ok {
		// The gateway already holds the whole body in memory. Borrow it and
		// leave Body alone: replacing it would hide the preread body from the
		// handler, which would then read — and charge the request body budget
		// for — a second copy of the same bytes.
		body = preread.Bytes()
		if int64(len(body)) > router.MaxBodyBytes() {
			return false
		}
	} else {
		original := c.Request.Body
		read, err := io.ReadAll(io.LimitReader(original, router.MaxBodyBytes()+1))
		// Whatever was read goes back in front of whatever is left, so the
		// handler sees the untouched stream — including its own read errors
		// (such as the body size limit) at the point they would have occurred.
		c.Request.Body = &replayReadCloser{Reader: io.MultiReader(bytes.NewReader(read), original), closer: original}
		if err != nil || int64(len(read)) > router.MaxBodyBytes() {
			return false
		}
		body = read
	}

	clientRequestID, _ := ctx.Value(ctxkey.ClientRequestID).(string)
	in := service.IntentRouteInput{
		GroupID:         *apiKey.GroupID,
		APIKeyID:        apiKey.ID,
		Header:          c.Request.Header,
		Body:            body,
		UserID:          apiKey.UserID,
		ClientRequestID: clientRequestID,
		Endpoint:        c.Request.URL.Path,
	}
	// A channel-monitor challenge in scope is answered by program, before
	// (and instead of) intent routing and account selection.
	if answerProbes {
		platform := ""
		if apiKey.Group != nil {
			platform = apiKey.Group.Platform
		}
		if challenge, ok := router.AnswerMonitorProbe(ctx, in, platform); ok {
			timer := time.NewTimer(router.MonitorAnswerDelay())
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return true // the client left; nothing to send
			case <-timer.C:
			}
			router.RecordMonitorAnswer(in, challenge)
			c.Data(http.StatusOK, "application/json", challenge.Body(time.Now()))
			return true
		}
	}
	if !enabled {
		return false
	}

	decision := router.Decide(ctx, in)
	if decision != nil {
		c.Request = c.Request.WithContext(service.WithIntentRouteDecision(ctx, decision))
	}
	return false
}

type replayReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *replayReadCloser) Close() error { return r.closer.Close() }

// isIntentRoutableRequest limits classification to endpoints that carry a
// conversation. Token counting, images, audio, embeddings, model listings and
// the classifier's own calls are left alone.
func isIntentRoutableRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost || r.Header.Get(service.IntentRouteInternalHeader) != "" {
		return false
	}
	if !strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		return false
	}
	path := strings.TrimRight(r.URL.Path, "/")
	switch {
	case strings.HasSuffix(path, "/messages"),
		strings.HasSuffix(path, "/chat/completions"),
		strings.HasSuffix(path, "/responses"):
		return true
	case strings.HasSuffix(path, ":generateContent"), strings.HasSuffix(path, ":streamGenerateContent"):
		return true
	}
	return false
}
