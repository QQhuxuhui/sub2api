package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// externalLoginMaxBodyBytes 限制签发请求正文大小（只允许 {"nonce": "..."}）。
const externalLoginMaxBodyBytes = 1024

// ExternalLoginReasonDisabled 是外部登录未启用时的错误 reason，前端据此区分"未启用"与旧后端无路由的普通 404。
const ExternalLoginReasonDisabled = "EXTERNAL_LOGIN_DISABLED"

type externalLoginUserReader interface {
	GetByID(ctx context.Context, id int64) (*service.User, error)
}

// ExternalLoginHandler 签发外部系统登录票据（如 tom-monitor 企业监控 /sso）。
type ExternalLoginHandler struct {
	cfg   *config.Config
	users externalLoginUserReader
	now   func() time.Time
}

// NewExternalLoginHandler 创建外部系统登录票据签发 handler。
func NewExternalLoginHandler(cfg *config.Config, userService *service.UserService) *ExternalLoginHandler {
	return newExternalLoginHandler(cfg, userService)
}

func newExternalLoginHandler(cfg *config.Config, users externalLoginUserReader) *ExternalLoginHandler {
	return &ExternalLoginHandler{cfg: cfg, users: users, now: time.Now}
}

type externalLoginTicketRequest struct {
	Nonce string `json:"nonce"`
}

type externalLoginTicketResponse struct {
	RedirectURL string `json:"redirect_url"`
}

// IssueTicket 为当前 JWT 会话签发一次性外部登录票据。
// POST /api/v1/user/external-login/ticket
func (h *ExternalLoginHandler) IssueTicket(c *gin.Context) {
	if h == nil || h.cfg == nil || !h.cfg.ExternalLoginEnabled() {
		response.ErrorWithDetails(c, http.StatusNotFound, "External login is not enabled", ExternalLoginReasonDisabled, nil)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, externalLoginMaxBodyBytes)
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	var req externalLoginTicketRequest
	if err := dec.Decode(&req); err != nil {
		response.ErrorWithDetails(c, http.StatusBadRequest, "Invalid request body", "INVALID_REQUEST", nil)
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		response.ErrorWithDetails(c, http.StatusBadRequest, "Invalid request body", "INVALID_REQUEST", nil)
		return
	}
	if !service.ValidExternalLoginNonce(req.Nonce) {
		response.ErrorWithDetails(c, http.StatusBadRequest, "Invalid nonce", "INVALID_NONCE", nil)
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.ErrorWithDetails(c, http.StatusUnauthorized, "User not authenticated", "UNAUTHORIZED", nil)
		return
	}
	tokenVersion, ok := middleware2.GetAuthTokenVersionFromContext(c)
	if !ok {
		response.ErrorWithDetails(c, http.StatusUnauthorized, "A login session is required", "UNAUTHORIZED", nil)
		return
	}

	// 一次读取：活跃状态、TokenVersion 复核与指纹都取自同一份记录。
	user, err := h.users.GetByID(c.Request.Context(), subject.UserID)
	if err != nil {
		if errors.Is(err, service.ErrUserNotFound) {
			h.logResult(subject.UserID, "revoked")
			response.ErrorWithDetails(c, http.StatusUnauthorized, "Token has been revoked", "TOKEN_REVOKED", nil)
			return
		}
		h.logResult(subject.UserID, "load_failed")
		response.ErrorWithDetails(c, http.StatusInternalServerError, "Failed to load user", "INTERNAL_ERROR", nil)
		return
	}
	if user == nil || !user.IsActive() || user.TokenVersion != tokenVersion {
		h.logResult(subject.UserID, "revoked")
		response.ErrorWithDetails(c, http.StatusUnauthorized, "Token has been revoked", "TOKEN_REVOKED", nil)
		return
	}

	now := h.now().Unix()
	ticket := service.SignExternalLoginTicket([]byte(h.cfg.ExternalLogin.Secret), service.ExternalLoginTicket{
		V:     service.ExternalLoginTicketVersion,
		Aud:   service.ExternalLoginAudience,
		UID:   user.ID,
		Iat:   now,
		Exp:   now + service.ExternalLoginTicketTTLSeconds,
		Nonce: req.Nonce,
		FP:    service.ExternalLoginFingerprint(user.Email, user.PasswordHash),
	})

	h.logResult(user.ID, "issued")
	c.Header("Cache-Control", "no-store")
	response.Success(c, externalLoginTicketResponse{
		RedirectURL: h.cfg.ExternalLogin.ReturnURL + "#ticket=" + ticket,
	})
}

// logResult 只记录 user_id 与结果，不记录票据、nonce 或密钥。
func (h *ExternalLoginHandler) logResult(userID int64, result string) {
	logger.LegacyPrintf("handler.external_login", "external login ticket user_id=%d result=%s", userID, result)
}
