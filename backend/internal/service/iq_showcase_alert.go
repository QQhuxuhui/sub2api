package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

const (
	// IQShowcaseTrendRounds is how many rounds the score chart shows.
	IQShowcaseTrendRounds = 24
	// IQShowcaseSuggestMaxRounds is how many scores a suggested threshold
	// looks at; it needs at least iqShowcaseSuggestMinRounds.
	IQShowcaseSuggestMaxRounds = 30
	iqShowcaseSuggestMinRounds = 10

	iqShowcaseSuggestCollecting = "collecting"
	iqShowcaseSuggestTooLow     = "baseline_too_low"
	iqShowcaseSuggestReady      = "ready"
)

// IQShowcaseMeasureVer names what a round measured. Streaks and alert state
// only carry over between rounds of the same version.
func IQShowcaseMeasureVer(run *IQShowcaseRun) string {
	return fmt.Sprintf("%d:%d:%d", run.LogicRev, run.SetID, run.SetRevision)
}

// nextIQShowcaseAlert advances an item's alert state by one finished round
// and queues at most one mail. Low score and invalid rounds are separate
// alerts with their own switch. Skipped rounds change nothing, and neither
// does a manual round of a stopped item.
func nextIQShowcaseAlert(it *IQShowcaseItem, run *IQShowcaseRun) *IQShowcaseAlertUpdate {
	if !it.Enabled || !it.LogicEnabled {
		return nil
	}
	if run.Status != IQProbeRunInvalid && (run.Status != IQProbeRunScored || run.Score == nil) {
		return nil
	}
	u := &IQShowcaseAlertUpdate{StateVer: IQShowcaseMeasureVer(run), ConsecutiveLow: it.ConsecutiveLow,
		ConsecutiveInvalid: it.ConsecutiveInvalid, State: it.AlertState}
	if it.LogicStateVer != u.StateVer {
		u.ConsecutiveLow, u.ConsecutiveInvalid, u.State = 0, 0, IQProbeAlertOK
		u.ClearPending = it.AlertPendingKind != ""
	}
	told := it.AlertTold && it.LogicStateVer == u.StateVer
	passed := false
	if run.Status == IQProbeRunScored {
		u.ConsecutiveInvalid = 0
		if it.AlertLowEnabled && *run.Score < it.AlertThreshold {
			u.ConsecutiveLow++
		} else {
			u.ConsecutiveLow, passed = 0, true
		}
	} else {
		u.ConsecutiveLow = 0
		u.ConsecutiveInvalid++
	}
	kind := ""
	switch {
	case it.AlertLowEnabled && u.ConsecutiveLow >= it.AlertLowRounds && u.State != IQProbeAlertLow:
		kind = IQProbeAlertLow
	case it.AlertInvalidEnabled && u.ConsecutiveInvalid >= it.AlertInvalidRounds && u.State != IQProbeAlertInvalid:
		kind = IQProbeAlertInvalid
	case passed && u.State != IQProbeAlertOK:
		u.State = IQProbeAlertOK
		// Recovered before anyone was told: say neither. A mail that is just
		// being sent makes up for it in FinishAlert.
		if !told {
			u.ClearPending = it.AlertPendingKind != ""
			return u
		}
		u.Kind, u.Body = IQProbeAlertOK, iqShowcaseAlertMail(it, run, u, IQProbeAlertOK)
		return u
	}
	if kind != "" {
		u.State, u.Kind, u.Body = kind, kind, iqShowcaseAlertMail(it, run, u, kind)
	}
	return u
}

// iqShowcaseMail is how a queued mail is stored.
type iqShowcaseMail struct {
	Subject string `json:"subject"`
	HTML    string `json:"html"`
	// Recovered follows a problem that was over before its mail arrived.
	Recovered *iqShowcaseMail `json:"recovered,omitempty"`
}

func iqShowcaseAlertMail(it *IQShowcaseItem, run *IQShowcaseRun, u *IQShowcaseAlertUpdate, kind string) string {
	target := strings.Join(strings.Fields(fmt.Sprintf("%s / 分组 #%d / %s", it.Title, it.GroupID, run.Model)), " ")
	var label, headline string
	switch kind {
	case IQProbeAlertLow:
		label = "得分偏低"
		headline = fmt.Sprintf("连续 %d 轮得分低于 %.0f 分，本轮 %.0f 分。", u.ConsecutiveLow, it.AlertThreshold*100, *run.Score*100)
	case IQProbeAlertInvalid:
		label = "连续无效"
		headline = fmt.Sprintf("连续 %d 轮无法评分。", u.ConsecutiveInvalid)
	default:
		label = "已恢复"
		headline = fmt.Sprintf("本轮 %.0f 分，已恢复正常。", *run.Score*100)
	}
	body := fmt.Sprintf(`<p>%s</p><ul><li>监控：%s</li><li>题组：%s</li><li>本轮：答对 %d / 答错 %d / 格式不合规 %d / 请求失败 %d</li><li>时间：%s</li></ul>`,
		headline, html.EscapeString(target), html.EscapeString(run.SetName),
		run.CorrectCount, run.WrongCount, run.FormatErrorCount, run.ErrorCount, run.StartedAt.Format(time.RFC3339))
	if run.Message != "" {
		body += "<p>" + html.EscapeString(run.Message) + "</p>"
	}
	mail := iqShowcaseMail{Subject: "[智力监测] " + label + ": " + target, HTML: body}
	if kind != IQProbeAlertOK {
		mail.Recovered = &iqShowcaseMail{Subject: "[智力监测] 已恢复: " + target,
			HTML: fmt.Sprintf(`<p>最新一轮已恢复正常。</p><ul><li>监控：%s</li></ul>`, html.EscapeString(target))}
	}
	out, _ := json.Marshal(mail)
	return string(out)
}

// SendPendingAlerts sends the queued mails that are due. A failed one stays
// queued with a growing delay and is given up after a day.
func (s *IQShowcaseService) SendPendingAlerts(ctx context.Context) error {
	alerts, err := s.repo.ClaimPendingAlerts(ctx)
	if err != nil {
		return err
	}
	for _, a := range alerts {
		// The mails before this one may have taken a while.
		current, err := s.repo.AlertStillPending(ctx, a.ItemID, a.QueuedAt)
		if err != nil {
			return err
		}
		if !current {
			continue
		}
		var mail iqShowcaseMail
		if err := json.Unmarshal([]byte(a.Body), &mail); err != nil || a.Expired {
			logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d alert mail given up after %d attempts", a.ItemID, a.Attempts-1)
			if err := s.repo.FinishAlert(ctx, a, false, ""); err != nil {
				return err
			}
			continue
		}
		if err := s.sendMail(ctx, mail.Subject, mail.HTML); err != nil {
			logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d alert mail attempt %d: %v", a.ItemID, a.Attempts, err)
			continue
		}
		recovered := ""
		if mail.Recovered != nil {
			raw, _ := json.Marshal(mail.Recovered)
			recovered = string(raw)
		}
		if err := s.finishDelivered(ctx, a, recovered); err != nil {
			return err
		}
	}
	return nil
}

// finishDelivered records a sent mail even when sending used up ctx.
func (s *IQShowcaseService) finishDelivered(ctx context.Context, a *IQShowcasePendingAlert, recovered string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.repo.FinishAlert(ctx, a, true, recovered)
}

// IQShowcaseSuggestion is the low-score threshold the recent rounds suggest.
type IQShowcaseSuggestion struct {
	Rounds    int      `json:"rounds"`
	Needed    int      `json:"needed"`
	Threshold *float64 `json:"threshold"`
	Note      string   `json:"note"`
}

// suggestIQShowcaseThreshold is the median of the recent scores minus ten
// points: normal variation stays quiet, a drop does not.
func suggestIQShowcaseThreshold(scores []float64) *IQShowcaseSuggestion {
	out := &IQShowcaseSuggestion{Rounds: len(scores), Needed: iqShowcaseSuggestMinRounds, Note: iqShowcaseSuggestCollecting}
	if len(scores) < iqShowcaseSuggestMinRounds {
		return out
	}
	sorted := slices.Clone(scores)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	median := sorted[mid]
	if len(sorted)%2 == 0 {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	points := math.Floor(median*100+1e-6) - 10
	if points <= 0 {
		out.Note = iqShowcaseSuggestTooLow
		return out
	}
	threshold := points / 100
	out.Threshold, out.Note = &threshold, iqShowcaseSuggestReady
	return out
}

// IQShowcaseAdoptRequest carries the versions the admin saw, so a threshold
// is never taken from other rounds than those on screen.
type IQShowcaseAdoptRequest struct {
	LogicRev    int `json:"logic_rev"`
	SetRevision int `json:"set_revision"`
	AlertRev    int `json:"alert_rev"`
}

// AdoptThreshold switches the low-score alert on with the suggested threshold.
func (s *IQShowcaseService) AdoptThreshold(ctx context.Context, id int64, req IQShowcaseAdoptRequest) (*IQShowcaseItem, error) {
	return s.repo.AdoptThreshold(ctx, id, func(it *IQShowcaseItem, setRevision int, scores []float64) (float64, error) {
		suggestion := suggestIQShowcaseThreshold(scores)
		if it.LogicRev != req.LogicRev || setRevision != req.SetRevision || it.AlertRev != req.AlertRev || suggestion.Threshold == nil {
			return 0, ErrIQShowcaseSuggestionStale
		}
		return *suggestion.Threshold, nil
	})
}
