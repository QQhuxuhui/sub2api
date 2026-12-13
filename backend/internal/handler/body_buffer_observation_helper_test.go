//go:build unit

package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyobs"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// bodyBufferGoneWriter 模拟客户端已断开：正文写入一律失败，并像入口层的包装写入器
// 那样把写失败通知观测对象。
type bodyBufferGoneWriter struct {
	gin.ResponseWriter
	req    *bodyobs.Request
	failed int
}

func (w *bodyBufferGoneWriter) Write([]byte) (int, error) {
	w.failed++
	w.req.NoteClientWriteFailed()
	return 0, io.ErrClosedPipe
}

func (w *bodyBufferGoneWriter) WriteString(string) (int, error) {
	w.failed++
	w.req.NoteClientWriteFailed()
	return 0, io.ErrClosedPipe
}

func pkghttputilErrBudget() error { return pkghttputil.ErrRequestBodyMemoryBudget }

// newBodyBufferImagesContext 与 serveOpenAIImagesSizeRoutingRequest 构造相同的请求，
// 但不立即调用 handler，便于先挂上观测对象。
func newBodyBufferImagesContext(groupID int64, body string) (*httptest.ResponseRecorder, *gin.Context) {
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID:      99,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, AllowImageGeneration: true},
		User:    &service.User{ID: 100},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 0})
	return rec, c
}
