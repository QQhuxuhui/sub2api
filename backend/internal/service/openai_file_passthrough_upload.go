package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 文件透传：上传与删除（见 openai_file_passthrough.go 顶部说明）。

var errOpenAIFilePassthroughTooLarge = errors.New("openai file passthrough: upload too large")

// openAIFilePassthroughLimitReader 计数并在超过上限时返回哨兵错误，由调用方映射为 413。
// 计数用原子量：上游提前响应时，Transport 写请求体的 goroutine 可能仍在 Read。
type openAIFilePassthroughLimitReader struct {
	r       io.Reader
	n       atomic.Int64
	limit   int64
	readErr atomic.Pointer[error] // 读客户端体时遇到的首个非 EOF 错误（Transport 不一定往外透传）
	eof     atomic.Bool           // 已读到客户端体的正常结尾
}

// complete 报告客户端上传体是否已完整读完：读到正常 EOF，或已读满声明长度，且没有读取错误。
func (l *openAIFilePassthroughLimitReader) complete(contentLength int64) bool {
	if l.firstErr() != nil {
		return false
	}
	return l.eof.Load() || (contentLength > 0 && l.n.Load() >= contentLength)
}

func (l *openAIFilePassthroughLimitReader) recordErr(err error) error {
	if err != nil && !errors.Is(err, io.EOF) {
		l.readErr.CompareAndSwap(nil, &err)
	}
	return err
}

func (l *openAIFilePassthroughLimitReader) firstErr() error {
	if p := l.readErr.Load(); p != nil {
		return *p
	}
	return nil
}

// Read 每次最多读剩余额度加 1 个探测字节；越界时只交出额度内的字节并报超限，
// 超出上限的字节不会写给上游。
func (l *openAIFilePassthroughLimitReader) Read(p []byte) (int, error) {
	remaining := l.limit - l.n.Load()
	if remaining < 0 {
		return 0, l.recordErr(errOpenAIFilePassthroughTooLarge)
	}
	if int64(len(p)) > remaining+1 {
		p = p[:remaining+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > remaining {
		l.n.Add(remaining)
		return int(remaining), l.recordErr(errOpenAIFilePassthroughTooLarge)
	}
	l.n.Add(int64(n))
	if errors.Is(err, io.EOF) {
		l.eof.Store(true)
	}
	return n, l.recordErr(err)
}

func openAIFilePassthroughErrorBody(errType, message string) []byte {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"type": errType, "message": message}})
	return body
}

func openAIFilePassthroughUnavailable(status int) (int, []byte, bool) {
	errType := "service_unavailable"
	if status == http.StatusTooManyRequests {
		errType = "rate_limit_error"
	}
	return status, openAIFilePassthroughErrorBody(errType, openAIFilePassthroughUnavailableMessage), true
}

func openAIFilePassthroughProxyURL(account *Account) string {
	if account != nil && account.ProxyID != nil && account.Proxy != nil {
		return account.Proxy.URL()
	}
	return ""
}

// recheckOpenAIFileUploadAccount 在发出上传前复核最终账号：调度结果可能已被 hydrate 成缓存
// 账号，再对它和数据库最新记录各跑一遍文件过滤与模型无关准入。返回用于归属记录的指纹。
func (s *OpenAIGatewayService) recheckOpenAIFileUploadAccount(ctx context.Context, filter *openAIFileAccountFilter, selected *Account, capability OpenAIEndpointCapability) (string, bool) {
	if reason := filter.reject(selected); reason != "" {
		return "", false
	}
	fresh, err := s.accountRepo.GetByID(ctx, selected.ID)
	if err != nil || fresh == nil || !fresh.IsActive() || !fresh.IsSchedulable() {
		return "", false
	}
	if reason := filter.reject(fresh); reason != "" {
		return "", false
	}
	selectedTarget, err := s.openAIFilePassthroughTargetFor(selected)
	if err != nil {
		return "", false
	}
	freshTarget, err := s.openAIFilePassthroughTargetFor(fresh)
	if err != nil || freshTarget.fp != selectedTarget.fp {
		return "", false
	}
	quotaCtx := s.withOpenAIQuotaAutoPauseContext(ctx)
	for _, acc := range []*Account{selected, fresh} {
		if reason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(quotaCtx, acc, PlatformOpenAI, "", false, capability); reason != "" {
			return "", false
		}
	}
	return freshTarget.fp, true
}

// UploadOpenAIFilePassthrough 把下游 /v1/files 上传转发给组内打标记的账号。
// handled=false 表示本组未启用透传，调用方走原逻辑。
func (s *OpenAIGatewayService) UploadOpenAIFilePassthrough(ctx context.Context, apiKey *APIKey, capability OpenAIEndpointCapability, body io.Reader, contentType string, contentLength int64, userAgent string) (int, []byte, bool) {
	if s == nil || apiKey == nil {
		return 0, nil, false
	}
	enabled, err := s.OpenAIFilesPassthroughEnabledForAPIKey(ctx, apiKey)
	if err != nil {
		slog.Warn("openai_file_passthrough.group_lookup_failed", "api_key_id", apiKey.ID, "error", err)
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if !enabled {
		return 0, nil, false
	}
	if contentLength > openAIFilePassthroughMaxUploadBytes {
		return http.StatusRequestEntityTooLarge, openAIFilePassthroughErrorBody("invalid_request_error", "File too large"), true
	}

	filter := &openAIFileAccountFilter{mode: openAIFileFilterUpload, groupID: apiKey.GroupID, svc: s}
	selectCtx := withOpenAIFileAccountFilter(ctx, filter)
	selection, _, err := s.SelectAccountWithSchedulerForCapability(selectCtx, apiKey.GroupID, "", "", "", nil, OpenAIUpstreamTransportAny, capability, false, false, true, PlatformOpenAI)
	if err != nil || selection == nil || selection.Account == nil {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if !selection.Acquired {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return openAIFilePassthroughUnavailable(http.StatusTooManyRequests)
	}
	if selection.ReleaseFunc != nil {
		defer selection.ReleaseFunc()
	}
	account := selection.Account
	fp, ok := s.recheckOpenAIFileUploadAccount(ctx, filter, account, capability)
	if !ok {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	target, err := s.openAIFilePassthroughTargetFor(account)
	if err != nil {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}

	start := time.Now()
	uploadCtx, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(ctx), openAIFilePassthroughUploadTimeout)
	defer cancel()
	reader := &openAIFilePassthroughLimitReader{r: body, limit: openAIFilePassthroughMaxUploadBytes}
	req, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, target.filesURL, reader)
	if err != nil {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if contentLength > 0 {
		req.ContentLength = contentLength
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+target.apiKey)
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := s.httpUpstream.Do(req, openAIFilePassthroughProxyURL(account), account.ID, account.Concurrency)
	logFields := []any{"account_id", account.ID, "api_key_id", apiKey.ID, "bytes", reader.n.Load(), "elapsed_ms", time.Since(start).Milliseconds()}
	if err != nil {
		if bodyErr := reader.firstErr(); bodyErr != nil {
			err = bodyErr
		}
		if openaivideo.IsUploadTimeout(err) {
			slog.Info("openai_file_passthrough.upload_timeout", logFields...)
			return http.StatusRequestTimeout, openAIFilePassthroughErrorBody("invalid_request_error", "Upload timed out"), true
		}
		if isOpenAIFilePassthroughTooLarge(err) {
			slog.Info("openai_file_passthrough.upload_too_large", logFields...)
			return http.StatusRequestEntityTooLarge, openAIFilePassthroughErrorBody("invalid_request_error", "File too large"), true
		}
		slog.Warn("openai_file_passthrough.upload_failed", append(logFields, "error", openAIFilePassthroughLogErr(err))...)
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	slog.Info("openai_file_passthrough.upload", append(logFields, "status", resp.StatusCode)...)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
			return resp.StatusCode, openAIFilePassthroughErrorBody("invalid_request_error", "Invalid file upload"), true
		}
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
	}
	if !reader.complete(contentLength) {
		// 上游在上传体还没传完时就回了成功：不登记，补偿删除。
		slog.Warn("openai_file_passthrough.upload_incomplete", logFields...)
		if id := gjson.GetBytes(respBody, "id"); id.Type == gjson.String && validOpenAIUpstreamFileID(id.Str) {
			s.deleteOpenAIUpstreamFile(ctx, account, target, id.Str)
		}
		if isOpenAIFilePassthroughTooLarge(reader.firstErr()) {
			return http.StatusRequestEntityTooLarge, openAIFilePassthroughErrorBody("invalid_request_error", "File too large"), true
		}
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
	}
	upstreamID := gjson.GetBytes(respBody, "id")
	if readErr != nil || !gjson.ValidBytes(respBody) || upstreamID.Type != gjson.String || !validOpenAIUpstreamFileID(upstreamID.Str) {
		slog.Warn("openai_file_passthrough.upload_bad_response", logFields...)
		if upstreamID.Type == gjson.String && validOpenAIUpstreamFileID(upstreamID.Str) {
			s.deleteOpenAIUpstreamFile(ctx, account, target, upstreamID.Str)
		}
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
	}

	now := time.Now()
	deadline := now.Add(openAIFilePassthroughDefaultTTL)
	if exp := gjson.GetBytes(respBody, "expires_at"); exp.Type == gjson.Number {
		expAt := time.Unix(exp.Int(), 0)
		if !expAt.After(now) {
			s.deleteOpenAIUpstreamFile(ctx, account, target, upstreamID.Str)
			return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
		}
		deadline = expAt
		if limit := now.Add(openAIFilePassthroughMaxTTL); deadline.After(limit) {
			deadline = limit
		}
	}
	ourID, err := NewOpenAIFilePassthroughID()
	if err != nil {
		s.deleteOpenAIUpstreamFile(ctx, account, target, upstreamID.Str)
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	var groupID int64
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	rec := OpenAIFilePassthroughRecord{AccountID: account.ID, UpstreamFileID: upstreamID.Str, GroupID: groupID, ExpiresAt: deadline.Unix(), UpstreamFP: fp}
	if err := s.openAIFilePassthroughStore().Put(ctx, apiKey.ID, ourID, rec, time.Until(deadline)); err != nil {
		slog.Warn("openai_file_passthrough.record_put_failed", append(logFields, "error", err)...)
		s.deleteOpenAIUpstreamFile(ctx, account, target, upstreamID.Str)
		if errors.Is(err, ErrOpenAIFilePassthroughExpired) {
			return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
		}
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	out, err := sjson.SetBytes(respBody, "id", ourID)
	if err == nil {
		out, err = sjson.SetBytes(out, "expires_at", deadline.Unix())
	}
	if err != nil {
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File upload failed"), true
	}
	return http.StatusOK, out, true
}

// deleteOpenAIUpstreamFile 尽力删除上游文件（补偿用），返回上游状态码；网络错误返回 0。
func (s *OpenAIGatewayService) deleteOpenAIUpstreamFile(ctx context.Context, account *Account, target openAIFilePassthroughTarget, upstreamID string) int {
	// 禁止跟随重定向：302 会把 DELETE 改成 GET，误把登录页/404 页当成删除结果。
	delCtx, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(context.WithoutCancel(ctx)), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, target.fileURL(upstreamID), nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+target.apiKey)
	resp, err := s.httpUpstream.Do(req, openAIFilePassthroughProxyURL(account), account.ID, account.Concurrency)
	if err != nil {
		slog.Warn("openai_file_passthrough.delete_failed", "account_id", account.ID, "error", openAIFilePassthroughLogErr(err))
		return 0
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return resp.StatusCode
}

// DeleteOpenAIFilePassthrough 按归属删除本站文件号。handled=false 表示不是本站文件号，走原逻辑。
func (s *OpenAIGatewayService) DeleteOpenAIFilePassthrough(ctx context.Context, apiKey *APIKey, fileID string) (int, []byte, bool) {
	if s == nil || apiKey == nil || !IsOpenAIFilePassthroughID(fileID) {
		return 0, nil, false
	}
	notFound := func() (int, []byte, bool) {
		return http.StatusNotFound, openAIFilePassthroughErrorBody("invalid_request_error", "No such File object: "+fileID), true
	}
	store := s.openAIFilePassthroughStore()
	rec, err := store.Get(ctx, apiKey.ID, fileID)
	if err != nil {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if rec == nil {
		return notFound()
	}
	var groupID int64
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	if rec.GroupID != groupID {
		return notFound()
	}
	deleted := func() (int, []byte, bool) {
		if err := store.Delete(ctx, apiKey.ID, fileID); err != nil {
			return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
		}
		body, _ := json.Marshal(map[string]any{"id": fileID, "object": "file", "deleted": true})
		return http.StatusOK, body, true
	}
	account, err := s.accountRepo.GetByID(ctx, rec.AccountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			slog.Warn("openai_file_passthrough.delete_orphaned", "account_id", rec.AccountID, "reason", "account_deleted")
			return deleted()
		}
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if !account.IsActive() || !account.OpenAIFilesPassthroughEnabled() {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	target, err := s.openAIFilePassthroughTargetFor(account)
	if err != nil {
		return openAIFilePassthroughUnavailable(http.StatusServiceUnavailable)
	}
	if target.fp != rec.UpstreamFP {
		slog.Warn("openai_file_passthrough.delete_orphaned", "account_id", rec.AccountID, "reason", "credential_changed")
		return deleted()
	}
	switch status := s.deleteOpenAIUpstreamFile(ctx, account, target, rec.UpstreamFileID); {
	case status >= 200 && status <= 299, status == http.StatusNotFound:
		return deleted()
	default:
		return http.StatusBadGateway, openAIFilePassthroughErrorBody("upstream_error", "File deletion failed"), true
	}
}

// isOpenAIFilePassthroughTooLarge 本层上限与网关 RequestBodyLimit（*http.MaxBytesError）都算 413。
func isOpenAIFilePassthroughTooLarge(err error) bool {
	if err == nil {
		return false
	}
	var mbe *http.MaxBytesError
	return errors.Is(err, errOpenAIFilePassthroughTooLarge) || errors.As(err, &mbe)
}

// openAIFilePassthroughLogErr 去掉 *url.Error 里的请求 URL（base_url 的 query 可能带凭据），只留操作与底层错误。
func openAIFilePassthroughLogErr(err error) string {
	if err == nil {
		return ""
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Op + ": " + openAIFilePassthroughLogErr(uerr.Err)
	}
	return err.Error()
}
