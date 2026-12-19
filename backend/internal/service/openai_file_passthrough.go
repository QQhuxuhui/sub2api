package service

// OpenAI 文件透传（gptniubi 二开）：让 API Key 类型上游接住视频读取。
//
// 上游 sub2api 的 video_read 桥接只能走直连 OpenAI OAuth 账号（chatgpt.com 网页接口），
// gptniubi 组4 全是 API Key 上游。部分上游（xiong）自己实现了 /v1/files + video_read，
// 但文件号只在上传它的那个上游 key 上有效。这里把 /v1/files 转发给打了
// extra.openai_files_passthrough 标记的账号，给下游发本站自己的文件号并在 Redis 记归属，
// 之后带该文件号的 /v1/responses 钉到同一账号、不换号，响应里的上游痕迹换回本站口径。
//
// 挂点（上游文件只加挂点，逻辑都在 openai_file_passthrough*.go）：
//   - 账号开关：admin_account.go 缺键保留、repository/scheduler_cache.go extra 投影。
//   - 选号：selectAccountWithScheduler 跳过意图路由；isAccountRequestCompatibleReason 与
//     openAICompatibleAccountEligibilityFailureReasonBeforeProfit 各一行否决。
//   - 回显：newOpenAIResponseModelRewrite 还原 instructions。
//   - handler：/v1/files 上传删除入口、/v1/responses 识别文件号、钉号、槽忙/复核、在途预留。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// AccountExtraOpenAIFilesPassthrough 是账号「支持视频文件」开关。
const AccountExtraOpenAIFilesPassthrough = "openai_files_passthrough"

// OpenAIFilesPassthroughEnabled 报告账号是否打了「支持视频文件」标记。
// 仅 OpenAI 平台 API Key 账号生效；字段缺省或不是布尔 true 视为关闭。
func (a *Account) OpenAIFilesPassthroughEnabled() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeAPIKey || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[AccountExtraOpenAIFilesPassthrough].(bool)
	return ok && enabled
}

const (
	openAIFilePassthroughMaxUploadBytes  int64 = 33 << 20
	openAIFilePassthroughUploadTimeout         = 2 * time.Minute
	openAIFilePassthroughDefaultTTL            = time.Hour
	openAIFilePassthroughMaxTTL                = 24 * time.Hour
	openAIFilePassthroughGroupCacheTTL         = 30 * time.Second
	openAIFilePassthroughInstructionsMax       = 64 << 10

	openAIFilePassthroughUnavailableMessage = "Files API is temporarily unavailable"
	openAIFilePinUnavailableMessage         = "Video file is temporarily unavailable"
	openAIFilePassthroughNotFoundMessage    = "Video file not found"
)

// ---- 本站文件号 ----

const (
	openAIFileIDPrefix      = "file-"
	openAIFileIDRandomLen   = 20
	openAIFileIDChecksumLen = 4
	base62Alphabet          = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	openAIFileIDChecksumMod = 62 * 62 * 62 * 62
)

func openAIFileIDChecksum(random string) string {
	sum := sha256.Sum256([]byte("gptniubi-ofp:" + random))
	v := binary.BigEndian.Uint32(sum[:4]) % openAIFileIDChecksumMod
	out := make([]byte, openAIFileIDChecksumLen)
	for i := openAIFileIDChecksumLen - 1; i >= 0; i-- {
		out[i] = base62Alphabet[v%62]
		v /= 62
	}
	return string(out)
}

// NewOpenAIFilePassthroughID 生成官方外观的本站文件号：file- + 20 位随机 base62 + 4 位校验。
func NewOpenAIFilePassthroughID() (string, error) {
	random := make([]byte, openAIFileIDRandomLen)
	limit := big.NewInt(62)
	for i := range random {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		random[i] = base62Alphabet[n.Int64()]
	}
	r := string(random)
	return openAIFileIDPrefix + r + openAIFileIDChecksum(r), nil
}

// IsOpenAIFilePassthroughID 报告 id 是否为本站发放的文件号（格式与校验位都对）。
func IsOpenAIFilePassthroughID(id string) bool {
	if len(id) != len(openAIFileIDPrefix)+openAIFileIDRandomLen+openAIFileIDChecksumLen ||
		!strings.HasPrefix(id, openAIFileIDPrefix) {
		return false
	}
	body := id[len(openAIFileIDPrefix):]
	for i := 0; i < len(body); i++ {
		if strings.IndexByte(base62Alphabet, body[i]) < 0 {
			return false
		}
	}
	return openAIFileIDChecksum(body[:openAIFileIDRandomLen]) == body[openAIFileIDRandomLen:]
}

// validOpenAIUpstreamFileID 校验上游文件号：file- 开头，后接 16~123 位 [A-Za-z0-9_-]，且不全是数字。
func validOpenAIUpstreamFileID(id string) bool {
	if !strings.HasPrefix(id, openAIFileIDPrefix) {
		return false
	}
	rest := id[len(openAIFileIDPrefix):]
	if len(rest) < 16 || len(rest) > 123 {
		return false
	}
	allDigits := true
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		switch {
		case ch >= '0' && ch <= '9':
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch == '_', ch == '-':
			allDigits = false
		default:
			return false
		}
	}
	return !allDigits
}

// ---- 归属存储 ----

// OpenAIFilePassthroughRecord 是本站文件号的归属记录。
type OpenAIFilePassthroughRecord struct {
	AccountID      int64  `json:"account_id"`
	UpstreamFileID string `json:"upstream_file_id"`
	GroupID        int64  `json:"group_id"`
	ExpiresAt      int64  `json:"expires_at"`
	UpstreamFP     string `json:"upstream_fp"`
}

// ErrOpenAIFilePassthroughExpired 表示写入时剩余有效期已不为正。
var ErrOpenAIFilePassthroughExpired = errors.New("openai file passthrough: record already expired")

// OpenAIFilePassthroughStore 按（下游 API Key，本站文件号）保存归属记录。
// Get 未找到时返回 (nil, nil)。TTL 由调用方给出，实现不得自行补默认值。
type OpenAIFilePassthroughStore interface {
	Put(ctx context.Context, apiKeyID int64, fileID string, rec OpenAIFilePassthroughRecord, ttl time.Duration) error
	Get(ctx context.Context, apiKeyID int64, fileID string) (*OpenAIFilePassthroughRecord, error)
	Delete(ctx context.Context, apiKeyID int64, fileID string) error
}

type memoryOpenAIFilePassthroughEntry struct {
	rec      OpenAIFilePassthroughRecord
	deadline time.Time
}

// memoryOpenAIFilePassthroughStore 是进程内实现：测试与未注入 Redis 时使用。
type memoryOpenAIFilePassthroughStore struct {
	mu      sync.Mutex
	entries map[string]memoryOpenAIFilePassthroughEntry
}

// NewMemoryOpenAIFilePassthroughStore 构造进程内归属存储。
func NewMemoryOpenAIFilePassthroughStore() OpenAIFilePassthroughStore {
	return &memoryOpenAIFilePassthroughStore{entries: map[string]memoryOpenAIFilePassthroughEntry{}}
}

// OpenAIFilePassthroughStoreKey 是归属记录的存储键。
func OpenAIFilePassthroughStoreKey(apiKeyID int64, fileID string) string {
	return "gptniubi:ofp:" + strconv.FormatInt(apiKeyID, 10) + ":" + fileID
}

func (m *memoryOpenAIFilePassthroughStore) Put(_ context.Context, apiKeyID int64, fileID string, rec OpenAIFilePassthroughRecord, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrOpenAIFilePassthroughExpired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[OpenAIFilePassthroughStoreKey(apiKeyID, fileID)] = memoryOpenAIFilePassthroughEntry{rec: rec, deadline: time.Now().Add(ttl)}
	return nil
}

func (m *memoryOpenAIFilePassthroughStore) Get(_ context.Context, apiKeyID int64, fileID string) (*OpenAIFilePassthroughRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := OpenAIFilePassthroughStoreKey(apiKeyID, fileID)
	entry, ok := m.entries[key]
	if !ok {
		return nil, nil
	}
	if !time.Now().Before(entry.deadline) {
		delete(m.entries, key)
		return nil, nil
	}
	rec := entry.rec
	return &rec, nil
}

func (m *memoryOpenAIFilePassthroughStore) Delete(_ context.Context, apiKeyID int64, fileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, OpenAIFilePassthroughStoreKey(apiKeyID, fileID))
	return nil
}

// openAIFilePassthroughState 挂在 OpenAIGatewayService 上（结构体里唯一一行挂点）。
type openAIFilePassthroughState struct {
	once       sync.Once
	store      OpenAIFilePassthroughStore
	groupCache sync.Map // int64 groupID -> openAIFilePassthroughGroupEntry
}

type openAIFilePassthroughGroupEntry struct {
	enabled bool
	at      time.Time
}

// SetOpenAIFilePassthroughStore 注入归属存储；nil 保持进程内实现。
func (s *OpenAIGatewayService) SetOpenAIFilePassthroughStore(store OpenAIFilePassthroughStore) {
	if s == nil || store == nil {
		return
	}
	s.openaiFilePassthrough.once.Do(func() {})
	s.openaiFilePassthrough.store = store
}

func (s *OpenAIGatewayService) openAIFilePassthroughStore() OpenAIFilePassthroughStore {
	s.openaiFilePassthrough.once.Do(func() {
		if s.openaiFilePassthrough.store == nil {
			s.openaiFilePassthrough.store = NewMemoryOpenAIFilePassthroughStore()
		}
	})
	if s.openaiFilePassthrough.store == nil {
		s.openaiFilePassthrough.store = NewMemoryOpenAIFilePassthroughStore()
	}
	return s.openaiFilePassthrough.store
}

// ---- 组是否启用 ----

// OpenAIFilesPassthroughEnabledForAPIKey 报告 apiKey 所在组是否有带标记的 active 账号
// （不论可否调度）。只缓存成功结果；查询出错返回 error，调用方按 503 处理。
func (s *OpenAIGatewayService) OpenAIFilesPassthroughEnabledForAPIKey(ctx context.Context, apiKey *APIKey) (bool, error) {
	if s == nil || apiKey == nil || apiKey.GroupID == nil || s.accountRepo == nil {
		return false, nil
	}
	if apiKey.Group != nil && apiKey.Group.Platform != PlatformOpenAI {
		return false, nil
	}
	groupID := *apiKey.GroupID
	if v, ok := s.openaiFilePassthrough.groupCache.Load(groupID); ok {
		entry := v.(openAIFilePassthroughGroupEntry)
		if time.Since(entry.at) < openAIFilePassthroughGroupCacheTTL {
			return entry.enabled, nil
		}
	}
	accounts, err := s.accountRepo.ListByGroup(ctx, groupID)
	if err != nil {
		return false, err
	}
	enabled := false
	for i := range accounts {
		if accounts[i].IsActive() && accounts[i].OpenAIFilesPassthroughEnabled() {
			enabled = true
			break
		}
	}
	s.openaiFilePassthrough.groupCache.Store(groupID, openAIFilePassthroughGroupEntry{enabled: enabled, at: time.Now()})
	return enabled, nil
}

// ---- 上游目标 ----

type openAIFilePassthroughTarget struct {
	filesURL string
	apiKey   string
	fp       string
}

// normalizeOpenAIFilesBase 去掉 base 末尾的 /responses，保留版本段、前缀和 query。
func normalizeOpenAIFilesBase(base string) string {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return base
	}
	path := strings.TrimRight(parsed.Path, "/")
	path = strings.TrimSuffix(path, "/responses")
	parsed.Path = path
	parsed.RawPath = ""
	return parsed.String()
}

func openAIFilePassthroughFingerprint(base, key string) string {
	sum := sha256.Sum256([]byte(base + "\n" + key))
	return hex.EncodeToString(sum[:])[:16]
}

// openAIFilePassthroughTargetFor 解析账号的 Files 上游地址与凭据；上传、删除、补偿删除、
// 指纹共用。不用 GetOpenAIBaseURL：它在缺 base_url 时回落官方域名。
func (s *OpenAIGatewayService) openAIFilePassthroughTargetFor(account *Account) (openAIFilePassthroughTarget, error) {
	if account == nil || account.Platform != PlatformOpenAI || account.Type != AccountTypeAPIKey {
		return openAIFilePassthroughTarget{}, errors.New("not an openai api key account")
	}
	base := strings.TrimSpace(account.GetCredential("base_url"))
	if base == "" {
		return openAIFilePassthroughTarget{}, errors.New("missing base_url")
	}
	key := strings.TrimSpace(account.GetOpenAIApiKey())
	if key == "" {
		return openAIFilePassthroughTarget{}, errors.New("missing api key")
	}
	validated, err := s.validateUpstreamBaseURL(normalizeOpenAIFilesBase(base))
	if err != nil {
		return openAIFilePassthroughTarget{}, err
	}
	return openAIFilePassthroughTarget{
		filesURL: buildOpenAIEndpointURL(validated, "/v1/files"),
		apiKey:   key,
		fp:       openAIFilePassthroughFingerprint(base, key),
	}, nil
}

// fileURL 在 Files 地址的 Path 上追加文件号，保留 query。
func (t openAIFilePassthroughTarget) fileURL(fileID string) string {
	parsed, err := url.Parse(t.filesURL)
	if err != nil {
		return strings.TrimRight(t.filesURL, "/") + "/" + url.PathEscape(fileID)
	}
	escapedBase := parsed.EscapedPath()
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/" + fileID
	parsed.RawPath = strings.TrimRight(escapedBase, "/") + "/" + url.PathEscape(fileID)
	return parsed.String()
}

// ---- 选号过滤 ----

type openAIFileFilterMode int

const (
	openAIFileFilterUpload openAIFileFilterMode = iota + 1
	openAIFileFilterPin
)

type openAIFileAccountFilter struct {
	mode    openAIFileFilterMode
	groupID *int64
	pinID   int64
	fp      string
	svc     *OpenAIGatewayService
}

type openAIFileAccountFilterCtxKey struct{}

func withOpenAIFileAccountFilter(ctx context.Context, f *openAIFileAccountFilter) context.Context {
	if ctx == nil || f == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIFileAccountFilterCtxKey{}, f)
}

func openAIFileAccountFilterFromContext(ctx context.Context) *openAIFileAccountFilter {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(openAIFileAccountFilterCtxKey{}).(*openAIFileAccountFilter)
	return f
}

// openAIFileAccountFilterActive 报告当前选号是否处于文件透传模式（上传或钉号）：
// 此时跳过意图路由，只在过滤器允许的账号里按现有调度选号。
func openAIFileAccountFilterActive(ctx context.Context) bool {
	return openAIFileAccountFilterFromContext(ctx) != nil
}

// openAIFileAccountReject 返回账号不能用于文件透传的原因；空串表示可用。
func (f *openAIFileAccountFilter) reject(account *Account) string {
	if f == nil {
		return ""
	}
	if account == nil {
		return "file_passthrough_account_nil"
	}
	if f.mode == openAIFileFilterPin && account.ID != f.pinID {
		return "file_passthrough_pinned_other"
	}
	if !account.OpenAIFilesPassthroughEnabled() {
		return "file_passthrough_unflagged"
	}
	if !account.matchesSchedulingGroup(f.groupID) {
		return "file_passthrough_group_mismatch"
	}
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		return "file_passthrough_raw_cc"
	}
	if f.svc != nil {
		target, err := f.svc.openAIFilePassthroughTargetFor(account)
		if err != nil {
			return "file_passthrough_target_invalid"
		}
		if f.mode == openAIFileFilterPin && target.fp != f.fp {
			return "file_passthrough_fp_mismatch"
		}
	}
	return ""
}

// openAIFileAccountFilterVeto 是调度两处否决挂点调用的入口。
func openAIFileAccountFilterVeto(ctx context.Context, account *Account) (bool, string) {
	f := openAIFileAccountFilterFromContext(ctx)
	if f == nil {
		return false, ""
	}
	if reason := f.reject(account); reason != "" {
		return true, reason
	}
	return false, ""
}

// ---- instructions 回显还原 ----

const openAIFilePassthroughInstructionsKey = "gptniubi.openai_file_passthrough_instructions"

// MarkOpenAIFilePassthroughInstructions 记下客户端请求的 instructions 原文（缺失/null 记 null，
// 超过上限记 null），只对 accountID 的响应还原。
func MarkOpenAIFilePassthroughInstructions(c *gin.Context, accountID int64, body []byte) {
	if c == nil {
		return
	}
	raw := []byte("null")
	if v := gjson.GetBytes(body, "instructions"); v.Exists() && v.Type != gjson.Null && v.Raw != "" && len(v.Raw) <= openAIFilePassthroughInstructionsMax {
		// 压成单行：还原写进 SSE 事件时，原文里的格式换行会把 data 行截断。
		raw = []byte(compactOpenAIResponsesInstructionsRaw(v.Raw))
	}
	c.Set(openAIFilePassthroughInstructionsKey, &openAIFilledInstructionsRecord{accountID: accountID, raw: raw})
}

func openAIFilePassthroughInstructionsOriginal(c *gin.Context, account *Account) []byte {
	if c == nil || account == nil {
		return nil
	}
	value, ok := c.Get(openAIFilePassthroughInstructionsKey)
	if !ok {
		return nil
	}
	record, _ := value.(*openAIFilledInstructionsRecord)
	if record == nil || record.accountID != account.ID || len(record.raw) == 0 {
		return nil
	}
	return record.raw
}

// OpenAIFilePassthroughFingerprint 返回账号当前上游身份指纹（与归属记录 upstream_fp 同口径）。
func (s *OpenAIGatewayService) OpenAIFilePassthroughFingerprint(account *Account) (string, error) {
	target, err := s.openAIFilePassthroughTargetFor(account)
	if err != nil {
		return "", err
	}
	return target.fp, nil
}
