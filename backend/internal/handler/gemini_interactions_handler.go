package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// Gemini 原生 Interactions API 透传。会话历史存在上游实例里，续接（previous_interaction_id）与查询
// 必须落回创建会话的账号：首轮按普通选号（可换号），之后只认绑定账号，不可用时 503 不换号。

const (
	geminiInteractionsUnavailableMessage = "该会话所在线路暂不可用，请稍后重试或开新会话"
	geminiInteractionsNotFoundMessage    = "Interaction not found"
	geminiInteractionsUnsupportedMessage = "Interactions API is not supported for this API key group"
	geminiInteractionsStoreDownMessage   = "Interaction binding store is temporarily unavailable"
	geminiInteractionsBindFailedMessage  = "Failed to persist interaction binding"
	geminiInteractionsBindPersistTimeout = 5 * time.Second
)

// geminiInteractionsRequest 是 POST 请求体里网关关心的字段。
type geminiInteractionsRequest struct {
	Model                 string
	Stream                bool
	StoreDisabled         bool
	PreviousInteractionID string
}

// parseGeminiInteractionsRequest 解析请求体；返回的 message 非空表示 400。
func parseGeminiInteractionsRequest(body []byte, altSSE bool) (geminiInteractionsRequest, string) {
	var req geminiInteractionsRequest
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return req, "Request body must be a JSON object"
	}
	root := gjson.ParseBytes(body)
	req.Model = strings.TrimSpace(root.Get("model").String())
	if req.Model == "" {
		return req, "model is required"
	}
	if bg := root.Get("background"); bg.Exists() && bg.Bool() {
		return req, "background interactions are not supported"
	}
	if s := root.Get("stream"); s.Exists() {
		req.Stream = s.Bool()
		if !req.Stream && altSSE {
			return req, "stream=false conflicts with alt=sse"
		}
	} else {
		req.Stream = altSSE
	}
	if st := root.Get("store"); st.Exists() && st.Type == gjson.False {
		req.StoreDisabled = true
	}
	if prev := root.Get("previous_interaction_id"); prev.Exists() {
		req.PreviousInteractionID = prev.String()
		if !service.ValidGeminiInteractionID(req.PreviousInteractionID) {
			return req, "previous_interaction_id is invalid"
		}
	}
	return req, ""
}

// geminiInteractionsImageRejected 套用分组「禁止生图」：模型名判定，以及 Interactions 顶层
// response_modalities（转成 generationConfig 形状复用现有判定）与 generation_config 内的输出模态。
func geminiInteractionsImageRejected(c *gin.Context, apiKey *service.APIKey, body []byte, models ...string) bool {
	if geminiImageGenerationRejected(c, apiKey, body, models...) {
		return true
	}
	root := gjson.ParseBytes(body)
	for _, key := range []string{"response_modalities", "responseModalities"} {
		if mods := root.Get(key); mods.Exists() {
			synthetic, err := sjson.SetRawBytes([]byte(`{}`), "generationConfig.responseModalities", []byte(mods.Raw))
			if err == nil && geminiImageGenerationRejected(c, apiKey, synthetic) {
				return true
			}
		}
	}
	return false
}

// geminiInteractionsPreamble 是两个接口共用的前置检查。
func (h *GatewayHandler) geminiInteractionsPreamble(c *gin.Context, component string) (*service.APIKey, middleware.AuthSubject, *zap.Logger, bool) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return nil, middleware.AuthSubject{}, nil, false
	}
	authSubject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		googleError(c, http.StatusInternalServerError, "User context not found")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if apiKey.Group == nil || apiKey.GroupID == nil || apiKey.Group.Platform != service.PlatformGemini {
		googleError(c, http.StatusBadRequest, "Interactions API is not supported for this API key group")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if h.geminiInteractionBindings == nil {
		googleError(c, http.StatusNotFound, "Interactions API is not enabled")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}
	reqLog := requestLogger(c, component,
		zap.Int64("user_id", authSubject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	return apiKey, authSubject, reqLog, true
}

// resolveGeminiInteractionBinding 查绑定并核对用户与分组成员关系；ok=false 时已写出响应。
func (h *GatewayHandler) resolveGeminiInteractionBinding(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, userID int64, interactionID string) (*service.GeminiInteractionBinding, bool) {
	binding, err := h.geminiInteractionBindings.Get(c.Request.Context(), interactionID)
	if err != nil {
		if errors.Is(err, service.ErrGeminiInteractionBindingNotFound) {
			googleError(c, http.StatusNotFound, geminiInteractionsNotFoundMessage)
			return nil, false
		}
		reqLog.Warn("gemini.interactions.binding_get_failed", zap.Error(err))
		googleError(c, http.StatusServiceUnavailable, geminiInteractionsStoreDownMessage)
		return nil, false
	}
	if binding.UserID != userID {
		googleError(c, http.StatusNotFound, geminiInteractionsNotFoundMessage)
		return nil, false
	}
	account, inGroup, err := h.gatewayService.GeminiInteractionBoundAccount(c.Request.Context(), apiKey.GroupID, binding.AccountID)
	if err != nil {
		reqLog.Warn("gemini.interactions.bound_account_load_failed", zap.Int64("account_id", binding.AccountID), zap.Error(err))
		googleError(c, http.StatusServiceUnavailable, geminiInteractionsUnavailableMessage)
		return nil, false
	}
	if !inGroup {
		googleError(c, http.StatusNotFound, geminiInteractionsNotFoundMessage)
		return nil, false
	}
	if !account.IsActive() || !service.IsGeminiInteractionsAccount(account) {
		reqLog.Info("gemini.interactions.bound_account_inactive", zap.Int64("account_id", account.ID))
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, geminiInteractionsUnavailableMessage)
		return nil, false
	}
	return binding, true
}

// geminiInteractionsUnavailable 写续接/查询不可用的 503。
func geminiInteractionsUnavailable(c *gin.Context) {
	if failoverClientGone(c) {
		return
	}
	markOpsRoutingCapacityLimited(c)
	googleError(c, http.StatusServiceUnavailable, geminiInteractionsUnavailableMessage)
}

// acquireGeminiInteractionAccount 选号并拿到账号并发槽。bound > 0 时只接受该账号。
// 返回 release=nil 且 account=nil 表示已写出响应或需要按 retry 继续。
type geminiInteractionsSelectOutcome int

const (
	geminiInteractionsSelected geminiInteractionsSelectOutcome = iota
	geminiInteractionsSelectRetry
	geminiInteractionsSelectDone
)

func (h *GatewayHandler) acquireGeminiInteractionAccount(
	c *gin.Context,
	reqLog *zap.Logger,
	geminiConcurrency *ConcurrencyHelper,
	apiKey *service.APIKey,
	modelName string,
	excluded map[int64]struct{},
	boundAccountID int64,
	stream bool,
	streamStarted *bool,
	profitGate bool,
	fs *FailoverState,
) (*service.Account, func(), geminiInteractionsSelectOutcome) {
	selection, err := h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, "", modelName, excluded, "", int64(0))
	if err == nil && boundAccountID > 0 && selection.Account.ID != boundAccountID {
		if selection.Acquired && selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		err = service.ErrNoAvailableAccounts
	}
	if err != nil {
		if failoverClientGone(c) {
			return nil, nil, geminiInteractionsSelectDone
		}
		if boundAccountID > 0 {
			reqLog.Info("gemini.interactions.bound_account_unavailable", zap.Int64("account_id", boundAccountID), zap.Error(err))
			geminiInteractionsUnavailable(c)
			return nil, nil, geminiInteractionsSelectDone
		}
		if len(fs.FailedAccountIDs) == 0 {
			cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, modelName, modelName, service.PlatformGemini)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
			}
			message := cls.Message
			if !cls.ModelNotFound {
				message = "No available Gemini accounts: " + err.Error()
			}
			googleError(c, cls.Status, message)
			return nil, nil, geminiInteractionsSelectDone
		}
		switch fs.HandleSelectionExhausted(c.Request.Context()) {
		case FailoverContinue:
			return nil, nil, geminiInteractionsSelectRetry
		case FailoverCanceled:
			failoverClientGone(c)
			return nil, nil, geminiInteractionsSelectDone
		default:
			h.handleGeminiFailoverExhausted(c, fs.LastFailoverErr)
			return nil, nil, geminiInteractionsSelectDone
		}
	}
	account := selection.Account
	if !service.IsGeminiInteractionsAccount(account) {
		// 调度快照过期：账号已关开关。
		if selection.Acquired && selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		if boundAccountID > 0 {
			geminiInteractionsUnavailable(c)
			return nil, nil, geminiInteractionsSelectDone
		}
		excluded[account.ID] = struct{}{}
		return nil, nil, geminiInteractionsSelectRetry
	}
	if rejectSelectedAccountIfModerated(c, account.ID, selectionReleaseFunc(selection), googleSecurityAuditError) {
		return nil, nil, geminiInteractionsSelectDone
	}
	setOpsSelectedAccount(c, account.ID, account.Platform)

	release := selection.ReleaseFunc
	if !selection.Acquired {
		if selection.WaitPlan == nil {
			if boundAccountID > 0 {
				geminiInteractionsUnavailable(c)
			} else {
				markOpsRoutingCapacityLimited(c)
				googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
			}
			return nil, nil, geminiInteractionsSelectDone
		}
		canWait, err := geminiConcurrency.IncrementAccountWaitCount(c.Request.Context(), account.ID, selection.WaitPlan.MaxWaiting)
		waitCounted := err == nil && canWait
		if err != nil {
			reqLog.Warn("gemini.interactions.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		} else if !canWait {
			if boundAccountID > 0 {
				geminiInteractionsUnavailable(c)
			} else {
				googleError(c, http.StatusTooManyRequests, "Too many pending requests, please retry later")
			}
			return nil, nil, geminiInteractionsSelectDone
		}
		release, err = geminiConcurrency.AcquireAccountSlotWithWaitTimeout(c, account.ID, selection.WaitPlan.MaxConcurrency, selection.WaitPlan.Timeout, stream, streamStarted)
		if waitCounted {
			geminiConcurrency.DecrementAccountWaitCount(c.Request.Context(), account.ID)
		}
		if err != nil {
			reqLog.Warn("gemini.interactions.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			if boundAccountID > 0 {
				geminiInteractionsUnavailable(c)
			} else {
				googleConcurrencyError(c, err, "account")
			}
			return nil, nil, geminiInteractionsSelectDone
		}
	}
	if release == nil {
		release = func() {}
	}
	if profitGate {
		admissionCtx := service.ContextWithSelectionProfitGate(c.Request.Context(), selection)
		latest, vetoed, reason := h.gatewayService.GatewayProfitControlVetoLatest(admissionCtx, account)
		if vetoed {
			release()
			reqLog.Debug("gemini.interactions.account_profit_vetoed", zap.Int64("account_id", account.ID), zap.String("reason", reason))
			if boundAccountID > 0 {
				geminiInteractionsUnavailable(c)
				return nil, nil, geminiInteractionsSelectDone
			}
			if fs.RecordProfitVeto(account.ID) == FailoverExhausted {
				markOpsRoutingCapacityLimited(c)
				googleError(c, http.StatusServiceUnavailable, profitVetoExhaustedMessage)
				return nil, nil, geminiInteractionsSelectDone
			}
			return nil, nil, geminiInteractionsSelectRetry
		}
		account = latest
	}
	if boundAccountID > 0 && (account.ID != boundAccountID || !service.IsGeminiInteractionsAccount(account)) {
		release()
		geminiInteractionsUnavailable(c)
		return nil, nil, geminiInteractionsSelectDone
	}
	return account, release, geminiInteractionsSelected
}

// GeminiInteractionsCreate POST /v1beta/interactions 与 /v1/interactions。
func (h *GatewayHandler) GeminiInteractionsCreate(c *gin.Context) {
	apiKey, authSubject, reqLog, ok := h.geminiInteractionsPreamble(c, "handler.gemini_interactions.create")
	if !ok {
		return
	}
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		googleErrorWithType(c, status, "invalid_request_error", "", message)
		return
	}
	if len(body) == 0 {
		googleError(c, http.StatusBadRequest, "Request body is empty")
		return
	}
	req, msg := parseGeminiInteractionsRequest(body, c.Query("alt") == "sse")
	if msg != "" {
		googleError(c, http.StatusBadRequest, msg)
		return
	}
	stream := req.Stream
	reqModel := req.Model
	modelName := reqModel
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", stream))

	setOpsRequestContext(c, reqModel, stream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(stream, false)))
	pricingCtx, pricingAt := service.WithGatewayTokenRequestPricing(c.Request.Context())
	c.Request = c.Request.WithContext(pricingCtx)

	// 渠道定价限制在选号内执行（与 v1beta 一致），这里只取映射。
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)
	if geminiInteractionsImageRejected(c, apiKey, body, reqModel, channelMapping.MappedModel) {
		googleError(c, http.StatusBadRequest, service.ImageGenerationPermissionMessage())
		return
	}
	if channelMapping.Mapped {
		modelName = channelMapping.MappedModel
	}

	var binding *service.GeminiInteractionBinding
	if req.PreviousInteractionID != "" {
		binding, ok = h.resolveGeminiInteractionBinding(c, reqLog, apiKey, authSubject.UserID, req.PreviousInteractionID)
		if !ok {
			return
		}
	} else {
		supported, err := h.gatewayService.GeminiInteractionsGroupSupported(c.Request.Context(), apiKey.GroupID)
		if err != nil {
			reqLog.Warn("gemini.interactions.group_support_check_failed", zap.Error(err))
			googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
			return
		}
		if !supported {
			googleError(c, http.StatusNotFound, geminiInteractionsUnsupportedMessage)
			return
		}
	}

	subscription, _ := middleware.GetSubscriptionFromContext(c)
	geminiConcurrency := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)
	streamStarted := false
	userRelease, err := geminiConcurrency.AcquireUserSlotWithWait(c, authSubject.UserID, authSubject.Concurrency, stream, &streamStarted)
	if err != nil {
		reqLog.Warn("gemini.interactions.user_slot_acquire_failed", zap.Error(err))
		googleConcurrencyError(c, err, "user")
		return
	}
	// 不用 wrapReleaseOnDone：客户端断开后仍会继续读上游，槽位要覆盖到上游结束。
	if userRelease != nil {
		defer userRelease()
	}
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gemini.interactions.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return
	}
	inflightRelease, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, tokenInflightEstimate(modelName, body))
	if err != nil {
		reqLog.Info("gemini.interactions.inflight_reservation_rejected", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return
	}
	defer inflightRelease()

	boundAccountID := int64(0)
	maxSwitches := h.maxAccountSwitchesGemini
	if binding != nil {
		boundAccountID = binding.AccountID
		maxSwitches = 0
	}
	baseExcluded, err := h.gatewayService.GeminiInteractionsExclusions(c.Request.Context(), apiKey.GroupID, boundAccountID)
	if err != nil {
		reqLog.Warn("gemini.interactions.list_accounts_failed", zap.Error(err))
		if binding != nil {
			geminiInteractionsUnavailable(c)
		} else {
			googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
		}
		return
	}
	fs := NewFailoverState(maxSwitches, false)

	for {
		excluded := mergeAccountIDSets(baseExcluded, fs.FailedAccountIDs)
		account, accountRelease, outcome := h.acquireGeminiInteractionAccount(c, reqLog, geminiConcurrency, apiKey, modelName, excluded, boundAccountID, stream, &streamStarted, true, fs)
		switch outcome {
		case geminiInteractionsSelectDone:
			return
		case geminiInteractionsSelectRetry:
			for id := range excluded {
				baseExcluded[id] = struct{}{}
			}
			continue
		}

		mappedModel := account.GetMappedModel(modelName)
		if geminiInteractionsImageRejected(c, apiKey, nil, mappedModel) {
			accountRelease()
			googleError(c, http.StatusBadRequest, service.ImageGenerationPermissionMessage())
			return
		}
		upstreamBody := service.ReplaceModelInBody(body, mappedModel)
		if stream {
			if nb, err := sjson.SetBytes(upstreamBody, "stream", true); err == nil {
				upstreamBody = nb
			}
		}

		var onID func(ctx context.Context, id string) error
		if !req.StoreDisabled {
			newBinding := service.GeminiInteractionBinding{AccountID: account.ID, UserID: authSubject.UserID, GroupID: derefGroupIDValue(apiKey.GroupID)}
			onID = func(ctx context.Context, id string) error {
				// ctx 已脱离客户端取消但保留网关截止时间；绑定写入不得越过它。
				persistCtx, cancel := context.WithTimeout(ctx, geminiInteractionsBindPersistTimeout)
				defer cancel()
				return h.geminiInteractionBindings.Set(persistCtx, id, newBinding, service.GeminiInteractionBindingTTL)
			}
		}

		result, err := h.geminiCompatService.ForwardInteractions(c.Request.Context(), c, account, service.GeminiInteractionsForwardInput{
			Method:          http.MethodPost,
			Body:            upstreamBody,
			Stream:          stream,
			OriginalModel:   modelName,
			MappedModel:     mappedModel,
			OnInteractionID: onID,
		})
		accountRelease()
		if err != nil {
			var failoverErr *service.UpstreamFailoverError
			var bindErr *service.GeminiInteractionBindPersistError
			var unknownErr *service.GeminiInteractionUnknownOutcomeError
			switch {
			case errors.As(err, &bindErr):
				reqLog.Error("gemini.interactions.binding_persist_failed", zap.Int64("account_id", account.ID), zap.String("interaction_id", bindErr.InteractionID), zap.Error(bindErr.Err))
				if !failoverClientGone(c) {
					googleError(c, http.StatusServiceUnavailable, geminiInteractionsBindFailedMessage)
				}
				return
			case errors.As(err, &unknownErr):
				reqLog.Warn("gemini.interactions.unknown_outcome", zap.Int64("account_id", account.ID), zap.String("reason", unknownErr.Reason))
				return
			case errors.As(err, &failoverErr):
				if binding != nil {
					reqLog.Info("gemini.interactions.bound_account_failed", zap.Int64("account_id", account.ID), zap.Int("status", failoverErr.StatusCode))
					geminiInteractionsUnavailable(c)
					return
				}
				switch fs.HandleFailoverError(c.Request.Context(), h.gatewayService, account.ID, account.Platform, account.GetPoolModeRetryCount(), failoverErr) {
				case FailoverContinue:
					continue
				case FailoverCanceled:
					failoverClientGone(c)
					return
				default:
					h.handleGeminiFailoverExhausted(c, fs.LastFailoverErr)
					return
				}
			default:
				failoverClientGone(c)
				reqLog.Info("gemini.interactions.forward_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				return
			}
		}

		h.recordGeminiInteractionUsage(c, apiKey, authSubject, account, subscription, pricingAt, channelMapping, reqModel, body, result, binding == nil && fs.ForceCacheBilling)
		return
	}
}

func derefGroupIDValue(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}

func (h *GatewayHandler) recordGeminiInteractionUsage(
	c *gin.Context,
	apiKey *service.APIKey,
	authSubject middleware.AuthSubject,
	account *service.Account,
	subscription *service.UserSubscription,
	pricingAt time.Time,
	channelMapping service.ChannelMappingResult,
	reqModel string,
	body []byte,
	result *service.ForwardResult,
	forceCacheBilling bool,
) {
	userAgent := c.GetHeader("User-Agent")
	clientIP := ip.GetClientIP(c)
	requestPayloadHash := service.HashUsageRequestPayload(body)
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	sessionID := service.ExtractClientSessionID(c)
	channelUsageFields := clientRequestedUsageFields(c, channelMapping, reqModel, result.UpstreamModel)
	h.submitUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.RecordUsageInput{
			Result:             result,
			QuotaPlatform:      quotaPlatform,
			APIKey:             apiKey,
			User:               apiKey.User,
			Account:            account,
			Subscription:       subscription,
			PricingAt:          pricingAt,
			InboundEndpoint:    inboundEndpoint,
			UpstreamEndpoint:   upstreamEndpoint,
			UserAgent:          userAgent,
			IPAddress:          clientIP,
			RequestPayloadHash: requestPayloadHash,
			ForceCacheBilling:  forceCacheBilling,
			APIKeyService:      h.apiKeyService,
			SessionID:          sessionID,
			ChannelUsageFields: channelUsageFields,
		}); err != nil {
			logger.L().With(
				zap.String("component", "handler.gemini_interactions.create"),
				zap.Int64("user_id", authSubject.UserID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.Int64("account_id", account.ID),
			).Error("gemini.interactions.record_usage_failed", zap.Error(err))
		}
	})
}

// GeminiInteractionsGet GET /v1beta/interactions/:interactionID 与 /v1 同名路径：只查原账号，不计费。
func (h *GatewayHandler) GeminiInteractionsGet(c *gin.Context) {
	apiKey, authSubject, reqLog, ok := h.geminiInteractionsPreamble(c, "handler.gemini_interactions.get")
	if !ok {
		return
	}
	interactionID := c.Param("interactionID")
	if !service.ValidGeminiInteractionID(interactionID) {
		googleError(c, http.StatusNotFound, geminiInteractionsNotFoundMessage)
		return
	}
	binding, ok := h.resolveGeminiInteractionBinding(c, reqLog, apiKey, authSubject.UserID, interactionID)
	if !ok {
		return
	}
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))

	geminiConcurrency := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)
	streamStarted := false
	userRelease, err := geminiConcurrency.AcquireUserSlotWithWait(c, authSubject.UserID, authSubject.Concurrency, false, &streamStarted)
	if err != nil {
		reqLog.Warn("gemini.interactions.user_slot_acquire_failed", zap.Error(err))
		googleConcurrencyError(c, err, "user")
		return
	}
	if userRelease != nil {
		defer userRelease()
	}
	excluded, err := h.gatewayService.GeminiInteractionsExclusions(c.Request.Context(), apiKey.GroupID, binding.AccountID)
	if err != nil {
		reqLog.Warn("gemini.interactions.list_accounts_failed", zap.Error(err))
		geminiInteractionsUnavailable(c)
		return
	}
	fs := NewFailoverState(0, false)
	account, accountRelease, outcome := h.acquireGeminiInteractionAccount(c, reqLog, geminiConcurrency, apiKey, "", excluded, binding.AccountID, false, &streamStarted, false, fs)
	if outcome != geminiInteractionsSelected {
		if outcome == geminiInteractionsSelectRetry {
			geminiInteractionsUnavailable(c)
		}
		return
	}
	_, err = h.geminiCompatService.ForwardInteractions(c.Request.Context(), c, account, service.GeminiInteractionsForwardInput{
		Method:        http.MethodGet,
		InteractionID: interactionID,
	})
	accountRelease()
	if err != nil {
		var failoverErr *service.UpstreamFailoverError
		if errors.As(err, &failoverErr) {
			geminiInteractionsUnavailable(c)
			return
		}
		failoverClientGone(c)
	}
}
