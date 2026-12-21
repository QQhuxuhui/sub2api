package service

import (
	"fmt"
	"math"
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
