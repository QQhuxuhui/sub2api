package service

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Reach floor of the exit simulation: a group may set the least share of a
// request's total input that counts as reachable (reach_floor, percent; 0 =
// off). A request whose history / static prefix / parent response gives less
// (a session's first request, a sub-agent's first turn) is raised to it; the
// gap table and the strength then apply as usual. It lets a group show a high
// overall hit rate that the history alone cannot reach.

// OpenAICacheExitReasonReachFloor: the reachable value was raised to the
// group's reach floor.
const OpenAICacheExitReasonReachFloor = "reach_floor"

func validateOpenAICacheExitSimReachFloor(field string, v float64) error {
	if !openAICacheExitSimValidRatio(v) {
		return fmt.Errorf("%s: must be within 0..100", field)
	}
	return nil
}

// reachFloorOf is a group's reach floor in percent (0 = none).
func (c OpenAICacheExitSimConfig) reachFloorOf(groupID int64) float64 {
	if g, ok := c.groupConf(groupID); ok {
		return g.ReachFloor
	}
	return 0
}

// applyReachFloor raises the decision's reachable value to the group's floor.
// A failed session read keeps its reason (it still floors at the upstream).
func (p *OpenAIExitCacheSimPlan) applyReachFloor(d *openAICacheExitSimDecision, total int) {
	if p == nil || d == nil || total <= 0 {
		return
	}
	floor := p.Config.reachFloorOf(p.GroupID)
	if floor <= 0 {
		return
	}
	want := int(math.Floor(float64(total) * math.Min(floor, 100) / 100))
	if want <= d.Reachable {
		return
	}
	d.Reachable = want
	if d.Reason != OpenAICacheExitReasonRedisFail {
		d.Reason = OpenAICacheExitReasonReachFloor
	}
}

// OpenAICacheOpsFloorMinPrompt is the least prompt the exit simulation shows
// cache reads for (the reach floor estimate counts only such requests).
const OpenAICacheOpsFloorMinPrompt = openAICacheSimMinPromptTokens

// OpenAICacheOpsFloorBase is what a reach floor can raise in one group: the
// prompts and shown cache reads of Responses text requests at or above the
// minimum prompt, without the "off" exceptions.
type OpenAICacheOpsFloorBase struct {
	Prompt int64
	Shown  int64
}

// OpenAICacheOpsFloorRepository reads the floor base (optional: without it
// the estimate leaves the floor out).
type OpenAICacheOpsFloorRepository interface {
	GetOpenAICacheOpsFloorBase(ctx context.Context, groupID int64, start, end time.Time, opts OpenAICacheOpsBinsOptions) (OpenAICacheOpsFloorBase, error)
}

// opsReachFloorDelta raises the estimate's change of shown cache reads so the
// requests a floor can raise reach at least floor% × the draft's average gap
// ratio. delta is the change estimated without the floor.
func (s *OpenAICacheStatsService) opsReachFloorDelta(ctx context.Context, repo OpenAICacheOpsRepository, draft OpenAICacheOpsDraft, start, end time.Time, opts OpenAICacheOpsBinsOptions, newRatios []float64, delta float64) (float64, error) {
	if draft.ReachFloor <= 0 {
		return delta, nil
	}
	fr, ok := repo.(OpenAICacheOpsFloorRepository)
	if !ok {
		return delta, nil
	}
	key := "floor:" + start.Format(time.RFC3339) + ":" + strconv.FormatInt(draft.GroupID, 10) + ":" + opts.cacheKey()
	base, err := openAICacheOpsCached(key, openAICacheOpsBinsTTL, func() (OpenAICacheOpsFloorBase, error) {
		return fr.GetOpenAICacheOpsFloorBase(ctx, draft.GroupID, start, end, opts)
	})
	if err != nil {
		return delta, err
	}
	if lb := opsReachFloorShown(base.Prompt, draft.ReachFloor, opsGapAverage(newRatios)); lb > float64(base.Shown)+delta {
		return lb - float64(base.Shown), nil
	}
	return delta, nil
}

// opsReachFloorShown is the estimate's lower bound of shown cache reads under a
// reach floor: every eligible prompt reaches at least floor%, kept at the
// draft's average gap ratio.
func opsReachFloorShown(prompt int64, floor, avgRatio float64) float64 {
	if floor <= 0 || prompt <= 0 {
		return 0
	}
	return float64(prompt) * math.Min(floor, 100) / 100 * avgRatio / 100
}

// opsGapAverage is the mean of a ratio list without its last entry (the
// unknown-gap ratio), as the "reach" estimate weighs the gap rows.
func opsGapAverage(ratios []float64) float64 {
	if len(ratios) <= 1 {
		return 0
	}
	var sum float64
	for _, r := range ratios[:len(ratios)-1] {
		sum += r
	}
	return sum / float64(len(ratios)-1)
}
