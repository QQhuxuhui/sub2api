package domain

import "time"

// IntentRule sends requests classified as one intent to specific accounts.
// The accounts may belong to any group: intent routing is bound to the group a
// request arrives on, but its targets are plain account IDs.
type IntentRule struct {
	// Name is the label the classifier model answers with. Unique per router.
	Name string `json:"name"`
	// Description tells the classifier model when this intent applies. A rule
	// without one is matched by its keywords only.
	Description string `json:"description"`
	// Keywords route a request to this rule without asking the classifier:
	// any one of them appearing in the user's latest message is a match
	// (case-insensitive substring). Checked on every turn, before the model.
	Keywords   []string `json:"keywords,omitempty"`
	AccountIDs []int64  `json:"account_ids"`
	// APIKeyID, when set, replaces AccountIDs: a matched request is scheduled
	// among the accounts of the group this platform API key belongs to, by
	// that group's ordinary scheduling. The key is only a pointer to the
	// group; it is never billed. A rule has either AccountIDs or APIKeyID.
	APIKeyID int64 `json:"api_key_id,omitempty"`
	Enabled  bool  `json:"enabled"`
}

// HasTarget reports whether the rule names somewhere to route to.
func (r IntentRule) HasTarget() bool {
	return len(r.AccountIDs) > 0 || r.APIKeyID > 0
}

const (
	// IntentClassifierProtocolOpenAIChat posts to {base}/v1/chat/completions.
	IntentClassifierProtocolOpenAIChat = "openai_chat"
	// IntentClassifierProtocolGemini posts to {base}/v1beta/models/{model}:generateContent.
	IntentClassifierProtocolGemini = "gemini"
)

const (
	// IntentJevScopeAll asks Jev about every eligible request of the group.
	IntentJevScopeAll = "all"
	// IntentJevScopeListed asks only for the listed users and API keys.
	IntentJevScopeListed = "listed"
)

// IntentJevAPIKey is an API key Jev is narrowed to. UserID is filled in by
// the server from the key itself.
type IntentJevAPIKey struct {
	ID     int64 `json:"id"`
	UserID int64 `json:"user_id"`
}

// IntentJevConfig sends keyword misses to TypeSafe Jev, which judges whether a
// request is a test of the model itself (benchmark puzzle, fingerprinting
// question, drawing benchmark, connectivity check) rather than real work. A
// request judged a probe is routed like a keyword hit of Rule. The API key is
// stored separately and never part of this document.
type IntentJevConfig struct {
	Enabled bool `json:"enabled"`
	// Rule names the rule whose accounts serve requests judged to be probes.
	Rule string `json:"rule"`
	// Threshold is the probe probability (0-1) at or above which a request
	// counts as a probe.
	Threshold float64 `json:"threshold"`
	// MaxTurns limits the check to short conversations: probes are one-shot,
	// coding sessions carry dozens of items and are never sent.
	MaxTurns  int    `json:"max_turns"`
	TimeoutMS int    `json:"timeout_ms"`
	Model     string `json:"model"`
	// Scope is IntentJevScopeAll or IntentJevScopeListed. A listed scope
	// covers the listed users — all their API keys, or only the ones in
	// APIKeys when any of theirs are listed there.
	Scope   string            `json:"scope"`
	UserIDs []int64           `json:"user_ids"`
	APIKeys []IntentJevAPIKey `json:"api_keys"`
	// SamplePercent (1-100) of the eligible requests are sent to Jev; the rest
	// are scheduled as a keyword miss without asking, to cap the cost.
	SamplePercent int `json:"sample_percent"`

	// HealthEnabled asks Jev a second question on the same call: is this a
	// liveness/health check (sub2api's channel monitor, "hi", "reply OK", a
	// trivial sum) rather than a test of the model's intelligence? Requests
	// at or above HealthThreshold go to HealthRule, or — when it is empty —
	// to the group's ordinary scheduling, instead of the probe rule.
	HealthEnabled   bool    `json:"health_enabled"`
	HealthThreshold float64 `json:"health_threshold"`
	HealthRule      string  `json:"health_rule"`

	// TimelyEnabled asks Jev, on the same call, whether answering needs current
	// real-world information that may have changed since the model was trained.
	// Requests at or above TimelyThreshold go to TimelyRule. Health checks and
	// probes are decided first; this only applies to what they leave.
	TimelyEnabled   bool    `json:"timely_enabled"`
	TimelyThreshold float64 `json:"timely_threshold"`
	TimelyRule      string  `json:"timely_rule"`

	// AnimEnabled asks Jev, on the same call, whether the message asks for a
	// standalone code-made animation or video showcase. Requests at or above
	// AnimThreshold go to AnimRule; health checks and probes are decided
	// first. A conversation's opening request is asked this question alone
	// even when it is longer than MaxTurns.
	AnimEnabled   bool    `json:"anim_enabled"`
	AnimThreshold float64 `json:"anim_threshold"`
	AnimRule      string  `json:"anim_rule"`

	// ConfirmKeywords are rule keywords that only route when Jev rates the
	// message at or above ConfirmThreshold: short words such as "svg" that
	// also turn up in real work. With Jev failing or off they route as usual.
	ConfirmKeywords  []string `json:"confirm_keywords"`
	ConfirmThreshold float64  `json:"confirm_threshold"`

	// BalanceUSD is the account balance the admin read off the TypeSafe
	// console at BalanceSetAt (Jev has no balance API); spending recorded
	// since then is subtracted to estimate what is left. Set by the server.
	BalanceUSD   float64    `json:"balance_usd"`
	BalanceSetAt *time.Time `json:"balance_set_at,omitempty"`
	// LowBalanceUSD flags the estimate on the admin page; it never switches
	// Jev off — a real 402 does. nil (never set) means the default; 0 is a
	// real setting that turns the alert off.
	LowBalanceUSD *float64 `json:"low_balance_usd"`

	// Set by the server when Jev answered with an account-level error (key,
	// payment, region) and was switched off; cleared when an admin enables
	// Jev again.
	AutoDisabledStatus int        `json:"auto_disabled_status,omitempty"`
	AutoDisabledDetail string     `json:"auto_disabled_detail,omitempty"`
	AutoDisabledAt     *time.Time `json:"auto_disabled_at,omitempty"`

	// Revision is a random token the server draws on every save and every
	// switch-off. A switch-off applies only to the revision the failing call
	// was made under; being random, a revision is never reused — not by a
	// router deleted and created again, not by two saves racing each other.
	Revision string `json:"revision"`
}

// MonitorProbeAnswerConfig answers sub2api channel-monitor challenges (a fixed
// arithmetic question) by program instead of a model, for the requests in
// scope. It is independent of the group's intent router.
type MonitorProbeAnswerConfig struct {
	Enabled bool `json:"enabled"`
	// Scope is IntentJevScopeAll or IntentJevScopeListed, with UserIDs and
	// APIKeys meaning what they mean for Jev.
	Scope   string            `json:"scope"`
	UserIDs []int64           `json:"user_ids"`
	APIKeys []IntentJevAPIKey `json:"api_keys"`
}

// Values of OpenAIStreamPreludeConfig.StandardOpening besides empty.
const (
	StreamPreludeStandardListed = "listed"
	StreamPreludeStandardAll    = "all"
)

// OpenAIStreamPreludeConfig sends a protocol-neutral first event on OpenAI
// streaming requests in scope as soon as the request is known to be servable,
// so a downstream that times the first byte sees it at once. The real upstream
// output follows unchanged. Independent of the group's intent router.
type OpenAIStreamPreludeConfig struct {
	Enabled bool `json:"enabled"`
	// The early event goes out at a random moment this many milliseconds
	// after the request arrived, unless real output or an error came first.
	DelayMinMs int `json:"delay_min_ms"`
	DelayMaxMs int `json:"delay_max_ms"`
	// SizeDelayMaxMs is added on top in proportion to the request's size, in
	// full from about 100k input tokens on: a real first token comes later
	// for a longer input. Nil means the default; 0 turns it off.
	SizeDelayMaxMs *int `json:"size_delay_max_ms,omitempty"`
	// ResponsesEvent is the type of the early Responses event; empty means
	// the default.
	ResponsesEvent string `json:"responses_event,omitempty"`
	// Scope is IntentJevScopeAll or IntentJevScopeListed, with UserIDs and
	// APIKeys meaning what they mean for Jev.
	Scope   string            `json:"scope"`
	UserIDs []int64           `json:"user_ids"`
	APIKeys []IntentJevAPIKey `json:"api_keys"`
	// ExcludeUserIDs and ExcludeAPIKeys take requests out of scope "all": a
	// listed user without listed keys means all of that user's keys. They are
	// kept, but not used, while Scope is "listed".
	ExcludeUserIDs []int64           `json:"exclude_user_ids,omitempty"`
	ExcludeAPIKeys []IntentJevAPIKey `json:"exclude_api_keys,omitempty"`
	// StandardOpening opens a Responses stream with response.created and
	// response.in_progress of our own before the early event, for requests
	// whose response cannot be continued (store false): empty is off,
	// StreamPreludeStandardListed uses it for the listed users (with scope
	// "all" the exclusion list, which then no longer excludes them on
	// Responses), StreamPreludeStandardAll for everyone who gets the event.
	StandardOpening string `json:"standard_opening,omitempty"`
}
