//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type iqShowcaseFakeRepo struct {
	IQShowcaseRepository // methods a test does not expect panic
	mu                   sync.Mutex
	groups               map[int64]*IQShowcaseGroupInfo
	keys                 map[int64]*IQShowcaseRunKey
	items                map[int64]*IQShowcaseItem
	sets                 map[int64]*IQShowcaseLogicSet
	snaps                map[int64]*IQShowcaseLogicSnapshot
	due                  []IQShowcaseDue
	claims               int
	claimNil             bool
	owned                bool
	renewLost            bool
	released             int
	completed            []*IQShowcaseResult
	runs                 []*IQShowcaseRun
	answers              []*IQShowcaseAnswer
	pending              []*IQShowcasePendingAlert
	settled              []string
	seedErr              error
	beforeEdit           func(*IQShowcaseItem) // someone else's edit, saved in between
	monitored            int64                 // existing monitor key
	done                 chan struct{}
}

func newIQShowcaseFakeRepo() *iqShowcaseFakeRepo {
	return &iqShowcaseFakeRepo{
		groups: map[int64]*IQShowcaseGroupInfo{5: {ID: 5, Name: "speed", Platform: "openai"}},
		keys:   map[int64]*IQShowcaseRunKey{9: iqShowcaseTestKey(5)},
		items:  map[int64]*IQShowcaseItem{},
		sets: map[int64]*IQShowcaseLogicSet{0: {ID: 1, Name: "builtin", Revision: 4, Questions: []*IQProbeQuestion{
			{ID: 1, Prompt: "q1", SystemPrompt: "be brief", ExpectedAnswer: "42", JudgeType: IQProbeJudgeNumeric, Weight: 1},
			{ID: 2, Prompt: "q2", ExpectedAnswer: "B", JudgeType: IQProbeJudgeChoice, Weight: 3},
		}}},
		snaps: map[int64]*IQShowcaseLogicSnapshot{},
		owned: true,
		done:  make(chan struct{}, 16),
	}
}

func iqShowcaseTestKey(group int64) *IQShowcaseRunKey {
	return &IQShowcaseRunKey{Key: "sk-secret-key-123456", GroupID: &group, Status: StatusAPIKeyActive, UserRole: RoleAdmin, UserStatus: StatusActive}
}

func (r *iqShowcaseFakeRepo) GetItem(_ context.Context, id int64) (*IQShowcaseItem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if it, ok := r.items[id]; ok {
		cp := *it
		return &cp, nil
	}
	return nil, ErrIQShowcaseItemNotFound
}
func (r *iqShowcaseFakeRepo) CreateItem(_ context.Context, it *IQShowcaseItem, global bool) (*IQShowcaseItem, error) {
	it.ID, it.PromptRev = int64(len(r.items)+1), nil
	if global {
		rev := 7
		it.PromptRev, it.Prompt = &rev, "site prompt"
	}
	r.items[it.ID] = it
	return it, nil
}
func (r *iqShowcaseFakeRepo) UpdateItem(_ context.Context, id int64, edit func(*IQShowcaseItem) (*IQShowcaseItem, bool, error)) (*IQShowcaseItem, error) {
	cur, ok := r.items[id]
	if !ok {
		return nil, ErrIQShowcaseItemNotFound
	}
	cp := *cur
	if r.beforeEdit != nil {
		r.beforeEdit(&cp)
	}
	next, global, err := edit(&cp)
	if err != nil {
		return nil, err
	}
	next.PromptRev = nil
	if global {
		rev := 7
		next.PromptRev, next.Prompt = &rev, "site prompt"
	}
	r.items[id] = next
	return next, nil
}
func (r *iqShowcaseFakeRepo) GetGroup(_ context.Context, id int64) (*IQShowcaseGroupInfo, error) {
	return r.groups[id], nil
}
func (r *iqShowcaseFakeRepo) GetRunKey(_ context.Context, id int64) (*IQShowcaseRunKey, error) {
	return r.keys[id], nil
}
func (r *iqShowcaseFakeRepo) WithMonitorKey(ctx context.Context, _, _ int64, _ string, create func(context.Context) (int64, error)) (int64, error) {
	if r.monitored > 0 {
		return r.monitored, nil
	}
	return create(ctx)
}
func (r *iqShowcaseFakeRepo) GetLogicSet(_ context.Context, id int64) (*IQShowcaseLogicSet, error) {
	if set, ok := r.sets[id]; ok {
		return set, nil
	}
	return nil, ErrIQProbeSetNotFound
}
func (r *iqShowcaseFakeRepo) ListLogicSnapshots(context.Context, []int64) (map[int64]*IQShowcaseLogicSnapshot, error) {
	return r.snaps, nil
}
func (r *iqShowcaseFakeRepo) ListDue(context.Context, int) ([]IQShowcaseDue, error) {
	return r.due, nil
}
func (r *iqShowcaseFakeRepo) ClaimItem(_ context.Context, id int64, _, _ string, _ time.Duration, _ bool) (*IQShowcaseItem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claims++
	if r.claimNil {
		return nil, nil
	}
	cp := *r.items[id]
	return &cp, nil
}
func (r *iqShowcaseFakeRepo) RenewLease(context.Context, IQShowcaseLease, time.Duration) (bool, error) {
	return !r.renewLost, nil
}
func (r *iqShowcaseFakeRepo) ReleaseLease(context.Context, IQShowcaseLease) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released++
	return nil
}
func (r *iqShowcaseFakeRepo) CompleteRound(_ context.Context, _ IQShowcaseLease, res *IQShowcaseResult) (bool, error) {
	r.mu.Lock()
	r.completed = append(r.completed, res)
	owned := r.owned
	r.mu.Unlock()
	r.done <- struct{}{}
	return owned, nil
}
func (r *iqShowcaseFakeRepo) CompleteLogicRound(_ context.Context, _ IQShowcaseLease, run *IQShowcaseRun, answers []*IQShowcaseAnswer, _ func(*IQShowcaseItem) *IQShowcaseAlertUpdate) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs, r.answers = append(r.runs, run), answers
	return true, nil
}
func (r *iqShowcaseFakeRepo) NextAlert(_ context.Context, token string, _ time.Duration) (*IQShowcasePendingAlert, error) {
	if len(r.pending) == 0 {
		return nil, nil
	}
	a := r.pending[0]
	r.pending = r.pending[1:]
	a.Token = token
	return a, nil
}
func (r *iqShowcaseFakeRepo) SettleAlert(ctx context.Context, a *IQShowcasePendingAlert, delivered bool, left []string) error {
	r.settled = append(r.settled, fmt.Sprintf("%d %v %v %v", a.ItemID, delivered, left, ctx.Err()))
	return nil
}
func (r *iqShowcaseFakeRepo) Seed(context.Context, *IQProbeQuestionSet, []*IQProbeQuestion, string) error {
	return r.seedErr
}
func (r *iqShowcaseFakeRepo) ListPrompts(context.Context) ([]*IQShowcasePrompt, error) {
	return []*IQShowcasePrompt{{Rev: 7}, {Rev: 3}}, nil
}
func (r *iqShowcaseFakeRepo) ListCardPromptRevs(context.Context, []int64) ([]int, error) {
	return []int{3}, nil
}
func (r *iqShowcaseFakeRepo) ListVisibleItems(context.Context) ([]*IQShowcaseVisibleItem, error) {
	ok, failed := true, false
	return []*IQShowcaseVisibleItem{
		{ID: 1, Title: "pelican", Model: "m", GroupID: 5, GroupName: "speed", MaxCards: 3, LogicEnabled: true, SVGEnabled: true, LastDrawing: &ok, Access: IQShowcaseAccessAll},
		{ID: 2, Title: "fox", GroupID: 5, GroupName: "speed", MaxCards: 3, SVGEnabled: true, LastDrawing: &failed, Access: IQShowcaseAccessAll},
		{ID: 3, Title: "owl", GroupID: 6, GroupName: "vip", MaxCards: 3, Access: IQShowcaseAccessGranted, LogicEnabled: true},
		{ID: 4, Title: "elk", GroupID: 8, GroupName: "sub", MaxCards: 3, Access: IQShowcaseAccessSubscription, LogicEnabled: true},
	}, nil
}
func (r *iqShowcaseFakeRepo) ListCardMeta(_ context.Context, itemID, groupID int64, promptRev, limit int) ([]*IQShowcaseCardMeta, error) {
	if itemID == 1 {
		if groupID != 5 || limit != 3 {
			return nil, fmt.Errorf("cards asked for group %d limit %d", groupID, limit)
		}
		return []*IQShowcaseCardMeta{{ID: int64(promptRev), Model: "m"}}, nil
	}
	return nil, nil
}
func (r *iqShowcaseFakeRepo) GetCardSVGs(context.Context, []int64, bool) ([]*IQShowcaseCardSVG, error) {
	return []*IQShowcaseCardSVG{{ID: 1, GroupID: 5, Access: IQShowcaseAccessAll}, {ID: 2, GroupID: 6, Access: IQShowcaseAccessGranted}, {ID: 3, GroupID: 8, Access: IQShowcaseAccessSubscription}}, nil
}

type iqShowcaseFakeKeys struct {
	granted    map[int64]struct{}
	subscribed map[int64]struct{}
	err        error
	created    int
}

func (k *iqShowcaseFakeKeys) Create(context.Context, int64, CreateAPIKeyRequest) (*APIKey, error) {
	if k.err != nil {
		return nil, k.err
	}
	k.created++
	return &APIKey{ID: 77}, nil
}
func (k *iqShowcaseFakeKeys) GetUserGroupVisibility(context.Context, int64) (map[int64]struct{}, bool, error) {
	return k.granted, false, k.err
}
func (k *iqShowcaseFakeKeys) ActiveSubscriptionGroupIDs(context.Context, int64) (map[int64]struct{}, error) {
	return k.subscribed, k.err
}

type iqShowcaseSettingRepo struct {
	SettingRepository
	enabled string
}

func (r *iqShowcaseSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{SettingKeyIQShowcaseEnabled: r.enabled}, nil
}

func newIQShowcaseTestService(repo *iqShowcaseFakeRepo, gateway *httptest.Server, enabled bool) *IQShowcaseService {
	flag := "false"
	if enabled {
		flag = "true"
	}
	s := NewIQShowcaseService(repo, &SettingService{settingRepo: &iqShowcaseSettingRepo{enabled: flag}}, nil, nil, nil, nil)
	s.seeded.Store(true)
	if gateway != nil {
		s.baseURL = gateway.URL
	}
	return s
}

func iqShowcaseTestItem() *IQShowcaseItem {
	key := int64(9)
	return &IQShowcaseItem{ID: 1, Title: "pelican", GroupID: 5, APIKeyID: &key, SVGEnabled: true, LogicEnabled: true, LogicRev: 2, LogicIntervalMinutes: 10,
		AlertThreshold: 0.7, AlertLowRounds: 2, AlertInvalidRounds: 3, Protocol: IQShowcaseProtocolOpenAIChat,
		Model: "gpt-x", Prompt: "draw a pelican", ConfigRev: 3, MaxCards: 12, IntervalMinutes: 60, Enabled: true}
}

func chatSSE(text string) string {
	quoted, _ := json.Marshal(text)
	return sse(`{"choices":[{"delta":{"content":`+string(quoted)+`}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`, `[DONE]`)
}

func TestIQShowcaseProbe_SendsThroughGatewayAndKeepsSVG(t *testing.T) {
	var gotAuth, gotPath string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE("Sure:\n```svg\n" + iqTestSVG + "\n```")))
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, gw, true)

	res := s.probe(context.Background(), iqShowcaseTestItem())
	require.True(t, res.Success, res.Error)
	require.Equal(t, iqTestSVG, res.SVG)
	require.Equal(t, "Bearer sk-secret-key-123456", gotAuth)
	require.Equal(t, "/v1/chat/completions", gotPath)
	require.Equal(t, 3, res.ConfigRev, "the result keeps the claimed snapshot")
	require.Equal(t, int64(5), res.GroupID)
	require.Equal(t, "gpt-x", res.Model)
	require.Equal(t, http.StatusOK, res.HTTPStatus)
}

func TestIQShowcaseProbe_Failures(t *testing.T) {
	status, body := http.StatusOK, ""
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer gw.Close()

	t.Run("gateway error never leaks the key", func(t *testing.T) {
		repo := newIQShowcaseFakeRepo()
		s := newIQShowcaseTestService(repo, gw, true)
		status, body = http.StatusTooManyRequests, `{"error":"bad key sk-secret-key-123456"}`
		res := s.probe(context.Background(), iqShowcaseTestItem())
		require.False(t, res.Success)
		require.Equal(t, http.StatusTooManyRequests, res.HTTPStatus)
		require.Contains(t, res.Error, "429")
		require.NotContains(t, res.Error, "sk-secret-key-123456")
	})
	t.Run("answer without svg", func(t *testing.T) {
		s := newIQShowcaseTestService(newIQShowcaseFakeRepo(), gw, true)
		status, body = http.StatusOK, chatSSE("I would rather not.")
		res := s.probe(context.Background(), iqShowcaseTestItem())
		require.False(t, res.Success)
		require.Contains(t, res.Error, "no <svg>")
	})

	keyCases := map[string]func(r *iqShowcaseFakeRepo, it *IQShowcaseItem){
		"key deleted":    func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { delete(r.keys, 9) },
		"key id cleared": func(_ *iqShowcaseFakeRepo, it *IQShowcaseItem) { it.APIKeyID = nil },
		"key moved":      func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { g := int64(6); r.keys[9].GroupID = &g },
		"key disabled":   func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { r.keys[9].Status = StatusAPIKeyDisabled },
		"key expired": func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) {
			past := time.Now().Add(-time.Hour)
			r.keys[9].ExpiresAt = &past
		},
		"key of a normal user": func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { r.keys[9].UserRole = RoleUser },
		"owner disabled":       func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { r.keys[9].UserStatus = StatusDisabled },
		"quota used up":        func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { r.keys[9].Quota, r.keys[9].QuotaUsed = 1, 1 },
		"group deleted":        func(r *iqShowcaseFakeRepo, _ *IQShowcaseItem) { delete(r.groups, 5) },
	}
	for name, mutate := range keyCases {
		t.Run(name, func(t *testing.T) {
			hit := false
			never := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
			defer never.Close()
			repo := newIQShowcaseFakeRepo()
			it := iqShowcaseTestItem()
			mutate(repo, it)
			res := newIQShowcaseTestService(repo, never, true).probe(context.Background(), it)
			require.False(t, res.Success)
			require.NotEmpty(t, res.Error)
			require.False(t, hit, "no request is sent with an unusable key")
		})
	}
}

func TestIQShowcaseExecuteRound_RecordsTimeoutWithFreshContext(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // or the server cannot notice the client leaving
		<-r.Context().Done()
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, gw, true)
	s.svgTimeout = 20 * time.Millisecond
	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckSVG, "tok", iqShowcaseTriggerSchedule)
	require.Len(t, repo.completed, 1, "the failure is still written with the separate finish context")
	require.False(t, repo.completed[0].Success)
}

// Upstreams that think longer need minutes for a drawing; the limit of a
// logic question must not cut it short.
func TestIQShowcaseTimeouts_DrawingOutlastsQuestion(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
			_, _ = w.Write([]byte(chatSSE("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 1 1'><rect width='1' height='1'/></svg>")))
		}
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, gw, true)
	require.Equal(t, 15*time.Minute, s.svgTimeout)
	require.Equal(t, 5*time.Minute, s.questionTimeout)
	s.questionTimeout = 50 * time.Millisecond

	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckSVG, "tok", iqShowcaseTriggerSchedule)
	require.Len(t, repo.completed, 1)
	require.True(t, repo.completed[0].Success, repo.completed[0].Error)

	s.executeRound(iqShowcaseTestItem(), IQShowcaseCheckLogic, "tok", iqShowcaseTriggerSchedule)
	require.Len(t, repo.runs, 1)
	require.Equal(t, repo.runs[0].TotalCount, repo.runs[0].ErrorCount, "each question has its own limit")
	require.Len(t, repo.answers, repo.runs[0].TotalCount, "a slow question does not end the round")
}

// Before Seed an older image's edits are not known yet; a round would hide them.
func TestIQShowcaseRounds_WaitForSeed(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	repo.items[1] = iqShowcaseTestItem()
	repo.due = []IQShowcaseDue{{1, IQShowcaseCheckLogic}}
	repo.seedErr = errors.New("db down")
	s := newIQShowcaseTestService(repo, nil, true)
	s.seeded.Store(false)
	require.Error(t, s.Seed(context.Background()))
	require.ErrorIs(t, s.RunNow(context.Background(), 1, IQShowcaseCheckLogic), ErrIQShowcaseNotReady)
	s.RunDue(context.Background())
	s.Stop()
	require.Empty(t, repo.runs)

	repo.seedErr = nil
	s = newIQShowcaseTestService(repo, nil, true)
	s.seeded.Store(false)
	require.NoError(t, s.Seed(context.Background()))
	require.NoError(t, s.RunNow(context.Background(), 1, IQShowcaseCheckLogic))
	s.Stop()
}

func TestIQShowcaseRunDue_TakesSlotBeforeClaim(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	repo.items[1] = iqShowcaseTestItem()
	repo.due = []IQShowcaseDue{{1, IQShowcaseCheckSVG}, {1, IQShowcaseCheckLogic}}
	s := newIQShowcaseTestService(repo, nil, true)
	for i := 0; i < iqShowcaseMaxConcurrent; i++ {
		require.True(t, s.tryAcquireSlot())
	}
	s.RunDue(context.Background())
	require.Zero(t, repo.claims, "no claim without a free slot")

	require.ErrorIs(t, s.RunNow(context.Background(), 1, ""), ErrIQShowcaseNoSlot)
	require.Zero(t, repo.claims)

	s.releaseSlot()
	repo.claimNil = true
	require.ErrorIs(t, s.RunNow(context.Background(), 1, ""), ErrIQShowcaseItemBusy)
	require.Len(t, s.sem, iqShowcaseMaxConcurrent-1, "a failed claim gives the slot back")
	require.ErrorIs(t, s.RunNow(context.Background(), 99, IQShowcaseCheckLogic), ErrIQShowcaseItemNotFound)
}

func TestIQShowcaseRunNow_RunsAndReleasesSlot(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(chatSSE(iqTestSVG)))
	}))
	defer gw.Close()
	repo := newIQShowcaseFakeRepo()
	repo.items[1] = iqShowcaseTestItem()
	repo.owned = false // a round that lost its lease only logs
	s := newIQShowcaseTestService(repo, gw, true)
	require.NoError(t, s.RunNow(context.Background(), 1, ""))
	select {
	case <-repo.done:
	case <-time.After(5 * time.Second):
		t.Fatal("round did not finish")
	}
	s.Stop()
	require.Empty(t, s.sem)
	require.True(t, repo.completed[0].Success)
}

func TestIQShowcaseNormalizeItem(t *testing.T) {
	it := iqShowcaseTestItem()
	it.Title = " "
	require.NoError(t, normalizeIQShowcaseItem(it, false))
	require.Equal(t, "gpt-x", it.Title, "an empty title falls back to the model")

	bad := map[string]func(*IQShowcaseItem){
		"IQ_SHOWCASE_TITLE_INVALID":      func(i *IQShowcaseItem) { i.Title = strings.Repeat("a", 101) },
		"IQ_SHOWCASE_PROTOCOL_INVALID":   func(i *IQShowcaseItem) { i.Protocol = "grpc" },
		"IQ_SHOWCASE_MODEL_INVALID":      func(i *IQShowcaseItem) { i.Model = "" },
		"IQ_SHOWCASE_PROMPT_INVALID":     func(i *IQShowcaseItem) { i.Prompt = strings.Repeat("a", iqShowcaseMaxPromptBytes+1) },
		"IQ_SHOWCASE_REASONING_INVALID":  func(i *IQShowcaseItem) { i.ReasoningEffort = "max" },
		"IQ_SHOWCASE_MAX_TOKENS_INVALID": func(i *IQShowcaseItem) { i.MaxOutputTokens = -1 },
		"IQ_SHOWCASE_INTERVAL_INVALID":   func(i *IQShowcaseItem) { i.IntervalMinutes = 1441 },
		"IQ_SHOWCASE_MAX_CARDS_INVALID":  func(i *IQShowcaseItem) { i.MaxCards = 101 },
		"IQ_SHOWCASE_ALERT_INVALID":      func(i *IQShowcaseItem) { i.AlertThreshold = 0 },
	}
	for minutes, ok := range map[int]bool{0: false, 1: false, 9: false, 10: true, 10080: true, 10081: false} {
		it := iqShowcaseTestItem()
		it.LogicIntervalMinutes = minutes
		require.Equal(t, ok, normalizeIQShowcaseItem(it, false) == nil, "logic interval %d", minutes)
	}
	for reason, mutate := range bad {
		it := iqShowcaseTestItem()
		mutate(it)
		require.Equal(t, reason, infraerrors.Reason(normalizeIQShowcaseItem(it, false)), reason)
	}
}

func TestIQShowcaseCreate_GroupAndModelAreEnough(t *testing.T) {
	repo, keys := newIQShowcaseFakeRepo(), &iqShowcaseFakeKeys{}
	s := newIQShowcaseTestService(repo, nil, true)
	s.apiKeys = keys
	in := &IQShowcaseItemInput{GroupID: ptr(int64(5)), Model: ptr("gpt-x")}
	it, err := s.CreateItem(context.Background(), 1, in)
	require.NoError(t, err)
	require.Equal(t, int64(77), *it.APIKeyID)
	require.Equal(t, 1, keys.created)
	require.Equal(t, IQShowcaseProtocolOpenAIResponses, it.Protocol)
	require.True(t, it.Enabled && it.Public && it.SVGEnabled && it.LogicEnabled && it.AlertInvalidEnabled)
	require.False(t, it.AlertLowEnabled)
	require.Equal(t, 7, *it.PromptRev)
	require.Equal(t, []int{10, 10, 12}, []int{it.IntervalMinutes, it.LogicIntervalMinutes, it.MaxCards})
	require.Zero(t, it.LogicSetID)

	repo.monitored = 55
	it, err = s.CreateItem(context.Background(), 1, in)
	require.NoError(t, err)
	require.Equal(t, int64(55), *it.APIKeyID, "an existing monitor key is reused")
	require.Equal(t, 1, keys.created)

	it, err = s.CreateItem(context.Background(), 1, &IQShowcaseItemInput{GroupID: ptr(int64(5)), Model: ptr("m"), Prompt: ptr("mine")})
	require.NoError(t, err)
	require.Nil(t, it.PromptRev, "a prompt without use_global_prompt is custom (older page)")
	require.Equal(t, "mine", it.Prompt)

	repo.monitored, keys.err = 0, ErrGroupNotAllowed
	_, err = s.CreateItem(context.Background(), 1, in)
	require.ErrorIs(t, err, ErrIQShowcaseKeyNotAllowed)

	repo.keys[10] = iqShowcaseTestKey(5)
	repo.keys[10].UserRole = RoleUser
	in.APIKeyID = ptr(int64(10))
	_, err = s.CreateItem(context.Background(), 1, in)
	require.Equal(t, "IQ_SHOWCASE_KEY_INVALID", infraerrors.Reason(err))
	in.GroupID = ptr(int64(404))
	_, err = s.CreateItem(context.Background(), 1, in)
	require.Equal(t, "IQ_SHOWCASE_GROUP_NOT_FOUND", infraerrors.Reason(err))
}

func TestIQShowcaseUpdate_KeepsWhatIsNotSent(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, nil, true)
	it := iqShowcaseTestItem()
	it.PromptRev, it.Prompt, it.Public = ptr(7), "site prompt", true
	repo.items[1] = it
	delete(repo.keys, 9)
	got, err := s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{Title: ptr("new"), Prompt: ptr("site prompt")})
	require.NoError(t, err, "an item with a dead key can still be renamed")
	require.Equal(t, "new", got.Title)
	require.True(t, got.Public && got.LogicEnabled)
	require.NotNil(t, got.PromptRev, "the same text keeps following the site prompt")
	got, err = s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{Prompt: ptr("other"), Public: ptr(false)})
	require.NoError(t, err)
	require.Nil(t, got.PromptRev)
	require.False(t, got.Public)
	got, err = s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{UseGlobalPrompt: ptr(true)})
	require.NoError(t, err)
	require.NotNil(t, got.PromptRev)
	_, err = s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{LogicSetID: ptr(int64(404))})
	require.Equal(t, "IQ_SHOWCASE_SET_INVALID", infraerrors.Reason(err))
}

func TestIQShowcaseIntervals_ZeroIsNotADefault(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, nil, true)
	it := iqShowcaseTestItem()
	it.LogicIntervalMinutes = 10080
	repo.items[1] = it
	for _, in := range []*IQShowcaseItemInput{{LogicIntervalMinutes: ptr(0)}, {IntervalMinutes: ptr(0)}} {
		_, err := s.UpdateItem(context.Background(), 1, 1, in)
		require.Equal(t, "IQ_SHOWCASE_INTERVAL_INVALID", infraerrors.Reason(err))
		in.GroupID, in.Model = ptr(int64(5)), ptr("gpt-x")
		_, err = s.CreateItem(context.Background(), 1, in)
		require.Equal(t, "IQ_SHOWCASE_INTERVAL_INVALID", infraerrors.Reason(err))
	}
	got, err := s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{Title: ptr("x")})
	require.NoError(t, err)
	require.Equal(t, 10080, got.LogicIntervalMinutes)
}

// Another administrator saves between the check and the lock.
func TestIQShowcaseUpdate_ConcurrentTargetChange(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, nil, true)
	repo.items[1] = iqShowcaseTestItem()
	repo.keys[10] = iqShowcaseTestKey(5)
	repo.beforeEdit = func(i *IQShowcaseItem) { i.GroupID, i.APIKeyID = 6, ptr(int64(60)) }
	for _, in := range []*IQShowcaseItemInput{{APIKeyID: ptr(int64(10))}, {GroupID: ptr(int64(5)), Title: ptr("x")}} {
		_, err := s.UpdateItem(context.Background(), 1, 1, in)
		require.Equal(t, "IQ_SHOWCASE_ITEM_CHANGED", infraerrors.Reason(err))
	}
	got, err := s.UpdateItem(context.Background(), 1, 1, &IQShowcaseItemInput{Title: ptr("x")})
	require.NoError(t, err, "an edit of something else goes on top")
	require.Equal(t, []any{int64(6), int64(60), "x"}, []any{got.GroupID, *got.APIKeyID, got.Title})
}

func TestCompareIQShowcaseItems(t *testing.T) {
	cases := map[string]struct {
		edit func(*IQShowcaseItem)
		want IQShowcaseChange
	}{
		"title and intervals": {func(i *IQShowcaseItem) { i.Title, i.IntervalMinutes, i.Public = "x", 5, true }, IQShowcaseChange{}},
		"model":               {func(i *IQShowcaseItem) { i.Model = "y" }, IQShowcaseChange{Drawing: true, Measurement: true}},
		"key":                 {func(i *IQShowcaseItem) { i.APIKeyID = ptr(int64(1)) }, IQShowcaseChange{Drawing: true, Measurement: true}},
		"prompt":              {func(i *IQShowcaseItem) { i.Prompt = "y" }, IQShowcaseChange{Drawing: true}},
		"set":                 {func(i *IQShowcaseItem) { i.LogicSetID = 3 }, IQShowcaseChange{Measurement: true}},
		"threshold":           {func(i *IQShowcaseItem) { i.AlertThreshold = 0.5 }, IQShowcaseChange{Alert: true}},
		"enabled":             {func(i *IQShowcaseItem) { i.Enabled = false }, IQShowcaseChange{Alert: true}},
	}
	for name, c := range cases {
		a, b := iqShowcaseTestItem(), iqShowcaseTestItem()
		c.edit(b)
		require.Equal(t, c.want, CompareIQShowcaseItems(a, b), name)
	}
}

// An item whose key or group is gone must still be possible to switch off.
func TestIQShowcaseSetEnabled_WorksWhenReferencesAreGone(t *testing.T) {
	repo := newIQShowcaseFakeRepo()
	s := newIQShowcaseTestService(repo, nil, true)
	repo.items[1] = iqShowcaseTestItem()
	delete(repo.keys, 9)
	delete(repo.groups, 5)
	got, err := s.SetEnabled(context.Background(), 1, false)
	require.NoError(t, err)
	require.False(t, got.Enabled)
	_, err = s.SetEnabled(context.Background(), 99, false)
	require.ErrorIs(t, err, ErrIQShowcaseItemNotFound)
}

func TestIQShowcaseUserView(t *testing.T) {
	ctx, user := context.Background(), IQShowcaseViewer{UserID: 3}
	repo := newIQShowcaseFakeRepo()
	_, err := newIQShowcaseTestService(repo, nil, false).UserView(ctx, user, 0)
	require.ErrorIs(t, err, ErrIQShowcaseDisabled)
	_, err = newIQShowcaseTestService(repo, nil, false).CardSVGs(ctx, user, []int64{1})
	require.ErrorIs(t, err, ErrIQShowcaseDisabled)

	at := time.Now()
	repo.snaps[1] = &IQShowcaseLogicSnapshot{Scores: []float64{0.8, 0.2}, LastScoreAt: &at, LastStatus: IQProbeRunInvalid,
		LastMessage: "secret reason", SetName: "secret set", Trend: []IQShowcaseTrendPoint{{At: at, Score: ptr(0.8)}, {At: at}}}
	repo.snaps[2] = &IQShowcaseLogicSnapshot{Scores: []float64{0.1}}
	s := newIQShowcaseTestService(repo, nil, true)
	keys := &iqShowcaseFakeKeys{}
	s.apiKeys = keys
	view, err := s.UserView(ctx, user, 0)
	require.NoError(t, err)
	require.Len(t, view.Groups, 1, "an exclusive group is hidden")
	first, second := view.Groups[0].Items[0], view.Groups[0].Items[1]
	require.InDelta(t, 0.8, *first.Score, 1e-9)
	require.Len(t, first.Trend, 2)
	require.Equal(t, IQShowcaseStateAbnormal, first.LogicState)
	require.Equal(t, IQShowcaseStateNormal, first.SVGState)
	require.Equal(t, int64(7), first.Cards[0].ID, "the current prompt version by default")
	require.Nil(t, second.Score, "no score while logic questions are off")
	require.Equal(t, IQShowcaseStateIdle, second.LogicState)
	require.Equal(t, IQShowcaseStateAbnormal, second.SVGState)
	require.NotNil(t, second.Cards)
	require.Equal(t, []int{7, 3}, view.PromptRevs)
	raw, _ := json.Marshal(view)
	require.NotContains(t, string(raw), "secret")
	for _, field := range []string{"error", "account", "rule", "api_key", "threshold", "message"} {
		require.NotContains(t, string(raw), field)
	}

	view, err = s.UserView(ctx, user, 3)
	require.NoError(t, err)
	require.Equal(t, int64(3), view.Groups[0].Items[0].Cards[0].ID)
	view, err = s.UserView(ctx, IQShowcaseViewer{Admin: true}, 0)
	require.NoError(t, err)
	require.Len(t, view.Groups, 3)

	// A plain grant opens an exclusive group but not a subscription group.
	sees := func() (groups, cards int) {
		view, err := s.UserView(ctx, user, 0)
		require.NoError(t, err)
		svgs, err := s.CardSVGs(ctx, user, []int64{1, 2, 3})
		require.NoError(t, err)
		return len(view.Groups), len(svgs)
	}
	expect := func(n int) {
		groups, cards := sees()
		require.Equal(t, []int{n, n}, []int{groups, cards})
	}
	expect(1)
	keys.granted = map[int64]struct{}{6: {}, 8: {}}
	expect(2)
	keys.subscribed = map[int64]struct{}{8: {}}
	expect(3)
	keys.err = fmt.Errorf("db down")
	_, err = s.UserView(ctx, user, 0)
	require.Error(t, err)

	_, err = s.CardSVGs(ctx, IQShowcaseViewer{Admin: true}, make([]int64, iqShowcaseMaxSVGBatch+1))
	require.Equal(t, "IQ_SHOWCASE_TOO_MANY_IDS", infraerrors.Reason(err))
}
