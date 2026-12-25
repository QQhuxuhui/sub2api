package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

const (
	iqShowcaseOverviewCards  = 12
	iqShowcaseModelsSince    = 7 * 24 * time.Hour
	iqShowcaseModelsLimit    = 20
	iqShowcaseModelsTimeout  = 3 * time.Second
	iqShowcaseModelsCacheTTL = 5 * time.Minute
)

// IQShowcaseItemInput is what an administrator sends. A field that is absent
// keeps its value on an update and takes the default on a create, so a group
// and a model are enough to start a monitor.
type IQShowcaseItemInput struct {
	Title           *string `json:"title"`
	GroupID         *int64  `json:"group_id"`
	APIKeyID        *int64  `json:"api_key_id"`
	Protocol        *string `json:"protocol"`
	Model           *string `json:"model"`
	Prompt          *string `json:"prompt"`
	UseGlobalPrompt *bool   `json:"use_global_prompt"`
	ReasoningEffort *string `json:"reasoning_effort"`
	MaxOutputTokens *int    `json:"max_output_tokens"`
	SVGEnabled      *bool   `json:"svg_enabled"`
	IntervalMinutes *int    `json:"interval_minutes"`
	MaxCards        *int    `json:"max_cards"`
	Enabled         *bool   `json:"enabled"`
	Public          *bool   `json:"public"`
	SortOrder       *int    `json:"sort_order"`

	LogicEnabled         *bool  `json:"logic_enabled"`
	LogicSetID           *int64 `json:"logic_set_id"`
	LogicIntervalMinutes *int   `json:"logic_interval_minutes"`

	AlertLowEnabled     *bool    `json:"alert_low_enabled"`
	AlertInvalidEnabled *bool    `json:"alert_invalid_enabled"`
	AlertThreshold      *float64 `json:"alert_threshold"`
	AlertLowRounds      *int     `json:"alert_low_rounds"`
	AlertInvalidRounds  *int     `json:"alert_invalid_rounds"`
}

func newIQShowcaseItem() *IQShowcaseItem {
	return &IQShowcaseItem{SVGEnabled: true, IntervalMinutes: iqShowcaseDefaultInterval, MaxCards: iqShowcaseDefaultMaxCards,
		Enabled: true, Public: true, LogicEnabled: true, LogicIntervalMinutes: iqShowcaseDefaultInterval,
		AlertInvalidEnabled: true, AlertThreshold: 0.7, AlertLowRounds: 2, AlertInvalidRounds: 3}
}

func setIf[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// apply writes the input over item and reports whether the item follows the
// site-wide prompt afterwards. created tells a new item from an edited one.
func (in *IQShowcaseItemInput) apply(item *IQShowcaseItem, created bool) (globalPrompt bool) {
	oldPrompt := item.Prompt
	setIf(&item.Title, in.Title)
	setIf(&item.GroupID, in.GroupID)
	if in.APIKeyID != nil {
		id := *in.APIKeyID
		item.APIKeyID = &id
	}
	setIf(&item.Protocol, in.Protocol)
	setIf(&item.Model, in.Model)
	setIf(&item.Prompt, in.Prompt)
	setIf(&item.ReasoningEffort, in.ReasoningEffort)
	setIf(&item.MaxOutputTokens, in.MaxOutputTokens)
	setIf(&item.SVGEnabled, in.SVGEnabled)
	setIf(&item.IntervalMinutes, in.IntervalMinutes)
	setIf(&item.MaxCards, in.MaxCards)
	setIf(&item.Enabled, in.Enabled)
	setIf(&item.Public, in.Public)
	setIf(&item.SortOrder, in.SortOrder)
	setIf(&item.LogicEnabled, in.LogicEnabled)
	setIf(&item.LogicSetID, in.LogicSetID)
	setIf(&item.LogicIntervalMinutes, in.LogicIntervalMinutes)
	setIf(&item.AlertLowEnabled, in.AlertLowEnabled)
	setIf(&item.AlertInvalidEnabled, in.AlertInvalidEnabled)
	setIf(&item.AlertThreshold, in.AlertThreshold)
	setIf(&item.AlertLowRounds, in.AlertLowRounds)
	setIf(&item.AlertInvalidRounds, in.AlertInvalidRounds)
	switch {
	case in.UseGlobalPrompt != nil:
		return *in.UseGlobalPrompt
	case created:
		return strings.TrimSpace(item.Prompt) == ""
	default:
		return item.PromptRev != nil && item.Prompt == oldPrompt
	}
}

// IQShowcaseChange says what an edit touches.
type IQShowcaseChange struct {
	Drawing     bool // the drawing's output may differ: new config_rev
	Measurement bool // the score measures something else: new logic_rev
	Alert       bool // alerts count anew: new alert_rev
}

func CompareIQShowcaseItems(a, b *IQShowcaseItem) IQShowcaseChange {
	target := a.GroupID != b.GroupID || !equalPtr(a.APIKeyID, b.APIKeyID) || a.Protocol != b.Protocol || a.Model != b.Model ||
		a.ReasoningEffort != b.ReasoningEffort || a.MaxOutputTokens != b.MaxOutputTokens
	return IQShowcaseChange{
		Drawing:     target || a.Prompt != b.Prompt || !equalPtr(a.PromptRev, b.PromptRev),
		Measurement: target || a.LogicSetID != b.LogicSetID,
		Alert: a.Enabled != b.Enabled || a.LogicEnabled != b.LogicEnabled || a.AlertLowEnabled != b.AlertLowEnabled ||
			a.AlertInvalidEnabled != b.AlertInvalidEnabled || a.AlertThreshold != b.AlertThreshold ||
			a.AlertLowRounds != b.AlertLowRounds || a.AlertInvalidRounds != b.AlertInvalidRounds,
	}
}

func sameIQShowcaseTarget(a, b *IQShowcaseItem) bool {
	return a.GroupID == b.GroupID && equalPtr(a.APIKeyID, b.APIKeyID)
}

func equalPtr[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// normalizeIQShowcaseItem checks everything that needs no database.
func normalizeIQShowcaseItem(item *IQShowcaseItem, globalPrompt bool) error {
	item.Model = strings.TrimSpace(item.Model)
	if item.Model == "" || len(item.Model) > 200 {
		return iqShowcaseBadRequest("IQ_SHOWCASE_MODEL_INVALID", "model is required and at most 200 characters")
	}
	item.Title = strings.TrimSpace(item.Title)
	if item.Title == "" {
		item.Title = item.Model
		if r := []rune(item.Title); len(r) > 100 {
			item.Title = string(r[:100])
		}
	}
	if utf8.RuneCountInString(item.Title) > 100 {
		return iqShowcaseBadRequest("IQ_SHOWCASE_TITLE_INVALID", "title is at most 100 characters")
	}
	switch item.Protocol {
	case IQShowcaseProtocolOpenAIResponses, IQShowcaseProtocolOpenAIChat,
		IQShowcaseProtocolAnthropicMessages, IQShowcaseProtocolGemini:
	default:
		return iqShowcaseBadRequest("IQ_SHOWCASE_PROTOCOL_INVALID", "unknown protocol %q", item.Protocol)
	}
	if !globalPrompt && (strings.TrimSpace(item.Prompt) == "" || len(item.Prompt) > iqShowcaseMaxPromptBytes) {
		return iqShowcaseBadRequest("IQ_SHOWCASE_PROMPT_INVALID", "prompt is required and at most %d bytes", iqShowcaseMaxPromptBytes)
	}
	item.ReasoningEffort = strings.ToLower(strings.TrimSpace(item.ReasoningEffort))
	if !iqShowcaseReasoningEfforts[item.ReasoningEffort] {
		return iqShowcaseBadRequest("IQ_SHOWCASE_REASONING_INVALID", "unknown reasoning effort %q", item.ReasoningEffort)
	}
	if item.MaxOutputTokens < 0 || item.MaxOutputTokens > iqShowcaseMaxOutputTokensCap {
		return iqShowcaseBadRequest("IQ_SHOWCASE_MAX_TOKENS_INVALID", "max_output_tokens must be 0..%d", iqShowcaseMaxOutputTokensCap)
	}
	if item.IntervalMinutes < 1 || item.IntervalMinutes > iqShowcaseMaxInterval {
		return iqShowcaseBadRequest("IQ_SHOWCASE_INTERVAL_INVALID", "the drawing interval must be 1..%d minutes", iqShowcaseMaxInterval)
	}
	if item.LogicIntervalMinutes < iqShowcaseMinLogicInterval || item.LogicIntervalMinutes > iqShowcaseMaxLogicInterval {
		return iqShowcaseBadRequest("IQ_SHOWCASE_INTERVAL_INVALID", "the logic interval must be %d..%d minutes", iqShowcaseMinLogicInterval, iqShowcaseMaxLogicInterval)
	}
	if item.MaxCards < 1 || item.MaxCards > iqShowcaseMaxMaxCards {
		return iqShowcaseBadRequest("IQ_SHOWCASE_MAX_CARDS_INVALID", "max_cards must be 1..%d", iqShowcaseMaxMaxCards)
	}
	if item.LogicSetID < 0 {
		return iqShowcaseBadRequest("IQ_SHOWCASE_SET_INVALID", "unknown question set")
	}
	if !(item.AlertThreshold > 0 && item.AlertThreshold <= 1) {
		return iqShowcaseBadRequest("IQ_SHOWCASE_ALERT_INVALID", "alert_threshold must be above 0 and at most 1")
	}
	if item.AlertLowRounds < 1 || item.AlertLowRounds > 100 || item.AlertInvalidRounds < 1 || item.AlertInvalidRounds > 100 {
		return iqShowcaseBadRequest("IQ_SHOWCASE_ALERT_INVALID", "alert rounds must be 1..100")
	}
	return nil
}

// checkRefs validates the group, key and question set of next. References
// that do not change are left alone, so an item whose key went away can still
// be edited; the runner checks them before every round. A new or moved item
// without a chosen key gets the administrator's monitor key.
func (s *IQShowcaseService) checkRefs(ctx context.Context, adminID int64, old, next *IQShowcaseItem, keyGiven bool) error {
	moved := old == nil || old.GroupID != next.GroupID
	if moved {
		group, err := s.repo.GetGroup(ctx, next.GroupID)
		if err != nil {
			return err
		}
		if group == nil {
			return iqShowcaseBadRequest("IQ_SHOWCASE_GROUP_NOT_FOUND", "group %d does not exist", next.GroupID)
		}
	}
	if next.LogicSetID > 0 && (old == nil || old.LogicSetID != next.LogicSetID) {
		if _, err := s.repo.GetLogicSet(ctx, next.LogicSetID); err != nil {
			if errors.Is(err, ErrIQProbeSetNotFound) {
				return iqShowcaseBadRequest("IQ_SHOWCASE_SET_INVALID", "the question set does not exist")
			}
			return err
		}
	}
	if moved && !keyGiven {
		id, err := s.monitorKey(ctx, adminID, next.GroupID)
		if err != nil {
			return err
		}
		next.APIKeyID = &id
		return nil
	}
	if !moved && equalPtr(old.APIKeyID, next.APIKeyID) {
		return nil
	}
	var key *IQShowcaseRunKey
	if next.APIKeyID != nil {
		var err error
		if key, err = s.repo.GetRunKey(ctx, *next.APIKeyID); err != nil {
			return err
		}
	}
	if problem := IQShowcaseKeyProblem(key, next.GroupID, s.now()); problem != "" {
		return iqShowcaseBadRequest("IQ_SHOWCASE_KEY_INVALID", "the API key cannot be used: %s", iqShowcaseKeyProblemText[problem])
	}
	return nil
}

func defaultIQShowcaseProtocol(platform string) string {
	switch platform {
	case PlatformAnthropic:
		return IQShowcaseProtocolAnthropicMessages
	case PlatformGemini, PlatformAntigravity:
		return IQShowcaseProtocolGemini
	default:
		return IQShowcaseProtocolOpenAIResponses
	}
}

func (s *IQShowcaseService) CreateItem(ctx context.Context, adminID int64, in *IQShowcaseItemInput) (*IQShowcaseItem, error) {
	item := newIQShowcaseItem()
	globalPrompt := in.apply(item, true)
	if item.Protocol == "" {
		group, err := s.repo.GetGroup(ctx, item.GroupID)
		if err != nil {
			return nil, err
		}
		if group == nil {
			return nil, iqShowcaseBadRequest("IQ_SHOWCASE_GROUP_NOT_FOUND", "group %d does not exist", item.GroupID)
		}
		item.Protocol = defaultIQShowcaseProtocol(group.Platform)
	}
	if err := normalizeIQShowcaseItem(item, globalPrompt); err != nil {
		return nil, err
	}
	// Last, because it may create a key.
	if err := s.checkRefs(ctx, adminID, nil, item, in.APIKeyID != nil); err != nil {
		return nil, err
	}
	return s.repo.CreateItem(ctx, item, globalPrompt)
}

func (s *IQShowcaseService) UpdateItem(ctx context.Context, adminID, id int64, in *IQShowcaseItemInput) (*IQShowcaseItem, error) {
	old, err := s.repo.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	next := *old
	if err := normalizeIQShowcaseItem(&next, in.apply(&next, false)); err != nil {
		return nil, err
	}
	if err := s.checkRefs(ctx, adminID, old, &next, in.APIKeyID != nil); err != nil {
		return nil, err
	}
	keyChanged := !equalPtr(old.APIKeyID, next.APIKeyID)
	return s.repo.UpdateItem(ctx, id, func(cur *IQShowcaseItem) (*IQShowcaseItem, bool, error) {
		// The row may have changed since it was checked; only what was sent
		// goes over it. The group and key were checked as a pair, so they
		// must not be laid over a pair someone else has set since.
		locked := *cur
		globalPrompt := in.apply(cur, false)
		if keyChanged {
			cur.APIKeyID = next.APIKeyID
		}
		if !sameIQShowcaseTarget(cur, &locked) && !sameIQShowcaseTarget(old, &locked) {
			return nil, false, ErrIQShowcaseItemChanged
		}
		return cur, globalPrompt, normalizeIQShowcaseItem(cur, globalPrompt)
	})
}

// SetEnabled switches an item on or off without validating the rest of it,
// so an item whose key or group has gone away can still be stopped.
func (s *IQShowcaseService) SetEnabled(ctx context.Context, id int64, enabled bool) (*IQShowcaseItem, error) {
	return s.repo.UpdateItem(ctx, id, func(cur *IQShowcaseItem) (*IQShowcaseItem, bool, error) {
		cur.Enabled = enabled
		return cur, cur.PromptRev != nil, nil
	})
}

// SetPublic shows an item to users or hides it from them.
func (s *IQShowcaseService) SetPublic(ctx context.Context, id int64, public bool) (*IQShowcaseItem, error) {
	return s.repo.UpdateItem(ctx, id, func(cur *IQShowcaseItem) (*IQShowcaseItem, bool, error) {
		cur.Public = public
		return cur, cur.PromptRev != nil, nil
	})
}

func (s *IQShowcaseService) DeleteItem(ctx context.Context, id int64) error {
	return s.repo.DeleteItem(ctx, id)
}

// IQShowcaseAdminItem is an item with what its current measurement shows.
type IQShowcaseAdminItem struct {
	*IQShowcaseItem
	Score            *float64               `json:"score"`
	ScoreAt          *time.Time             `json:"score_at"`
	Trend            []IQShowcaseTrendPoint `json:"trend"`
	LogicStatus      string                 `json:"logic_status"`
	LogicMessage     string                 `json:"logic_message"`
	LogicAt          *time.Time             `json:"logic_at"`
	LogicRunID       int64                  `json:"logic_run_id"`
	LogicSetName     string                 `json:"logic_set_name"`
	LogicSetRevision int                    `json:"logic_set_revision"`
	QuestionCount    int                    `json:"question_count"`
	Suggestion       *IQShowcaseSuggestion  `json:"suggestion"`

	// Overview only.
	Cards  []*IQShowcaseAdminCard    `json:"cards,omitempty"`
	Routes []*IQShowcaseRouteSummary `json:"routes,omitempty"`
}

func (s *IQShowcaseService) ListItems(ctx context.Context) ([]*IQShowcaseAdminItem, error) {
	items, err := s.repo.ListItems(ctx)
	if err != nil {
		return nil, err
	}
	snaps, err := s.repo.ListLogicSnapshots(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]*IQShowcaseAdminItem, 0, len(items))
	for _, it := range items {
		row := &IQShowcaseAdminItem{IQShowcaseItem: it, Trend: []IQShowcaseTrendPoint{}}
		snap := snaps[it.ID]
		if snap == nil {
			snap = &IQShowcaseLogicSnapshot{}
		}
		row.Trend = append(row.Trend, snap.Trend...)
		if len(snap.Scores) > 0 {
			score := snap.Scores[0]
			row.Score, row.ScoreAt = &score, snap.LastScoreAt
		}
		row.LogicStatus, row.LogicMessage, row.LogicAt, row.LogicRunID = snap.LastStatus, snap.LastMessage, snap.LastRunAt, snap.LastRunID
		row.LogicSetName, row.LogicSetRevision, row.QuestionCount = snap.SetName, snap.SetRevision, snap.QuestionCount
		row.Suggestion = suggestIQShowcaseThreshold(snap.Scores)
		out = append(out, row)
	}
	return out, nil
}

// Overview is ListItems plus the latest drawings and the routes of the latest
// round of every item.
func (s *IQShowcaseService) Overview(ctx context.Context) ([]*IQShowcaseAdminItem, error) {
	items, err := s.ListItems(ctx)
	if err != nil {
		return nil, err
	}
	cards, err := s.repo.ListRecentCards(ctx, iqShowcaseOverviewCards)
	if err != nil {
		return nil, err
	}
	var runs []int64
	for _, it := range items {
		if it.LogicRunID > 0 {
			runs = append(runs, it.LogicRunID)
		}
	}
	routes, err := s.repo.RunRoutes(ctx, runs)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		it.Cards, it.Routes = cards[it.ID], routes[it.LogicRunID]
	}
	return items, nil
}

func (s *IQShowcaseService) ListResults(ctx context.Context, itemID int64, success *bool, limit int) ([]*IQShowcaseResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if _, err := s.repo.GetItem(ctx, itemID); err != nil {
		return nil, err
	}
	return s.repo.ListResults(ctx, itemID, success, limit)
}

func (s *IQShowcaseService) ListKeyOptions(ctx context.Context, groupID int64) ([]*IQShowcaseKeyOption, error) {
	if groupID <= 0 {
		return nil, infraerrors.BadRequest("IQ_SHOWCASE_GROUP_REQUIRED", "group_id is required")
	}
	return s.repo.ListKeyOptions(ctx, groupID)
}

// AdminCardSVGs returns SVGs whether or not users can see them.
func (s *IQShowcaseService) AdminCardSVGs(ctx context.Context, ids []int64) ([]*IQShowcaseCardSVG, error) {
	return s.cardSVGs(ctx, ids, false)
}

func (s *IQShowcaseService) ListRuns(ctx context.Context, f IQShowcaseRunFilter) ([]*IQShowcaseRun, int64, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 20
	}
	return s.repo.ListRuns(ctx, f)
}

func (s *IQShowcaseService) ListAnswers(ctx context.Context, runID int64) ([]*IQShowcaseAnswer, error) {
	return s.repo.ListAnswers(ctx, runID)
}

// ---- prompts ----

func (s *IQShowcaseService) ListPrompts(ctx context.Context) ([]*IQShowcasePrompt, error) {
	return s.repo.ListPrompts(ctx)
}

// SavePrompt makes a new site-wide prompt version.
func (s *IQShowcaseService) SavePrompt(ctx context.Context, prompt string) (*IQShowcasePrompt, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || len(prompt) > iqShowcaseMaxPromptBytes {
		return nil, iqShowcaseBadRequest("IQ_SHOWCASE_PROMPT_INVALID", "prompt is required and at most %d bytes", iqShowcaseMaxPromptBytes)
	}
	return s.repo.SavePrompt(ctx, prompt)
}

func (s *IQShowcaseService) ResetPrompt(ctx context.Context) (*IQShowcasePrompt, error) {
	return s.repo.SavePrompt(ctx, IQShowcaseDefaultPrompt)
}

// ---- models ----

type iqShowcaseModelCache struct {
	mu      sync.Mutex
	entries map[int64]iqShowcaseModelEntry
}

type iqShowcaseModelEntry struct {
	at     time.Time
	models []*IQShowcaseModelUsage
}

// IQShowcaseModels are the models users of a group asked for lately.
type IQShowcaseModels struct {
	Models  []*IQShowcaseModelUsage `json:"models"`
	Warning string                  `json:"warning,omitempty"`
}

// TopModels suggests models for a group. It only helps to fill in a form, so
// a slow or failed query answers with an empty list instead of an error.
func (s *IQShowcaseService) TopModels(ctx context.Context, groupID int64) (*IQShowcaseModels, error) {
	if groupID <= 0 {
		return nil, infraerrors.BadRequest("IQ_SHOWCASE_GROUP_REQUIRED", "group_id is required")
	}
	now := s.now()
	s.models.mu.Lock()
	entry, ok := s.models.entries[groupID]
	s.models.mu.Unlock()
	if ok && now.Sub(entry.at) < iqShowcaseModelsCacheTTL {
		return &IQShowcaseModels{Models: entry.models}, nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, iqShowcaseModelsTimeout)
	defer cancel()
	models, err := s.repo.TopModels(queryCtx, groupID, now.Add(-iqShowcaseModelsSince), iqShowcaseModelsLimit)
	if err != nil {
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] top models of group %d: %v", groupID, err)
		return &IQShowcaseModels{Models: []*IQShowcaseModelUsage{}, Warning: "unavailable"}, nil
	}
	s.models.mu.Lock()
	if s.models.entries == nil {
		s.models.entries = map[int64]iqShowcaseModelEntry{}
	}
	s.models.entries[groupID] = iqShowcaseModelEntry{at: now, models: models}
	s.models.mu.Unlock()
	return &IQShowcaseModels{Models: models}, nil
}
