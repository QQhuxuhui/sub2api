package service

import (
	"context"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// IQ showcase protocols: which gateway endpoint a probe calls.
const (
	IQShowcaseProtocolOpenAIResponses   = "openai_responses"
	IQShowcaseProtocolOpenAIChat        = "openai_chat"
	IQShowcaseProtocolAnthropicMessages = "anthropic_messages"
	IQShowcaseProtocolGemini            = "gemini"
)

// The two checks of an item. They share the group's single running slot.
const (
	IQShowcaseCheckSVG   = "svg"
	IQShowcaseCheckLogic = "logic"
)

// Whether the account and rule behind a request are known yet.
const (
	IQShowcaseRoutePending  = "pending"
	IQShowcaseRouteResolved = "resolved"
	IQShowcaseRouteUnknown  = "unknown"
)

var (
	ErrIQShowcaseDisabled        = infraerrors.NotFound("IQ_SHOWCASE_DISABLED", "iq showcase is not enabled")
	ErrIQShowcaseItemNotFound    = infraerrors.NotFound("IQ_SHOWCASE_ITEM_NOT_FOUND", "showcase item not found")
	ErrIQShowcaseRunNotFound     = infraerrors.NotFound("IQ_SHOWCASE_RUN_NOT_FOUND", "showcase round not found")
	ErrIQShowcaseItemBusy        = infraerrors.Conflict("IQ_SHOWCASE_ITEM_BUSY", "another probe of this group is running")
	ErrIQShowcaseNoSlot          = infraerrors.TooManyRequests("IQ_SHOWCASE_NO_SLOT", "too many showcase probes are running, try again later")
	ErrIQShowcaseNotReady        = infraerrors.ServiceUnavailable("IQ_SHOWCASE_NOT_READY", "still initializing, try again in a minute")
	ErrIQShowcaseItemChanged     = infraerrors.Conflict("IQ_SHOWCASE_ITEM_CHANGED", "the group or key of the item was just changed, refresh and try again")
	ErrIQShowcaseSuggestionStale = infraerrors.Conflict("IQ_SHOWCASE_SUGGESTION_STALE", "the item or its questions changed, refresh and try again")
)

// IQShowcaseItem is one admin-configured group monitor: a model of a group,
// probed on a schedule with an administrator's API key through the real
// gateway, by drawing (svg) and by answering a question set (logic).
type IQShowcaseItem struct {
	ID              int64  `json:"id"`
	Title           string `json:"title"`
	GroupID         int64  `json:"group_id"`
	APIKeyID        *int64 `json:"api_key_id"`
	Protocol        string `json:"protocol"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	// Prompt is always the full text to draw; PromptRev says which site-wide
	// version it is, nil for a custom prompt.
	Prompt          string    `json:"prompt"`
	PromptRev       *int      `json:"prompt_rev"`
	SVGEnabled      bool      `json:"svg_enabled"`
	IntervalMinutes int       `json:"interval_minutes"`
	NextRunAt       time.Time `json:"next_run_at"`
	MaxCards        int       `json:"max_cards"`
	Enabled         bool      `json:"enabled"`
	Public          bool      `json:"public"`
	SortOrder       int       `json:"sort_order"`
	ConfigRev       int       `json:"config_rev"`

	LogicEnabled bool `json:"logic_enabled"`
	// LogicSetID 0 is the built-in set.
	LogicSetID           int64     `json:"logic_set_id"`
	LogicIntervalMinutes int       `json:"logic_interval_minutes"`
	LogicNextRunAt       time.Time `json:"logic_next_run_at"`
	// LogicRev goes up whenever what is measured changes. Rounds of another
	// rev are history: they never count for the score, trend or suggestion.
	LogicRev int `json:"logic_rev"`
	// LogicStateVer is the measurement (IQShowcaseMeasureVer) the streaks and
	// alert state belong to.
	LogicStateVer string `json:"-"`

	AlertLowEnabled     bool    `json:"alert_low_enabled"`
	AlertInvalidEnabled bool    `json:"alert_invalid_enabled"`
	AlertThreshold      float64 `json:"alert_threshold"`
	AlertLowRounds      int     `json:"alert_low_rounds"`
	AlertInvalidRounds  int     `json:"alert_invalid_rounds"`
	AlertState          string  `json:"alert_state"`
	AlertRev            int     `json:"alert_rev"`
	ConsecutiveLow      int     `json:"consecutive_low"`
	ConsecutiveInvalid  int     `json:"consecutive_invalid"`
	AlertPendingKind    string  `json:"-"`
	AlertTold           bool    `json:"-"` // a problem mail may have arrived since the last recovery mail

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// System is only set on the copies built for one logic question.
	System string `json:"-"`

	// Joined for the admin list. The key itself never leaves the server.
	GroupName     string `json:"group_name"`
	GroupPlatform string `json:"group_platform"`
	APIKeyName    string `json:"api_key_name"`
	APIKeyMasked  string `json:"api_key_masked"`
	// KeyProblem is empty for a usable key, else a code (iqShowcaseKeyProblem).
	KeyProblem string `json:"key_problem"`
	// RunningCheck is the check running right now, "" when idle.
	RunningCheck string `json:"running_check"`
	// Latest drawing of the current group and config.
	LastResultAt   *time.Time `json:"last_result_at"`
	LastSuccess    *bool      `json:"last_success"`
	LastError      string     `json:"last_error"`
	SuccessCards   int        `json:"success_cards"`
	RecentFailures int        `json:"recent_failures"`
}

// IQShowcaseRoute is how one request travelled: the account that served it
// and the intent rule that picked it. Admin-only.
type IQShowcaseRoute struct {
	RequestedAt *time.Time `json:"requested_at,omitempty"`
	RequestID   string     `json:"request_id"`
	AccountID   *int64     `json:"account_id"`
	AccountName string     `json:"account_name"`
	IntentRule  string     `json:"intent_rule"`
	RouteState  string     `json:"route_state"`
}

// IQShowcaseRouteSummary is the requests of one round that travelled alike.
type IQShowcaseRouteSummary struct {
	AccountID   *int64 `json:"account_id"`
	AccountName string `json:"account_name"`
	Rule        string `json:"rule"`
	State       string `json:"state"`
	Count       int    `json:"count"`
}

// IQShowcaseResult is one drawing. Failed ones are admin-only.
type IQShowcaseResult struct {
	ID         int64     `json:"id"`
	ItemID     int64     `json:"item_id"`
	ConfigRev  int       `json:"config_rev"`
	PromptRev  *int      `json:"prompt_rev"`
	GroupID    int64     `json:"group_id"`
	APIKeyID   *int64    `json:"-"`
	Model      string    `json:"model"`
	Success    bool      `json:"success"`
	SVG        string    `json:"svg,omitempty"`
	Error      string    `json:"error,omitempty"`
	HTTPStatus int       `json:"http_status"`
	LatencyMs  int       `json:"latency_ms"`
	CreatedAt  time.Time `json:"created_at"`
	IQShowcaseRoute
}

// IQShowcaseRun is one finished round of logic questions, with a snapshot of
// what it measured.
type IQShowcaseRun struct {
	ID               int64                     `json:"id"`
	ItemID           int64                     `json:"item_id"`
	GroupID          int64                     `json:"group_id"`
	APIKeyID         *int64                    `json:"-"`
	Protocol         string                    `json:"protocol"`
	Model            string                    `json:"model"`
	ReasoningEffort  string                    `json:"reasoning_effort"`
	MaxOutputTokens  int                       `json:"max_output_tokens"`
	SetID            int64                     `json:"set_id"`
	SetName          string                    `json:"set_name"`
	SetRevision      int                       `json:"set_revision"`
	LogicRev         int                       `json:"logic_rev"`
	AlertRev         int                       `json:"-"`
	Trigger          string                    `json:"trigger"`
	Status           string                    `json:"status"`
	Score            *float64                  `json:"score"`
	TotalCount       int                       `json:"total_count"`
	CorrectCount     int                       `json:"correct_count"`
	WrongCount       int                       `json:"wrong_count"`
	FormatErrorCount int                       `json:"format_error_count"`
	ErrorCount       int                       `json:"error_count"`
	EarnedWeight     float64                   `json:"earned_weight"`
	TotalWeight      float64                   `json:"total_weight"`
	InputTokens      int64                     `json:"input_tokens"`
	OutputTokens     int64                     `json:"output_tokens"`
	Message          string                    `json:"message"`
	Routes           []*IQShowcaseRouteSummary `json:"routes"`
	StartedAt        time.Time                 `json:"started_at"`
	FinishedAt       time.Time                 `json:"finished_at"`

	ItemTitle string `json:"item_title"`
	GroupName string `json:"group_name"`
}

type IQShowcaseAnswer struct {
	ID              int64     `json:"id"`
	RunID           int64     `json:"run_id"`
	QuestionID      int64     `json:"question_id"`
	QuestionTitle   string    `json:"question_title"`
	ExpectedAnswer  string    `json:"expected_answer"`
	JudgeType       string    `json:"judge_type"`
	Weight          float64   `json:"weight"`
	Verdict         string    `json:"verdict"`
	ExtractedAnswer string    `json:"extracted_answer"`
	ResponseText    string    `json:"response_text"`
	ErrorMessage    string    `json:"error_message"`
	HTTPStatus      int       `json:"http_status"`
	ResponseModel   string    `json:"response_model"`
	InputTokens     int64     `json:"input_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	ReasoningTokens int64     `json:"reasoning_tokens"`
	LatencyMs       int64     `json:"latency_ms"`
	FirstTokenMs    int64     `json:"first_token_ms"`
	CreatedAt       time.Time `json:"created_at"`
	IQShowcaseRoute
}

// IQShowcaseLogicSet is the question set an item resolves to.
type IQShowcaseLogicSet struct {
	ID        int64
	Name      string
	Revision  int
	Questions []*IQProbeQuestion // enabled only, in order
}

// IQShowcaseTrendPoint is one scored or invalid (nil score) round.
type IQShowcaseTrendPoint struct {
	At    time.Time `json:"at"`
	Score *float64  `json:"score"`
}

// IQShowcaseLogicSnapshot is what the current measurement of an item shows:
// only rounds of the current logic_rev and set revision.
type IQShowcaseLogicSnapshot struct {
	SetID         int64
	SetName       string
	SetRevision   int
	QuestionCount int
	Trend         []IQShowcaseTrendPoint // oldest first
	Scores        []float64              // newest first, at most iqShowcaseSuggestMaxRounds
	LastScoreAt   *time.Time
	LastRunID     int64
	LastRunAt     *time.Time
	LastStatus    string
	LastMessage   string
}

// IQShowcaseAlertUpdate is what a round does to an item's alert state.
// Kind "" sends nothing new; ClearPending drops a mail that was not sent yet.
type IQShowcaseAlertUpdate struct {
	StateVer           string
	ConsecutiveLow     int
	ConsecutiveInvalid int
	State              string
	Kind               string
	Body               string
	ClearPending       bool
}

// IQShowcasePendingAlert is one attempt to send an item's queued mail.
type IQShowcasePendingAlert struct {
	Token    string // names this attempt; its outcome only counts while it is current
	ItemID   int64
	Kind     string
	Body     string
	To       []string // who still has to get it; nil means everyone
	Attempts int
	QueuedAt time.Time
	Expired  bool // too old and already dropped; not to be sent
	WasTold  bool // a problem mail may have arrived before this attempt
}

// IQShowcaseDue is one check whose time has come.
type IQShowcaseDue struct {
	ItemID int64
	Check  string
}

// IQShowcaseLease identifies a running probe: the group it occupies (as of
// the claim, whatever the item is edited to meanwhile) and its token.
type IQShowcaseLease struct {
	GroupID int64
	ItemID  int64
	Token   string
}

// IQShowcaseKeyOption is what the admin picker sees of an API key.
type IQShowcaseKeyOption struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Masked    string `json:"masked"`
	Status    string `json:"status"`
	UserEmail string `json:"user_email"`
}

// IQShowcaseRunKey is the key as the runner needs it. Key is plaintext and
// must only ever go into the outgoing request header.
type IQShowcaseRunKey struct {
	Key        string
	GroupID    *int64
	Status     string
	ExpiresAt  *time.Time
	Quota      float64
	QuotaUsed  float64
	UserRole   string
	UserStatus string
}

// IQShowcaseGroupInfo is the group as the admin form and runner need it.
type IQShowcaseGroupInfo struct {
	ID       int64
	Name     string
	Platform string
}

// IQShowcaseCardMeta is a drawing without its SVG. Error and the route are
// only filled for administrators.
type IQShowcaseCardMeta struct {
	ID        int64     `json:"id"`
	Model     string    `json:"model"`
	PromptRev *int      `json:"prompt_rev"`
	CreatedAt time.Time `json:"created_at"`
}

type IQShowcaseAdminCard struct {
	IQShowcaseCardMeta
	Success     bool   `json:"success"`
	Error       string `json:"error,omitempty"`
	AccountName string `json:"account_name"`
	IntentRule  string `json:"intent_rule"`
	RouteState  string `json:"route_state"`
}

// What a user may learn about a check: whether it works, never why not.
const (
	IQShowcaseStateNormal   = "normal"
	IQShowcaseStateAbnormal = "abnormal"
	IQShowcaseStateIdle     = "idle"
)

type IQShowcaseUserItem struct {
	ID         int64                  `json:"id"`
	Title      string                 `json:"title"`
	Model      string                 `json:"model"`
	Score      *float64               `json:"score"`
	ScoreAt    *time.Time             `json:"score_at"`
	Trend      []IQShowcaseTrendPoint `json:"trend"`
	LogicState string                 `json:"logic_state"`
	SVGState   string                 `json:"svg_state"`
	Cards      []*IQShowcaseCardMeta  `json:"cards"`
}

type IQShowcaseUserGroup struct {
	GroupID   int64                 `json:"group_id"`
	GroupName string                `json:"group_name"`
	Items     []*IQShowcaseUserItem `json:"items"`
}

// IQShowcaseUserView is the whole user page, without SVG bodies.
type IQShowcaseUserView struct {
	Groups           []*IQShowcaseUserGroup `json:"groups"`
	PromptRev        int                    `json:"prompt_rev"`
	CurrentPromptRev int                    `json:"current_prompt_rev"`
	PromptRevs       []int                  `json:"prompt_revs"`
}

type IQShowcaseCardSVG struct {
	ID  int64  `json:"id"`
	SVG string `json:"svg"`

	GroupID int64            `json:"-"`
	Access  IQShowcaseAccess `json:"-"`
}

// IQShowcaseAccess says who may see a group on the user page.
type IQShowcaseAccess string

const (
	IQShowcaseAccessAll          IQShowcaseAccess = "all"
	IQShowcaseAccessGranted      IQShowcaseAccess = "granted"      // exclusive: users it was granted to
	IQShowcaseAccessSubscription IQShowcaseAccess = "subscription" // users with an active subscription, nobody else
)

// IQShowcaseVisibleItem is one row of the user view query: an enabled, public
// item of a live group.
type IQShowcaseVisibleItem struct {
	ID           int64
	Title        string
	Model        string
	GroupID      int64
	GroupName    string
	Access       IQShowcaseAccess
	MaxCards     int
	LogicEnabled bool
	SVGEnabled   bool
	LastDrawing  *bool // latest drawing of the current config, nil when none
}

type IQShowcasePrompt struct {
	Rev       int       `json:"rev"`
	Prompt    string    `json:"prompt"`
	CreatedAt time.Time `json:"created_at"`
}

type IQShowcaseModelUsage struct {
	Model    string `json:"model"`
	Requests int64  `json:"requests"`
}

type IQShowcaseRunFilter struct {
	ItemID   int64
	Status   string
	Page     int
	PageSize int
}

type IQShowcaseRepository interface {
	ListItems(ctx context.Context) ([]*IQShowcaseItem, error)
	GetItem(ctx context.Context, id int64) (*IQShowcaseItem, error)
	// CreateItem and UpdateItem take the prompt lock first, so an item that
	// follows the site-wide prompt can never be left on an outdated version.
	// globalPrompt fills in the current one.
	CreateItem(ctx context.Context, item *IQShowcaseItem, globalPrompt bool) (*IQShowcaseItem, error)
	// UpdateItem locks the row, lets edit turn the row as it is now into the
	// wanted one, and works out from the two which revs go up and which state
	// starts over. Cards of another group or beyond max_cards are pruned.
	UpdateItem(ctx context.Context, id int64, edit func(current *IQShowcaseItem) (next *IQShowcaseItem, globalPrompt bool, err error)) (*IQShowcaseItem, error)
	DeleteItem(ctx context.Context, id int64) error

	GetGroup(ctx context.Context, id int64) (*IQShowcaseGroupInfo, error)
	GetRunKey(ctx context.Context, id int64) (*IQShowcaseRunKey, error)
	// ListKeyOptions lists the group's keys that belong to administrators.
	ListKeyOptions(ctx context.Context, groupID int64) ([]*IQShowcaseKeyOption, error)
	// WithMonitorKey runs create under a lock unique to (userID, groupID),
	// unless that user already has a usable key of that name in the group.
	WithMonitorKey(ctx context.Context, userID, groupID int64, name string, create func(ctx context.Context) (int64, error)) (int64, error)

	// ListDue returns the earliest due check of every group that is free.
	ListDue(ctx context.Context, limit int) ([]IQShowcaseDue, error)
	// ClaimItem occupies the item's group for one check. due=true requires the
	// check to be enabled and due and moves its schedule on; due=false (manual
	// run) leaves it alone. Returns nil when the group is busy or it is not due.
	ClaimItem(ctx context.Context, id int64, check, token string, lease time.Duration, due bool) (*IQShowcaseItem, error)
	// RenewLease reports false once the lease is lost or the item is gone.
	RenewLease(ctx context.Context, l IQShowcaseLease, lease time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, l IQShowcaseLease) error
	// CompleteRound stores a drawing and releases the lease, but only while the
	// lease is still held. Returns false when it was lost or the item is gone.
	CompleteRound(ctx context.Context, l IQShowcaseLease, result *IQShowcaseResult) (bool, error)
	// CompleteLogicRound does the same for a round of questions. advance turns
	// the locked item into its next alert state; it is only called when the
	// item, its questions and its alert settings are still those of the round.
	CompleteLogicRound(ctx context.Context, l IQShowcaseLease, run *IQShowcaseRun, answers []*IQShowcaseAnswer, advance func(item *IQShowcaseItem) *IQShowcaseAlertUpdate) (bool, error)

	// GetLogicSet reads a set (0 = built-in) with its enabled questions in one
	// snapshot, so the revision always matches the questions.
	GetLogicSet(ctx context.Context, setID int64) (*IQShowcaseLogicSet, error)
	// ListLogicSnapshots covers the given items, or all when ids is nil.
	ListLogicSnapshots(ctx context.Context, ids []int64) (map[int64]*IQShowcaseLogicSnapshot, error)
	// AdoptThreshold switches the low alert on in one transaction: decide sees
	// the locked item and the scores of the current measurement.
	AdoptThreshold(ctx context.Context, id int64, decide func(item *IQShowcaseItem, setRevision int, scores []float64) (float64, error)) (*IQShowcaseItem, error)
	ListRuns(ctx context.Context, filter IQShowcaseRunFilter) ([]*IQShowcaseRun, int64, error)
	ListAnswers(ctx context.Context, runID int64) ([]*IQShowcaseAnswer, error)
	// RunRoutes sums up the routes of the given rounds from their answers.
	RunRoutes(ctx context.Context, runIDs []int64) (map[int64][]*IQShowcaseRouteSummary, error)

	ListResults(ctx context.Context, itemID int64, success *bool, limit int) ([]*IQShowcaseResult, error)
	ListRecentCards(ctx context.Context, limit int) (map[int64][]*IQShowcaseAdminCard, error)
	ListVisibleItems(ctx context.Context) ([]*IQShowcaseVisibleItem, error)
	// ListCardMeta returns success cards of the item's group: up to limit of
	// the given prompt version plus up to limit custom ones, newest first.
	ListCardMeta(ctx context.Context, itemID, groupID int64, promptRev, limit int) ([]*IQShowcaseCardMeta, error)
	// ListCardPromptRevs returns the site-wide versions the items have cards of.
	ListCardPromptRevs(ctx context.Context, itemIDs []int64) ([]int, error)
	// GetCardSVGs returns success cards; publicOnly leaves out what no user may see.
	GetCardSVGs(ctx context.Context, ids []int64, publicOnly bool) ([]*IQShowcaseCardSVG, error)

	ListPrompts(ctx context.Context) ([]*IQShowcasePrompt, error)
	// SavePrompt adds a version and moves every item that follows the
	// site-wide prompt to it. Saving the current text again adds nothing.
	SavePrompt(ctx context.Context, prompt string) (*IQShowcasePrompt, error)
	TopModels(ctx context.Context, groupID int64, since time.Time, limit int) ([]*IQShowcaseModelUsage, error)

	// ResolveRoutes fills in accounts and rules of recent requests.
	ResolveRoutes(ctx context.Context) error
	// NextAlert starts sending the next due alert mail (nil = none is due). An
	// item has at most one send in progress until lease runs out. A problem
	// counts as told from here on, so that its recovery is reported even if the
	// process dies meanwhile. SettleAlert ends the attempt: delivered means
	// somebody got the mail, left names those who did not.
	NextAlert(ctx context.Context, token string, lease time.Duration) (*IQShowcasePendingAlert, error)
	SettleAlert(ctx context.Context, a *IQShowcasePendingAlert, delivered bool, left []string) error

	// Seed makes sure the built-in set and a site-wide prompt exist, and
	// repairs what an older image may have edited without knowing the new
	// columns. Safe to repeat.
	Seed(ctx context.Context, set *IQProbeQuestionSet, questions []*IQProbeQuestion, prompt string) error
	// Maintenance prunes old failures, answers, rounds and stray cards.
	Maintenance(ctx context.Context, failRetention, answerRetention, runRetention time.Duration) error
}
