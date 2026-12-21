package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Operator page for the exit cache simulation: per-group hit rates, a
// what-if estimate for a draft strength, and session continuity. Read-only;
// saving goes through the exit-sim setting.

const (
	openAICacheOpsDefaultHours = 24
	openAICacheOpsMaxHours     = 24 * 7
	openAICacheOpsCacheTTL     = time.Minute
	openAICacheOpsBinsTTL      = 5 * time.Minute
	// openAICacheOpsBigPrompt: a prompt this large showing no cache is the
	// kind of request a customer notices.
	OpenAICacheOpsBigPrompt = 4096
)

// OpenAICacheOpsGroupRow is one (group, hour) aggregate.
type OpenAICacheOpsGroupRow struct {
	GroupID   int64
	Hour      time.Time
	Requests  int64
	Prompt    int64 // input + cache reads + cache writes
	Shown     int64 // cache reads shown and billed
	Raw       int64 // upstream cache reads
	Revenue   float64
	ZeroBig   int64 // prompts ≥ OpenAICacheOpsBigPrompt shown with no cache
	BigPrompt int64
}

// OpenAICacheOpsBin: lifted requests (shown above the upstream) whose shown
// share of the reachable cache reads falls in one permille bin.
type OpenAICacheOpsBin struct {
	Permille int
	Shown    int64
	Reach    int64
}

// OpenAICacheOpsBinsOptions narrows the estimate's requests.
type OpenAICacheOpsBinsOptions struct {
	// IncludeAll: bin every request with a reachable value (the simulated
	// value stands, also below the upstream); false: only lifted requests.
	IncludeAll bool
	// ExcludeUsers / ExcludeAccounts: requests whose shown value is the
	// upstream's whatever the strength ("off" exceptions); sorted, distinct.
	ExcludeUsers    []int64
	ExcludeAccounts []int64
}

// cacheKey identifies the options in the bins cache.
func (o OpenAICacheOpsBinsOptions) cacheKey() string {
	ids := func(v []int64) string {
		parts := make([]string, len(v))
		for i, id := range v {
			parts[i] = strconv.FormatInt(id, 10)
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprintf("all=%t:u=%s:a=%s", o.IncludeAll, ids(o.ExcludeUsers), ids(o.ExcludeAccounts))
}

// opsBinsOptions is the estimate's options under a configuration.
func (c OpenAICacheExitSimConfig) opsBinsOptions() OpenAICacheOpsBinsOptions {
	opts := OpenAICacheOpsBinsOptions{IncludeAll: !c.upstreamFloorOn()}
	users := map[int64]struct{}{}
	accounts := map[int64]struct{}{}
	for _, o := range c.Overrides {
		if o.Mode != OpenAICacheExitModeOff {
			continue
		}
		switch o.Kind {
		case OpenAICacheExitOverrideUser:
			users[o.ID] = struct{}{}
		case OpenAICacheExitOverrideAccount:
			accounts[o.ID] = struct{}{}
		}
	}
	sorted := func(m map[int64]struct{}) []int64 {
		out := make([]int64, 0, len(m))
		for id := range m {
			out = append(out, id)
		}
		sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
		return out
	}
	opts.ExcludeUsers = sorted(users)
	opts.ExcludeAccounts = sorted(accounts)
	return opts
}

// OpenAICacheOpsBins is what the estimate needs for one group.
type OpenAICacheOpsBins struct {
	Bins []OpenAICacheOpsBin
	// Over every request with a reachable value: their shown, upstream and
	// reachable cache reads.
	ReachShown int64
	ReachRaw   int64
	Reach      int64
	// Unit: revenue per shown cache token moved back to full input price
	// (shown-weighted; 0 when unknown).
	Unit float64
}

// OpenAICacheOpsHealth is session continuity for consecutive requests of the
// same session (under 5 minutes apart, prompts ≥ 1024).
type OpenAICacheOpsHealth struct {
	Pairs int64 `json:"pairs"`
	// Cliff: the previous request showed over half cached, this one under 10%.
	Cliff int64 `json:"cliff"`
	// Drop: this request's cached share is over 20 points below the previous one's.
	Drop int64 `json:"drop"`
}

// OpenAICacheOpsRepository reads usage_logs for the operator page.
type OpenAICacheOpsRepository interface {
	ListOpenAICacheOpsGroups(ctx context.Context, start, end time.Time) ([]OpenAICacheOpsGroupRow, error)
	ListOpenAICacheOpsBins(ctx context.Context, groupID int64, start, end time.Time, opts OpenAICacheOpsBinsOptions) (OpenAICacheOpsBins, error)
	GetOpenAICacheOpsHealth(ctx context.Context, groupID int64, start, end time.Time) (OpenAICacheOpsHealth, error)
	// ListOpenAICacheOpsNames: active OpenAI groups, and the names of users and accounts.
	ListOpenAICacheOpsNames(ctx context.Context, userIDs, accountIDs []int64) (groups map[int64]string, users map[int64]string, accounts map[int64]string, err error)
}

// ErrOpenAICacheOpsUnavailable: the repository does not support the page.
var ErrOpenAICacheOpsUnavailable = errors.New("openai cache ops unavailable")

// OpenAICacheOpsGroup is one group card.
type OpenAICacheOpsGroup struct {
	GroupID    int64                   `json:"group_id"`
	Name       string                  `json:"name"`
	Enabled    bool                    `json:"enabled"`
	Level      int                     `json:"level"`
	Custom     []OpenAICacheExitSimGap `json:"custom_gap_ratios"`
	ReachFloor float64                 `json:"reach_floor"`
	Requests   int64                   `json:"requests"`
	Rate       *float64                `json:"rate"`
	RawRate    *float64                `json:"raw_rate"`
	Revenue    float64                 `json:"revenue"`
	ZeroBigPct *float64                `json:"zero_big_pct"`
	// Spark: hourly shown rate, oldest first (nil = no traffic that hour).
	Spark []*float64 `json:"spark"`
}

// OpenAICacheOpsOverride is an exception with its display name.
type OpenAICacheOpsOverride struct {
	OpenAICacheExitSimOverride
	Name string `json:"name"`
}

// OpenAICacheOpsOverview is the page's data.
type OpenAICacheOpsOverview struct {
	Hours     int                      `json:"hours"`
	Groups    []OpenAICacheOpsGroup    `json:"groups"`
	Overrides []OpenAICacheOpsOverride `json:"overrides"`
	Config    OpenAICacheExitSimConfig `json:"config"`
}

// OpenAICacheOpsDraft is a group's unsaved settings.
type OpenAICacheOpsDraft struct {
	GroupID   int64                   `json:"group_id"`
	Enabled   bool                    `json:"enabled"`
	Level     int                     `json:"level"`
	GapRatios []OpenAICacheExitSimGap `json:"gap_ratios"`
	// ReachFloor: the draft's reach floor, percent (0 = none).
	ReachFloor float64 `json:"reach_floor"`
}

// OpenAICacheOpsEstimate is the what-if for a draft.
type OpenAICacheOpsEstimate struct {
	Curve        []OpenAICacheExitSimGap `json:"curve"`
	UnknownRatio float64                 `json:"unknown_ratio"`
	Rate         *float64                `json:"rate"`
	EstRate      *float64                `json:"est_rate"`
	Revenue      float64                 `json:"revenue"`
	EstRevenue   *float64                `json:"est_revenue"`
	// Basis: "scaled" (enabled now: lifted requests rescaled), "reach" (not
	// enabled now: reachable reads × the draft's average ratio), "off" (the
	// draft turns the group off: the old rules apply, no estimate), "none"
	// (no traffic).
	Basis string `json:"basis"`
}

type openAICacheOpsCacheEntry struct {
	at   time.Time
	data any
}

var openAICacheOpsCache = struct {
	mu sync.Mutex
	m  map[string]openAICacheOpsCacheEntry
}{m: map[string]openAICacheOpsCacheEntry{}}

func openAICacheOpsCached[T any](key string, ttl time.Duration, load func() (T, error)) (T, error) {
	openAICacheOpsCache.mu.Lock()
	if e, ok := openAICacheOpsCache.m[key]; ok && time.Since(e.at) < ttl {
		openAICacheOpsCache.mu.Unlock()
		if v, ok := e.data.(T); ok {
			return v, nil
		}
	} else {
		openAICacheOpsCache.mu.Unlock()
	}
	v, err := load()
	if err != nil {
		return v, err
	}
	openAICacheOpsCache.mu.Lock()
	for k, e := range openAICacheOpsCache.m {
		if time.Since(e.at) > openAICacheOpsBinsTTL {
			delete(openAICacheOpsCache.m, k)
		}
	}
	openAICacheOpsCache.m[key] = openAICacheOpsCacheEntry{at: time.Now(), data: v}
	openAICacheOpsCache.mu.Unlock()
	return v, nil
}

// NormalizeOpenAICacheOpsHours clamps the window.
func NormalizeOpenAICacheOpsHours(h int) int {
	if h <= 0 {
		return openAICacheOpsDefaultHours
	}
	return min(h, openAICacheOpsMaxHours)
}

func (s *OpenAICacheStatsService) opsRepo() (OpenAICacheOpsRepository, bool) {
	if s == nil || s.repo == nil {
		return nil, false
	}
	r, ok := s.repo.(OpenAICacheOpsRepository)
	return r, ok
}

func (s *OpenAICacheStatsService) opsNow() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func openAICacheOpsPct(num, den int64) *float64 {
	if den <= 0 {
		return nil
	}
	v := math.Round(float64(num)*1000/float64(den)) / 10
	return &v
}

func (s *OpenAICacheStatsService) opsGroupRows(ctx context.Context, repo OpenAICacheOpsRepository, hours int) ([]OpenAICacheOpsGroupRow, time.Time, error) {
	end := s.opsNow().Truncate(time.Hour).Add(time.Hour)
	start := end.Add(-time.Duration(hours) * time.Hour)
	key := "groups:" + start.Format(time.RFC3339) + ":" + end.Format(time.RFC3339)
	rows, err := openAICacheOpsCached(key, openAICacheOpsCacheTTL, func() ([]OpenAICacheOpsGroupRow, error) {
		return repo.ListOpenAICacheOpsGroups(ctx, start, s.opsNow())
	})
	return rows, start, err
}

// OpsOverview returns the group cards and exceptions.
func (s *OpenAICacheStatsService) OpsOverview(ctx context.Context, cfg OpenAICacheExitSimConfig, hours int) (*OpenAICacheOpsOverview, error) {
	repo, ok := s.opsRepo()
	if !ok {
		return nil, ErrOpenAICacheOpsUnavailable
	}
	hours = NormalizeOpenAICacheOpsHours(hours)
	rows, start, err := s.opsGroupRows(ctx, repo, hours)
	if err != nil {
		return nil, err
	}
	var userIDs, accountIDs []int64
	for _, o := range cfg.Overrides {
		if o.Kind == OpenAICacheExitOverrideUser {
			userIDs = append(userIDs, o.ID)
		} else {
			accountIDs = append(accountIDs, o.ID)
		}
	}
	groupNames, users, accounts, err := repo.ListOpenAICacheOpsNames(ctx, userIDs, accountIDs)
	if err != nil {
		return nil, err
	}

	type agg struct {
		g     OpenAICacheOpsGroupRow
		hours map[int][2]int64
	}
	byGroup := map[int64]*agg{}
	for _, r := range rows {
		a := byGroup[r.GroupID]
		if a == nil {
			a = &agg{hours: map[int][2]int64{}}
			byGroup[r.GroupID] = a
		}
		a.g.Requests += r.Requests
		a.g.Prompt += r.Prompt
		a.g.Shown += r.Shown
		a.g.Raw += r.Raw
		a.g.Revenue += r.Revenue
		a.g.ZeroBig += r.ZeroBig
		a.g.BigPrompt += r.BigPrompt
		idx := int(r.Hour.Sub(start) / time.Hour)
		h := a.hours[idx]
		a.hours[idx] = [2]int64{h[0] + r.Shown, h[1] + r.Prompt}
	}
	ids := map[int64]struct{}{}
	for id := range groupNames {
		ids[id] = struct{}{}
	}
	for id := range byGroup {
		if _, ok := groupNames[id]; ok {
			ids[id] = struct{}{}
		}
	}
	out := &OpenAICacheOpsOverview{Hours: hours, Config: cfg, Groups: []OpenAICacheOpsGroup{}, Overrides: []OpenAICacheOpsOverride{}}
	for id := range ids {
		gid := id
		g := OpenAICacheOpsGroup{GroupID: id, Name: groupNames[id], Enabled: cfg.appliesToGroup(&gid), Level: OpenAICacheExitLevelDefault, Custom: []OpenAICacheExitSimGap{}}
		if conf, ok := cfg.groupConf(id); ok {
			g.Level = conf.Level
			g.ReachFloor = conf.ReachFloor
			if len(conf.GapRatios) > 0 {
				g.Custom = conf.GapRatios
			}
		}
		g.Spark = make([]*float64, hours)
		if a := byGroup[id]; a != nil {
			g.Requests = a.g.Requests
			g.Rate = openAICacheOpsPct(a.g.Shown, a.g.Prompt)
			g.RawRate = openAICacheOpsPct(a.g.Raw, a.g.Prompt)
			g.Revenue = math.Round(a.g.Revenue*100) / 100
			g.ZeroBigPct = openAICacheOpsPct(a.g.ZeroBig, a.g.BigPrompt)
			for i := range g.Spark {
				if h, ok := a.hours[i]; ok {
					g.Spark[i] = openAICacheOpsPct(h[0], h[1])
				}
			}
		}
		out.Groups = append(out.Groups, g)
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		a, b := out.Groups[i], out.Groups[j]
		if a.Enabled != b.Enabled {
			return a.Enabled
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.GroupID < b.GroupID
	})
	for _, o := range cfg.Overrides {
		name := users[o.ID]
		if o.Kind == OpenAICacheExitOverrideAccount {
			name = accounts[o.ID]
		}
		out.Overrides = append(out.Overrides, OpenAICacheOpsOverride{OpenAICacheExitSimOverride: o, Name: name})
	}
	return out, nil
}

// OpsHealth returns session continuity for a group.
func (s *OpenAICacheStatsService) OpsHealth(ctx context.Context, groupID int64, hours int) (OpenAICacheOpsHealth, error) {
	repo, ok := s.opsRepo()
	if !ok {
		return OpenAICacheOpsHealth{}, ErrOpenAICacheOpsUnavailable
	}
	hours = NormalizeOpenAICacheOpsHours(hours)
	end := s.opsNow()
	start := end.Truncate(time.Hour).Add(time.Hour - time.Duration(hours)*time.Hour)
	key := "health:" + start.Format(time.RFC3339) + ":" + strconv.FormatInt(groupID, 10)
	return openAICacheOpsCached(key, openAICacheOpsCacheTTL, func() (OpenAICacheOpsHealth, error) {
		return repo.GetOpenAICacheOpsHealth(ctx, groupID, start, end)
	})
}

// openAICacheOpsRatios lists a table's ratios then the unknown ratio.
func openAICacheOpsRatios(curve []OpenAICacheExitSimGap, unknown float64) []float64 {
	out := make([]float64, 0, len(curve)+1)
	for _, g := range curve {
		out = append(out, g.Ratio)
	}
	return append(out, unknown)
}

// OpsEstimate is the what-if for a draft over the last hours.
func (s *OpenAICacheStatsService) OpsEstimate(ctx context.Context, cfg OpenAICacheExitSimConfig, draft OpenAICacheOpsDraft, hours int) (*OpenAICacheOpsEstimate, error) {
	repo, ok := s.opsRepo()
	if !ok {
		return nil, ErrOpenAICacheOpsUnavailable
	}
	if draft.Level < 0 || draft.Level > 100 {
		return nil, errors.New("level: must be within 0..100")
	}
	if len(draft.GapRatios) > 0 {
		if err := validateOpenAICacheExitSimGapTable("gap_ratios", draft.GapRatios); err != nil {
			return nil, err
		}
	}
	if err := validateOpenAICacheExitSimReachFloor("reach_floor", draft.ReachFloor); err != nil {
		return nil, err
	}
	hours = NormalizeOpenAICacheOpsHours(hours)
	curve, unknown := cfg.OpenAICacheExitSimCurve(draft.GapRatios, draft.Level)
	est := &OpenAICacheOpsEstimate{Curve: curve, UnknownRatio: unknown, Basis: "none"}

	rows, start, err := s.opsGroupRows(ctx, repo, hours)
	if err != nil {
		return nil, err
	}
	var prompt, shown int64
	for _, r := range rows {
		if r.GroupID == draft.GroupID {
			prompt += r.Prompt
			shown += r.Shown
			est.Revenue += r.Revenue
		}
	}
	est.Revenue = math.Round(est.Revenue*100) / 100
	est.Rate = openAICacheOpsPct(shown, prompt)
	if prompt <= 0 {
		return est, nil
	}
	if !draft.Enabled {
		est.Basis = "off"
		return est, nil
	}
	end := start.Add(time.Duration(hours) * time.Hour)
	opts := cfg.opsBinsOptions()
	key := "bins:" + start.Format(time.RFC3339) + ":" + strconv.FormatInt(draft.GroupID, 10) + ":" + opts.cacheKey()
	bins, err := openAICacheOpsCached(key, openAICacheOpsBinsTTL, func() (OpenAICacheOpsBins, error) {
		return repo.ListOpenAICacheOpsBins(ctx, draft.GroupID, start, end, opts)
	})
	if err != nil {
		return nil, err
	}
	newRatios := openAICacheOpsRatios(curve, unknown)
	gid := draft.GroupID
	var delta float64
	if cfg.appliesToGroup(&gid) {
		// Each lifted request kept roughly its gap row's ratio: find the row
		// from its shown share and rescale to the draft's row.
		est.Basis = "scaled"
		oldCurve, oldUnknown := cfg.OpenAICacheExitSimCurve(cfg.tableFor(gid).GapRatios, cfg.levelOf(gid))
		oldRatios := openAICacheOpsRatios(oldCurve, oldUnknown)
		for _, b := range bins.Bins {
			pct := float64(b.Permille) / 10
			best := 0
			for i, r := range oldRatios {
				if math.Abs(r-pct) < math.Abs(oldRatios[best]-pct) {
					best = i
				}
			}
			if oldRatios[best] <= 0 || best >= len(newRatios) {
				continue
			}
			scaled := math.Min(float64(b.Shown)*newRatios[best]/oldRatios[best], float64(b.Reach))
			delta += scaled - float64(b.Shown)
		}
	} else {
		// Not on the exit simulation now: reachable reads × the draft's
		// average ratio (gap rows weighted equally); never below upstream
		// only when upstream_floor is on.
		est.Basis = "reach"
		var sum float64
		for _, r := range newRatios[:len(newRatios)-1] {
			sum += r
		}
		avg := sum / float64(max(len(newRatios)-1, 1))
		lifted := float64(bins.Reach) * avg / 100
		if !opts.IncludeAll {
			lifted = math.Max(float64(bins.ReachRaw), lifted)
		}
		delta = lifted - float64(bins.ReachShown)
	}
	if lb := opsReachFloorShown(prompt, draft.ReachFloor, opsGapAverage(newRatios)); lb > float64(shown)+delta {
		delta = lb - float64(shown)
	}
	estShown := math.Min(math.Max(float64(shown)+delta, 0), float64(prompt))
	r := math.Round(estShown*1000/float64(prompt)) / 10
	est.EstRate = &r
	rev := math.Round((est.Revenue-delta*bins.Unit)*100) / 100
	est.EstRevenue = &rev
	return est, nil
}

// levelOf is a group's stored level (standard when none).
func (c OpenAICacheExitSimConfig) levelOf(groupID int64) int {
	if g, ok := c.groupConf(groupID); ok {
		return g.Level
	}
	return OpenAICacheExitLevelDefault
}
