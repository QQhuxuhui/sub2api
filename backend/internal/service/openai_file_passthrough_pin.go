package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// 文件透传：/v1/responses 引用已登记文件号时钉到归属账号（见 openai_file_passthrough.go）。

// OpenAIFilePassthroughResolution 是一次 Responses 请求里文件号引用的分流结果。
// Status 非 0 表示应直接以该状态码与 Message 报错；Pinned 为 true 表示命中钉号。
type OpenAIFilePassthroughResolution struct {
	Pinned    bool
	AccountID int64
	FP        string
	Swaps     map[string]string // 本站文件号 -> 上游文件号
	Status    int
	ErrType   string
	Message   string
}

func openAIFilePinResolutionError(status int, message string) OpenAIFilePassthroughResolution {
	errType := "invalid_request_error"
	switch status {
	case http.StatusServiceUnavailable:
		errType = "service_unavailable"
	case http.StatusTooManyRequests:
		errType = "rate_limit_error"
	}
	return OpenAIFilePassthroughResolution{Status: status, ErrType: errType, Message: message}
}

// forEachOpenAIVideoReferenceResult 与 forEachOpenAIVideoReference 相同，但回调拿到 file_id 的
// gjson 结果（含原文字节位置 Index）。
func forEachOpenAIVideoReferenceResult(body []byte, fn func(fileID string, raw gjson.Result)) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return
	}
	input.ForEach(func(_, item gjson.Result) bool {
		content := item.Get("content")
		if !content.IsArray() {
			return true
		}
		content.ForEach(func(_, part gjson.Result) bool {
			if part.Get("type").String() != "input_video_reference" {
				return true
			}
			if id := part.Get("file_id"); id.Type == gjson.String {
				fn(id.Str, id)
			}
			return true
		})
		return true
	})
}

// forEachOpenAIVideoReference 遍历 input[*].content[*] 中 type 为 input_video_reference 的片段，
// 回调拿到解码后的 file_id 与其 sjson 路径。
func forEachOpenAIVideoReference(body []byte, fn func(fileID, path string)) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return
	}
	for i, item := range input.Array() {
		content := item.Get("content")
		if !content.IsArray() {
			continue
		}
		for j, part := range content.Array() {
			if part.Get("type").String() != "input_video_reference" {
				continue
			}
			id := part.Get("file_id")
			if id.Type != gjson.String {
				continue
			}
			fn(id.Str, fmt.Sprintf("input.%d.content.%d.file_id", i, j))
		}
	}
}

// OpenAIVideoReferenceFileIDs 收集 Responses 请求体里引用的视频文件号（去重保序）。
func OpenAIVideoReferenceFileIDs(body []byte) []string {
	var ids []string
	seen := map[string]struct{}{}
	forEachOpenAIVideoReference(body, func(id, _ string) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	})
	return ids
}

// RewriteOpenAIFilePassthroughBody 把请求体里的本站文件号换成上游文件号，只改 file_id 字段。
// 按 gjson 给出的原文字节区间一次拼出新请求体，重复引用也只线性复制一遍。
func RewriteOpenAIFilePassthroughBody(body []byte, swaps map[string]string) ([]byte, error) {
	type span struct {
		start, end int
		value      []byte
	}
	var spans []span
	var bad bool
	forEachOpenAIVideoReferenceResult(body, func(id string, raw gjson.Result) {
		upstream, ok := swaps[id]
		if !ok {
			return
		}
		if raw.Index <= 0 || raw.Index+len(raw.Raw) > len(body) {
			bad = true
			return
		}
		quoted, err := json.Marshal(upstream)
		if err != nil {
			bad = true
			return
		}
		spans = append(spans, span{start: raw.Index, end: raw.Index + len(raw.Raw), value: quoted})
	})
	if bad {
		return nil, errors.New("openai file passthrough: cannot locate file_id")
	}
	if len(spans) == 0 {
		return body, nil
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	out := make([]byte, 0, len(body)+len(spans)*16)
	prev := 0
	for _, sp := range spans {
		if sp.start < prev {
			return nil, errors.New("openai file passthrough: overlapping file_id")
		}
		out = append(out, body[prev:sp.start]...)
		out = append(out, sp.value...)
		prev = sp.end
	}
	out = append(out, body[prev:]...)
	return out, nil
}

// ResolveOpenAIFilePassthroughRefs 按 spec「文件号分流」规则处理引用。本站文件号总按归属处理，
// 不看组开关；localHas 判断非本站号是否在本站 OAuth 暂存里。
func (s *OpenAIGatewayService) ResolveOpenAIFilePassthroughRefs(ctx context.Context, apiKey *APIKey, refs []string, localHas func(string) bool) OpenAIFilePassthroughResolution {
	if s == nil || apiKey == nil || len(refs) == 0 {
		return OpenAIFilePassthroughResolution{}
	}
	var groupID int64
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	store := s.openAIFilePassthroughStore()
	swaps := map[string]string{}
	var pinned *OpenAIFilePassthroughRecord
	others := 0
	for _, id := range refs {
		if !IsOpenAIFilePassthroughID(id) {
			others++
			continue
		}
		rec, err := store.Get(ctx, apiKey.ID, id)
		if err != nil {
			return openAIFilePinResolutionError(http.StatusServiceUnavailable, openAIFilePinUnavailableMessage)
		}
		if rec == nil || rec.GroupID != groupID {
			return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
		}
		if pinned != nil {
			// 每条记录都要与已核验的归属账号和当前指纹一致（换 key 前上传的旧文件 404）。
			if pinned.AccountID != rec.AccountID || rec.UpstreamFP != pinned.UpstreamFP {
				return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
			}
		} else {
			account, err := s.accountRepo.GetByID(ctx, rec.AccountID)
			if err != nil {
				if errors.Is(err, ErrAccountNotFound) {
					return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
				}
				return openAIFilePinResolutionError(http.StatusServiceUnavailable, openAIFilePinUnavailableMessage)
			}
			target, err := s.openAIFilePassthroughTargetFor(account)
			if err != nil {
				return openAIFilePinResolutionError(http.StatusServiceUnavailable, openAIFilePinUnavailableMessage)
			}
			if target.fp != rec.UpstreamFP {
				return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
			}
		}
		pinned = rec
		swaps[id] = rec.UpstreamFileID
	}
	if pinned == nil {
		return OpenAIFilePassthroughResolution{}
	}
	if others > 0 {
		return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
	}
	upstreams := make([]string, 0, len(swaps))
	for _, up := range swaps {
		upstreams = append(upstreams, up)
	}
	for i := range upstreams {
		for j := range upstreams {
			if i != j && strings.HasPrefix(upstreams[j], upstreams[i]) {
				return openAIFilePinResolutionError(http.StatusNotFound, openAIFilePassthroughNotFoundMessage)
			}
		}
	}
	return OpenAIFilePassthroughResolution{Pinned: true, AccountID: pinned.AccountID, FP: pinned.UpstreamFP, Swaps: swaps}
}

// WithOpenAIFilePassthroughPin 在 ctx 上装钉号过滤：选号只会落到 accountID，且跳过意图路由。
func (s *OpenAIGatewayService) WithOpenAIFilePassthroughPin(ctx context.Context, groupID *int64, accountID int64, fp string) context.Context {
	return withOpenAIFileAccountFilter(ctx, &openAIFileAccountFilter{mode: openAIFileFilterPin, groupID: groupID, pinID: accountID, fp: fp, svc: s})
}

// LookupPreviousResponseAccountID 只读查询 previous_response_id 的续链归属账号：
// 不做资格检查、不删除绑定。未绑定返回 (0, nil)。
func (s *OpenAIGatewayService) LookupPreviousResponseAccountID(ctx context.Context, groupID *int64, previousResponseID string) (int64, error) {
	responseID := strings.TrimSpace(previousResponseID)
	if s == nil || responseID == "" {
		return 0, nil
	}
	store := s.getOpenAIWSStateStore()
	if store == nil {
		return 0, nil
	}
	accountID, err := store.GetResponseAccount(ctx, derefGroupID(groupID), responseID)
	if err != nil {
		return 0, err
	}
	return accountID, nil
}

// classifyOpenAIFilePinAccount 给钉号账号当前不可用的情形分类：0 表示账号本身可用，
// 429 表示限流类（账号级限流、模型限流、额度自动暂停），503 表示其余。
// ctx 须已装配额度暂停配置（withOpenAIQuotaAutoPauseContext）。
func classifyOpenAIFilePinAccount(ctx context.Context, filter *openAIFileAccountFilter, account *Account, forwardModel string, capability OpenAIEndpointCapability) int {
	if account == nil || !account.IsActive() {
		return http.StatusServiceUnavailable
	}
	if filter.reject(account) != "" {
		return http.StatusServiceUnavailable
	}
	if account.RateLimitResetAt != nil && time.Now().Before(*account.RateLimitResetAt) {
		return http.StatusTooManyRequests
	}
	if account.IsSchedulable() && !account.IsSchedulableForModelWithContext(ctx, forwardModel) {
		return http.StatusTooManyRequests
	}
	if paused, _ := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		return http.StatusTooManyRequests
	}
	if reason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(ctx, account, PlatformOpenAI, forwardModel, false, capability); reason != "" {
		return http.StatusServiceUnavailable
	}
	return 0
}

// OpenAIFilePinUnavailableReply 钉号选号失败时决定返回码：读归属账号最新记录分类，
// 限流类回 429，其余（含账号自身可用但被渠道限制/利润门拒绝）回 503；槽忙由 handler 槽忙分支单独回。
func (s *OpenAIGatewayService) OpenAIFilePinUnavailableReply(ctx context.Context, forwardModel string, capability OpenAIEndpointCapability) (int, string, string) {
	filter := openAIFileAccountFilterFromContext(ctx)
	status := http.StatusServiceUnavailable
	if s != nil && filter != nil && filter.mode == openAIFileFilterPin {
		account, err := s.accountRepo.GetByID(ctx, filter.pinID)
		if err == nil {
			status = classifyOpenAIFilePinAccount(s.withOpenAIQuotaAutoPauseContext(ctx), filter, account, forwardModel, capability)
			if status == 0 {
				// 账号自身可用却选不上：渠道限制、利润门等调度侧拒绝，不按限流处理。
				status = http.StatusServiceUnavailable
			}
		}
	}
	errType := "service_unavailable"
	if status == http.StatusTooManyRequests {
		errType = "rate_limit_error"
	}
	return status, errType, openAIFilePinUnavailableMessage
}

// RecheckOpenAIFilePinAccount 在拿到槽位后复核：selected 为通过利润终检、将用于转发的对象，
// 另读数据库最新记录防止快照滞后。ok=false 时返回状态码与错误类型。
func (s *OpenAIGatewayService) RecheckOpenAIFilePinAccount(ctx context.Context, selected *Account, forwardModel string, capability OpenAIEndpointCapability) (int, string, string, bool) {
	filter := openAIFileAccountFilterFromContext(ctx)
	if s == nil || filter == nil || filter.mode != openAIFileFilterPin {
		return 0, "", "", true
	}
	fail := func(status int) (int, string, string, bool) {
		errType := "service_unavailable"
		if status == http.StatusTooManyRequests {
			errType = "rate_limit_error"
		}
		return status, errType, openAIFilePinUnavailableMessage, false
	}
	quotaCtx := s.withOpenAIQuotaAutoPauseContext(ctx)
	if status := classifyOpenAIFilePinAccount(quotaCtx, filter, selected, forwardModel, capability); status != 0 {
		return fail(status)
	}
	fresh, err := s.accountRepo.GetByID(ctx, filter.pinID)
	if err != nil {
		return fail(http.StatusServiceUnavailable)
	}
	if status := classifyOpenAIFilePinAccount(quotaCtx, filter, fresh, forwardModel, capability); status != 0 {
		return fail(status)
	}
	return 0, "", "", true
}
