//go:build unit

package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	extLoginTestSecret    = "0123456789abcdef0123456789abcdef"
	extLoginTestReturnURL = "https://monitor.example.com/sso"
	extLoginTicketPath    = "/api/v1/user/external-login/ticket"
)

var extLoginTestNonce = strings.Repeat("n", 43)

type extLoginUserReaderStub struct {
	user  *service.User
	err   error
	calls int
}

func (s *extLoginUserReaderStub) GetByID(_ context.Context, id int64) (*service.User, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if s.user == nil || s.user.ID != id {
		return nil, service.ErrUserNotFound
	}
	clone := *s.user
	return &clone, nil
}

func extLoginEnabledConfig() *config.Config {
	return &config.Config{ExternalLogin: config.ExternalLoginConfig{Secret: extLoginTestSecret, ReturnURL: extLoginTestReturnURL}}
}

func extLoginActiveUser(role, userType string) *service.User {
	return &service.User{
		ID: 7, Email: " A@x.com ", PasswordHash: "hash", Role: role, UserType: userType,
		Status: service.StatusActive, TokenVersion: 11, TokenVersionResolved: true,
	}
}

type extLoginAuthCtx struct {
	subject bool
	tv      *int64
}

func newExtLoginRouter(h *ExternalLoginHandler, auth extLoginAuthCtx, extra ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if auth.subject {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 7})
		}
		if auth.tv != nil {
			c.Set(string(middleware2.ContextKeyAuthTokenVersion), *auth.tv)
		}
		c.Next()
	})
	for _, mw := range extra {
		r.Use(mw)
	}
	r.POST(extLoginTicketPath, h.IssueTicket)
	return r
}

func postExtLogin(r http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, extLoginTicketPath, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer access-token-canary")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

type extLoginEnvelope struct {
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Data    struct {
		RedirectURL string `json:"redirect_url"`
	} `json:"data"`
}

func decodeExtLogin(t *testing.T, w *httptest.ResponseRecorder) extLoginEnvelope {
	t.Helper()
	var env extLoginEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env), w.Body.String())
	return env
}

func validNonceBody() string { return `{"nonce":"` + extLoginTestNonce + `"}` }

func tvPtr(v int64) *int64 { return &v }

func TestExternalLoginTicketDisabledReturns404WithReason(t *testing.T) {
	for _, cfg := range []*config.Config{nil, {}, {ExternalLogin: config.ExternalLoginConfig{ReturnURL: extLoginTestReturnURL}}} {
		reader := &extLoginUserReaderStub{user: extLoginActiveUser(service.RoleUser, service.UserTypeNormal)}
		r := newExtLoginRouter(newExternalLoginHandler(cfg, reader), extLoginAuthCtx{subject: true, tv: tvPtr(11)})
		w := postExtLogin(r, validNonceBody())
		require.Equal(t, http.StatusNotFound, w.Code)
		env := decodeExtLogin(t, w)
		require.Equal(t, 404, env.Code)
		require.Equal(t, "EXTERNAL_LOGIN_DISABLED", env.Reason)
		require.Zero(t, reader.calls)
	}
}

func TestExternalLoginTicketRejectsBadRequests(t *testing.T) {
	for name, body := range map[string]string{
		"extra uid":        `{"nonce":"` + extLoginTestNonce + `","uid":1}`,
		"extra aud":        `{"nonce":"` + extLoginTestNonce + `","aud":"x"}`,
		"extra return_url": `{"nonce":"` + extLoginTestNonce + `","return_url":"https://evil.example/sso"}`,
		"missing nonce":    `{}`,
		"short nonce":      `{"nonce":"` + extLoginTestNonce[:42] + `"}`,
		"long nonce":       `{"nonce":"` + extLoginTestNonce + `a"}`,
		"plus nonce":       `{"nonce":"` + extLoginTestNonce[:42] + `+"}`,
		"slash nonce":      `{"nonce":"` + extLoginTestNonce[:42] + `/"}`,
		"padding nonce":    `{"nonce":"` + extLoginTestNonce[:42] + `="}`,
		"not json":         `nonce=abc`,
		"trailing data":    validNonceBody() + `{}`,
		"oversized":        `{"nonce":"` + strings.Repeat("a", 2048) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			reader := &extLoginUserReaderStub{user: extLoginActiveUser(service.RoleUser, service.UserTypeNormal)}
			r := newExtLoginRouter(newExternalLoginHandler(extLoginEnabledConfig(), reader), extLoginAuthCtx{subject: true, tv: tvPtr(11)})
			w := postExtLogin(r, body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Zero(t, reader.calls)
			require.NotContains(t, w.Body.String(), "#ticket=")
		})
	}
}

func TestExternalLoginTicketRequiresJWTSessionContext(t *testing.T) {
	for name, auth := range map[string]extLoginAuthCtx{
		"no token version (api key / admin key path)": {subject: true},
		"no subject": {tv: tvPtr(11)},
	} {
		t.Run(name, func(t *testing.T) {
			reader := &extLoginUserReaderStub{user: extLoginActiveUser(service.RoleUser, service.UserTypeNormal)}
			r := newExtLoginRouter(newExternalLoginHandler(extLoginEnabledConfig(), reader), auth)
			w := postExtLogin(r, validNonceBody())
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Zero(t, reader.calls)
		})
	}
}

func TestExternalLoginTicketRevokedSessions(t *testing.T) {
	inactive := extLoginActiveUser(service.RoleUser, service.UserTypeEnterprise)
	inactive.Status = service.StatusDisabled
	for name, tc := range map[string]struct {
		reader *extLoginUserReaderStub
		tv     int64
	}{
		"token version mismatch": {&extLoginUserReaderStub{user: extLoginActiveUser(service.RoleUser, service.UserTypeEnterprise)}, 10},
		"inactive user":          {&extLoginUserReaderStub{user: inactive}, 11},
		"user not found":         {&extLoginUserReaderStub{err: service.ErrUserNotFound}, 11},
	} {
		t.Run(name, func(t *testing.T) {
			r := newExtLoginRouter(newExternalLoginHandler(extLoginEnabledConfig(), tc.reader), extLoginAuthCtx{subject: true, tv: tvPtr(tc.tv)})
			w := postExtLogin(r, validNonceBody())
			require.Equal(t, http.StatusUnauthorized, w.Code)
			env := decodeExtLogin(t, w)
			require.Equal(t, "TOKEN_REVOKED", env.Reason)
			require.NotContains(t, w.Body.String(), "#ticket=")
		})
	}
}

func TestExternalLoginTicketLoadErrorReturns500(t *testing.T) {
	reader := &extLoginUserReaderStub{err: errors.New("db down")}
	r := newExtLoginRouter(newExternalLoginHandler(extLoginEnabledConfig(), reader), extLoginAuthCtx{subject: true, tv: tvPtr(11)})
	w := postExtLogin(r, validNonceBody())
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, 1, reader.calls)
	require.NotContains(t, w.Body.String(), "#ticket=")
}

func TestExternalLoginTicketSuccessForAllUserKinds(t *testing.T) {
	for _, tc := range []struct{ role, userType string }{
		{service.RoleUser, service.UserTypeNormal},
		{service.RoleUser, service.UserTypeEnterprise},
		{service.RoleAdmin, service.UserTypeNormal},
		{service.RoleAdmin, service.UserTypeEnterprise},
	} {
		t.Run(tc.role+"/"+tc.userType, func(t *testing.T) {
			reader := &extLoginUserReaderStub{user: extLoginActiveUser(tc.role, tc.userType)}
			h := newExternalLoginHandler(extLoginEnabledConfig(), reader)
			h.now = func() time.Time { return time.Unix(1800000000, 0) }
			r := newExtLoginRouter(h, extLoginAuthCtx{subject: true, tv: tvPtr(11)})
			w := postExtLogin(r, validNonceBody())
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.Equal(t, 1, reader.calls)

			env := decodeExtLogin(t, w)
			prefix := extLoginTestReturnURL + "#ticket="
			require.True(t, strings.HasPrefix(env.Data.RedirectURL, prefix), env.Data.RedirectURL)
			require.NotContains(t, env.Data.RedirectURL, "access-token-canary")
			require.NotContains(t, env.Data.RedirectURL, "?")

			ticket := strings.TrimPrefix(env.Data.RedirectURL, prefix)
			head, sig, ok := strings.Cut(ticket, ".")
			require.True(t, ok)
			mac := hmac.New(sha256.New, []byte(extLoginTestSecret))
			mac.Write([]byte(head))
			require.Equal(t, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), sig)

			payload, err := base64.RawURLEncoding.DecodeString(head)
			require.NoError(t, err)
			var got service.ExternalLoginTicket
			require.NoError(t, json.Unmarshal(payload, &got))
			require.Equal(t, service.ExternalLoginTicket{
				V: 1, Aud: "tom-monitor", UID: 7, Iat: 1800000000, Exp: 1800000060,
				Nonce: extLoginTestNonce, FP: service.ExternalLoginFingerprint(" A@x.com ", "hash"),
			}, got)
		})
	}
}

type extLoginAuditCapture struct {
	mu   sync.Mutex
	logs []*service.AuditLog
}

func (r *extLoginAuditCapture) BatchInsert(_ context.Context, logs []*service.AuditLog) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, logs...)
	return int64(len(logs)), nil
}
func (r *extLoginAuditCapture) Insert(_ context.Context, log *service.AuditLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, log)
	return nil
}
func (r *extLoginAuditCapture) List(context.Context, *service.AuditLogFilter) (*service.AuditLogList, error) {
	return &service.AuditLogList{}, nil
}
func (r *extLoginAuditCapture) GetByID(context.Context, int64) (*service.AuditLog, error) {
	return nil, service.ErrAuditLogNotFound
}
func (r *extLoginAuditCapture) Count(context.Context) (int64, error) { return 0, nil }
func (r *extLoginAuditCapture) TruncateAll(context.Context) error    { return nil }
func (r *extLoginAuditCapture) DeleteBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

// 经真实审计中间件调用签发接口：成功与 400 的持久化记录都不含 nonce 与票据。
func TestExternalLoginTicketAuditOmitsNonce(t *testing.T) {
	repo := &extLoginAuditCapture{}
	auditService := service.NewAuditLogService(repo, nil)
	auditService.Start()

	reader := &extLoginUserReaderStub{user: extLoginActiveUser(service.RoleUser, service.UserTypeEnterprise)}
	r := newExtLoginRouter(newExternalLoginHandler(extLoginEnabledConfig(), reader), extLoginAuthCtx{subject: true, tv: tvPtr(11)},
		gin.HandlerFunc(middleware2.NewAuditLogMiddleware(auditService)))

	ok := postExtLogin(r, validNonceBody())
	require.Equal(t, http.StatusOK, ok.Code)
	ticket := strings.TrimPrefix(decodeExtLogin(t, ok).Data.RedirectURL, extLoginTestReturnURL+"#ticket=")
	require.NotEmpty(t, ticket)
	bad := postExtLogin(r, `{"nonce":"`+extLoginTestNonce+`","uid":1}`)
	require.Equal(t, http.StatusBadRequest, bad.Code)
	auditService.Stop()

	repo.mu.Lock()
	logs := append([]*service.AuditLog(nil), repo.logs...)
	repo.mu.Unlock()
	require.Len(t, logs, 2)
	statuses := map[int]bool{}
	for _, entry := range logs {
		statuses[entry.StatusCode] = true
		raw, err := json.Marshal(entry)
		require.NoError(t, err)
		require.NotContains(t, string(raw), extLoginTestNonce)
		require.NotContains(t, string(raw), ticket)
		require.Equal(t, "<credential-bearing body omitted>", entry.RequestBody)
	}
	require.True(t, statuses[http.StatusOK])
	require.True(t, statuses[http.StatusBadRequest])
}

func TestAuthMeAndProfileExposeUserType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &userHandlerRepoStub{user: &service.User{ID: 31, Email: "me@example.com", Role: service.RoleUser, Status: service.StatusActive, UserType: service.UserTypeEnterprise}}
	h := &AuthHandler{userService: service.NewUserService(repo, nil, nil, nil)}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 31})
	h.GetCurrentUser(c)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, "enterprise", resp.Data["user_type"])
}

func TestRedirectWithFragmentEncodesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/cb", nil)
	nonce := strings.Repeat("a", 43)
	frag := url.Values{}
	frag.Set("access_token", "tok")
	frag.Set("redirect", "/external-login?nonce="+nonce)
	redirectWithFragment(c, "https://tom.example.com/auth/oauth/callback", frag)

	loc := rec.Header().Get("Location")
	parts := strings.SplitN(loc, "#", 2)
	require.Len(t, parts, 2)
	require.Equal(t, "https://tom.example.com/auth/oauth/callback", parts[0])
	require.NotContains(t, parts[1], "%25")
	// The browser hands the raw fragment to the page, which decodes it exactly once.
	parsed, err := url.ParseQuery(parts[1])
	require.NoError(t, err)
	require.Equal(t, "/external-login?nonce="+nonce, parsed.Get("redirect"))
	require.Equal(t, "tok", parsed.Get("access_token"))
}
