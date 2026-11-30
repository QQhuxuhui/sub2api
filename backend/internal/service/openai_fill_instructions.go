package service

// 空 instructions 补点（gptniubi 二开）。
//
// 不少第三方中转在请求不带 instructions 时会自动塞一大段默认系统提示词。开启本
// 开关的分组（按入口 API Key 分组）里，发往 OpenAI API Key 账号的 /responses
// 请求若 instructions 缺失、为 null 或空白，出站时补一个 "."，让中转不再注入。
//
// 与现有功能解耦：本文件是唯一实现；openai_gateway_forward.go 的
// buildUpstreamRequest 只有一行挂点。只改出站字节，调度、计费、日志看到的仍是
// 客户端原请求。开关存于 settings 表单键（分组 ID 列表），默认空，不改表结构。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// SettingKeyOpenAIFillInstructionsGroupIDs 开启补点的分组 ID 列表（JSON 整数数组）。
const SettingKeyOpenAIFillInstructionsGroupIDs = "openai_fill_instructions_group_ids"

const (
	openAIFillInstructionsValue         = "."
	openAIFillInstructionsCacheTTL      = 10 * time.Second
	openAIFillInstructionsErrorCacheTTL = 2 * time.Second
	openAIFillInstructionsDBTimeout     = 2 * time.Second
)

type openAIFillInstructionsCacheEntry struct {
	groups    map[int64]struct{}
	expiresAt int64
}

var (
	openAIFillInstructionsCache atomic.Pointer[openAIFillInstructionsCacheEntry]
	// openAIFillInstructionsRefreshing 保证同时只有一个后台刷新。
	openAIFillInstructionsRefreshing atomic.Bool
	// openAIFillInstructionsGen 每次保存 +1；刷新读库前记下代次，发布时代次已变则丢弃。
	openAIFillInstructionsGen atomic.Uint64
	// openAIFillInstructionsPublishMu 让“查代次 + 写缓存”与“代次 +1 + 写缓存”互斥。
	openAIFillInstructionsPublishMu sync.Mutex
	// openAIFillInstructionsSaveMu 串行化“写库 + 发布缓存”。
	openAIFillInstructionsSaveMu sync.Mutex
)

// fillOpenAIEmptyInstructions 返回实际要发给上游的请求体。不满足条件时原样返回
// 入参切片；需要补时返回新切片，不修改入参（换号重试会用原 body 重新构造）。
func (s *OpenAIGatewayService) fillOpenAIEmptyInstructions(c *gin.Context, account *Account, body []byte) []byte {
	// 每次构造上游请求先清掉上一次的补点记录（换号重试复用同一 gin.Context）。
	clearOpenAIFilledInstructions(c)
	// 透传账号必须在这里排除：chat/messages 兼容入口对它们仍走普通构造器。
	if s == nil || account == nil || !account.IsOpenAIApiKey() ||
		account.UsesNativeCNResponses() || account.IsOpenAIPassthroughEnabled() {
		return body
	}
	if c == nil || openAIResponsesRequestPathSuffix(c) != "" {
		return body
	}
	apiKey := getAPIKeyFromContext(c)
	if apiKey == nil || apiKey.GroupID == nil || !s.openAIFillInstructionsEnabled(*apiKey.GroupID) {
		return body
	}
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return body
	}
	current := gjson.GetBytes(body, "instructions")
	blank := !current.Exists() || current.Type == gjson.Null ||
		(current.Type == gjson.String && strings.TrimSpace(current.String()) == "")
	if !blank {
		return body
	}
	filled, err := sjson.SetBytes(body, "instructions", openAIFillInstructionsValue)
	if err != nil {
		return body
	}
	// 响应回显的 "." 换回补点前的值（见 openai_fill_instructions_echo.go）。
	markOpenAIFilledInstructions(c, account.ID, current)
	return filled
}

// openAIFillInstructionsEnabled 只读进程内缓存，从不等数据库：过期时返回旧值并
// 在后台刷新；冷启动按关闭处理。
func (s *OpenAIGatewayService) openAIFillInstructionsEnabled(groupID int64) bool {
	cached := openAIFillInstructionsCache.Load()
	if cached == nil || time.Now().UnixNano() >= cached.expiresAt {
		s.refreshOpenAIFillInstructionsAsync()
	}
	if cached == nil {
		return false
	}
	_, ok := cached.groups[groupID]
	return ok
}

func (s *OpenAIGatewayService) refreshOpenAIFillInstructionsAsync() {
	if s.settingService == nil || s.settingService.settingRepo == nil {
		return
	}
	if !openAIFillInstructionsRefreshing.CompareAndSwap(false, true) {
		return
	}
	repo := s.settingService.settingRepo
	go func() {
		defer openAIFillInstructionsRefreshing.Store(false)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("openai_fill_instructions_groups_load_panic", "panic", r)
			}
		}()
		gen := openAIFillInstructionsGen.Load()
		ctx, cancel := context.WithTimeout(context.Background(), openAIFillInstructionsDBTimeout)
		defer cancel()
		value, err := repo.GetValue(ctx, SettingKeyOpenAIFillInstructionsGroupIDs)
		if err != nil && !errors.Is(err, ErrSettingNotFound) {
			slog.Warn("openai_fill_instructions_groups_load_failed", "error", err)
			var groups map[int64]struct{}
			if previous := openAIFillInstructionsCache.Load(); previous != nil {
				groups = previous.groups
			}
			publishOpenAIFillInstructionsCache(gen, groups, openAIFillInstructionsErrorCacheTTL)
			return
		}
		ids, parseErr := parseOpenAIFillInstructionsGroupIDs(value)
		if parseErr != nil {
			slog.Warn("openai_fill_instructions_groups_parse_failed", "error", parseErr)
		}
		publishOpenAIFillInstructionsCache(gen, openAIFillInstructionsGroupSet(ids), openAIFillInstructionsCacheTTL)
	}()
}

func publishOpenAIFillInstructionsCache(gen uint64, groups map[int64]struct{}, ttl time.Duration) {
	openAIFillInstructionsPublishMu.Lock()
	defer openAIFillInstructionsPublishMu.Unlock()
	if openAIFillInstructionsGen.Load() != gen {
		return
	}
	openAIFillInstructionsCache.Store(&openAIFillInstructionsCacheEntry{
		groups:    groups,
		expiresAt: time.Now().Add(ttl).UnixNano(),
	})
}

func openAIFillInstructionsGroupSet(ids []int64) map[int64]struct{} {
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

// normalizeOpenAIFillInstructionsGroupIDs 去重、去掉非正数、升序。
func normalizeOpenAIFillInstructionsGroupIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup || id <= 0 {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// parseOpenAIFillInstructionsGroupIDs 空值 → 空列表；解析失败 → 空列表 + 错误。
func parseOpenAIFillInstructionsGroupIDs(raw string) ([]int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []int64{}, nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return []int64{}, err
	}
	return normalizeOpenAIFillInstructionsGroupIDs(ids), nil
}

// GetOpenAIFillInstructionsGroupIDs 直读 DB（管理端使用）。
func (s *SettingService) GetOpenAIFillInstructionsGroupIDs(ctx context.Context) ([]int64, error) {
	if s == nil || s.settingRepo == nil {
		return []int64{}, nil
	}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyOpenAIFillInstructionsGroupIDs)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return []int64{}, nil
		}
		return nil, fmt.Errorf("get openai fill instructions groups: %w", err)
	}
	ids, parseErr := parseOpenAIFillInstructionsGroupIDs(value)
	if parseErr != nil {
		slog.Warn("openai_fill_instructions_groups_parse_failed", "error", parseErr)
	}
	return ids, nil
}

// SetOpenAIFillInstructionsGroupIDs 规范化后保存，并立即刷新本进程缓存。
func (s *SettingService) SetOpenAIFillInstructionsGroupIDs(ctx context.Context, ids []int64) ([]int64, error) {
	if s == nil || s.settingRepo == nil {
		return nil, fmt.Errorf("setting repository unavailable")
	}
	normalized := normalizeOpenAIFillInstructionsGroupIDs(ids)
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("marshal openai fill instructions groups: %w", err)
	}
	openAIFillInstructionsSaveMu.Lock()
	defer openAIFillInstructionsSaveMu.Unlock()
	if err := s.settingRepo.Set(ctx, SettingKeyOpenAIFillInstructionsGroupIDs, string(data)); err != nil {
		return nil, err
	}

	openAIFillInstructionsPublishMu.Lock()
	defer openAIFillInstructionsPublishMu.Unlock()
	openAIFillInstructionsGen.Add(1)
	openAIFillInstructionsCache.Store(&openAIFillInstructionsCacheEntry{
		groups:    openAIFillInstructionsGroupSet(normalized),
		expiresAt: time.Now().Add(openAIFillInstructionsCacheTTL).UnixNano(),
	})
	return normalized, nil
}
