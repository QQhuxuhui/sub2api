//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type iqShowcaseFixture struct {
	t            *testing.T
	ctx          context.Context
	repo         *iqShowcaseRepository
	probe        service.IQProbeRepository
	group, other int64
	user, key    int64
	builtin      int64
}

func iqShowcaseExec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := integrationDB.ExecContext(context.Background(), query, args...)
	require.NoError(t, err)
}

func newIQShowcaseFixture(t *testing.T) *iqShowcaseFixture {
	ctx := context.Background()
	client := testEntClient(t)
	f := &iqShowcaseFixture{t: t, ctx: ctx, repo: NewIQShowcaseRepository(integrationDB).(*iqShowcaseRepository), probe: NewIQProbeRepository(integrationDB)}
	suffix := time.Now().UnixNano()
	for i, dst := range []*int64{&f.group, &f.other} {
		g, err := client.Group.Create().SetName(fmt.Sprintf("iq-showcase-%d-%d", i, suffix)).SetPlatform(service.PlatformOpenAI).Save(ctx)
		require.NoError(t, err)
		*dst = g.ID
	}
	user := createEntUser(t, ctx, client, fmt.Sprintf("iq-showcase-%d@example.com", suffix))
	f.user = user.ID
	iqShowcaseExec(t, "UPDATE users SET role = 'admin' WHERE id = $1", user.ID)
	key, err := client.APIKey.Create().SetUserID(user.ID).SetKey(fmt.Sprintf("sk-showcase-%d-ABCD", suffix)).SetName("probe").SetGroupID(f.group).Save(ctx)
	require.NoError(t, err)
	f.key = key.ID
	require.NoError(t, f.repo.Seed(ctx, &service.IQProbeQuestionSet{Name: "builtin"}, []*service.IQProbeQuestion{
		{Title: "a", Prompt: "p", ExpectedAnswer: "1", JudgeType: "numeric", Weight: 1, Enabled: true},
	}, "default prompt"))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT id FROM iq_probe_question_sets WHERE builtin").Scan(&f.builtin))
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM iq_showcase_items WHERE group_id IN ($1, $2)", "DELETE FROM iq_showcase_group_leases WHERE group_id IN ($1, $2)",
			"DELETE FROM intent_route_hits WHERE group_id IN ($1, $2)", "DELETE FROM usage_logs WHERE group_id IN ($1, $2)",
			"DELETE FROM api_keys WHERE group_id IN ($1, $2)", "DELETE FROM groups WHERE id IN ($1, $2)",
		} {
			_, _ = integrationDB.ExecContext(context.Background(), q, f.group, f.other)
		}
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM users WHERE id = $1", f.user)
	})
	return f
}

func (f *iqShowcaseFixture) item(edit func(*service.IQShowcaseItem)) *service.IQShowcaseItem {
	f.t.Helper()
	key := f.key
	it := &service.IQShowcaseItem{Title: "pelican", GroupID: f.group, APIKeyID: &key, Protocol: service.IQShowcaseProtocolOpenAIResponses,
		Model: "gpt-x", Prompt: "draw", SVGEnabled: true, IntervalMinutes: 60, MaxCards: 2, Enabled: true, Public: true,
		LogicEnabled: true, LogicIntervalMinutes: 10, AlertThreshold: 0.7, AlertLowRounds: 2, AlertInvalidRounds: 3}
	if edit != nil {
		edit(it)
	}
	out, err := f.repo.CreateItem(f.ctx, it, false)
	require.NoError(f.t, err)
	return out
}

func (f *iqShowcaseFixture) edit(id int64, change func(*service.IQShowcaseItem)) *service.IQShowcaseItem {
	f.t.Helper()
	out, err := f.repo.UpdateItem(f.ctx, id, func(cur *service.IQShowcaseItem) (*service.IQShowcaseItem, bool, error) {
		change(cur)
		return cur, cur.PromptRev != nil, nil
	})
	require.NoError(f.t, err)
	return out
}

func (f *iqShowcaseFixture) claim(id int64, check, token string) (*service.IQShowcaseItem, service.IQShowcaseLease) {
	f.t.Helper()
	it, err := f.repo.ClaimItem(f.ctx, id, check, token, 7*time.Minute, false)
	require.NoError(f.t, err)
	if it == nil {
		return nil, service.IQShowcaseLease{}
	}
	return it, service.IQShowcaseLease{GroupID: it.GroupID, ItemID: id, Token: token}
}

func (f *iqShowcaseFixture) draw(id int64, change func(*service.IQShowcaseResult)) bool {
	f.t.Helper()
	it, l := f.claim(id, service.IQShowcaseCheckSVG, "draw")
	require.NotNil(f.t, it)
	res := &service.IQShowcaseResult{ItemID: id, ConfigRev: it.ConfigRev, PromptRev: it.PromptRev, GroupID: it.GroupID, APIKeyID: it.APIKeyID, Model: it.Model, Success: true, SVG: "<svg/>"}
	if change != nil {
		change(res)
	}
	ok, err := f.repo.CompleteRound(f.ctx, l, res)
	require.NoError(f.t, err)
	return ok
}

// round answers the questions once; meanwhile runs while the round is open.
func (f *iqShowcaseFixture) round(id int64, score float64, meanwhile func()) (run *service.IQShowcaseRun, advanced bool) {
	f.t.Helper()
	it, l := f.claim(id, service.IQShowcaseCheckLogic, "logic")
	require.NotNil(f.t, it)
	set, err := f.repo.GetLogicSet(f.ctx, it.LogicSetID)
	require.NoError(f.t, err)
	now := time.Now()
	run = &service.IQShowcaseRun{ItemID: id, GroupID: it.GroupID, APIKeyID: it.APIKeyID, Protocol: it.Protocol, Model: it.Model, ReasoningEffort: it.ReasoningEffort, MaxOutputTokens: it.MaxOutputTokens,
		SetID: set.ID, SetName: set.Name, SetRevision: set.Revision, LogicRev: it.LogicRev, AlertRev: it.AlertRev, Trigger: "manual",
		Status: service.IQProbeRunScored, Score: &score, TotalCount: len(set.Questions), StartedAt: now}
	if score < 0 {
		run.Status, run.Score = service.IQProbeRunInvalid, nil
	}
	if meanwhile != nil {
		meanwhile()
	}
	ok, err := f.repo.CompleteLogicRound(f.ctx, l, run, []*service.IQShowcaseAnswer{{QuestionID: 1, Verdict: "correct", Weight: 1,
		IQShowcaseRoute: service.IQShowcaseRoute{RequestedAt: &now, RequestID: fmt.Sprintf("client:%d", now.UnixNano()), RouteState: "pending"}}},
		func(cur *service.IQShowcaseItem) *service.IQShowcaseAlertUpdate {
			advanced = true
			return &service.IQShowcaseAlertUpdate{StateVer: service.IQShowcaseMeasureVer(run), ConsecutiveLow: cur.ConsecutiveLow + 1, State: "low", Kind: "low", Body: "body"}
		})
	require.NoError(f.t, err)
	require.True(f.t, ok)
	return run, advanced
}

func (f *iqShowcaseFixture) snap(id int64) *service.IQShowcaseLogicSnapshot {
	f.t.Helper()
	m, err := f.repo.ListLogicSnapshots(f.ctx, []int64{id})
	require.NoError(f.t, err)
	return m[id]
}

func TestIQShowcaseLeases(t *testing.T) {
	f := newIQShowcaseFixture(t)
	a, b := f.item(nil), f.item(nil)
	key2 := f.key
	c := f.item(func(i *service.IQShowcaseItem) { i.GroupID, i.APIKeyID = f.other, &key2 })

	due, err := f.repo.ListDue(f.ctx, 1000)
	require.NoError(t, err)
	perGroup := map[int64]int{}
	for _, d := range due {
		it, err := f.repo.GetItem(f.ctx, d.ItemID)
		require.NoError(t, err)
		perGroup[it.GroupID]++
	}
	require.Equal(t, 1, perGroup[f.group], "a group offers only its earliest check")
	require.Equal(t, 1, perGroup[f.other])

	// Both items, both checks, scheduled and manual: one winner.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := []service.IQShowcaseLease{}
	for n := 0; n < 16; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id, check := a.ID, service.IQShowcaseCheckSVG
			if n%2 == 0 {
				id = b.ID
			}
			if n%4 < 2 {
				check = service.IQShowcaseCheckLogic
			}
			tok := fmt.Sprintf("race-%d", n)
			it, err := f.repo.ClaimItem(f.ctx, id, check, tok, 7*time.Minute, n < 8)
			if err == nil && it != nil {
				mu.Lock()
				wins = append(wins, service.IQShowcaseLease{GroupID: f.group, ItemID: id, Token: tok})
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()
	require.Len(t, wins, 1)
	busy, _ := f.claim(c.ID, service.IQShowcaseCheckSVG, "c")
	require.NotNil(t, busy, "another group is not held up")
	due, err = f.repo.ListDue(f.ctx, 1000)
	require.NoError(t, err)
	for _, d := range due {
		require.NotContains(t, []int64{a.ID, b.ID, c.ID}, d.ItemID, "busy groups are left out")
	}

	// Renewing works, and stops once the item is deleted; the group stays
	// taken until the worker lets go.
	win := wins[0]
	ok, err := f.repo.RenewLease(f.ctx, win, 7*time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	running, err := f.repo.GetItem(f.ctx, win.ItemID)
	require.NoError(t, err)
	require.NotEmpty(t, running.RunningCheck)
	survivor := a.ID + b.ID - win.ItemID
	require.NoError(t, f.repo.DeleteItem(f.ctx, win.ItemID))
	ok, err = f.repo.RenewLease(f.ctx, win, 7*time.Minute)
	require.NoError(t, err)
	require.False(t, ok)
	again, _ := f.claim(survivor, service.IQShowcaseCheckSVG, "x")
	require.Nil(t, again)
	ok, err = f.repo.CompleteRound(f.ctx, win, &service.IQShowcaseResult{ConfigRev: 1, GroupID: f.group, Success: true})
	require.NoError(t, err)
	require.False(t, ok, "nothing is stored for a deleted item")
	again, l := f.claim(survivor, service.IQShowcaseCheckSVG, "x")
	require.NotNil(t, again, "completing released the group")

	// An expired lease can be taken over; its old holder can neither write nor
	// release the new one.
	iqShowcaseExec(t, "UPDATE iq_showcase_group_leases SET lease_until = NOW() - INTERVAL '1 second' WHERE group_id = $1", f.group)
	ok, err = f.repo.RenewLease(f.ctx, l, time.Minute)
	require.NoError(t, err)
	require.False(t, ok)
	next, _ := f.claim(survivor, service.IQShowcaseCheckLogic, "new")
	require.NotNil(t, next)
	ok, err = f.repo.CompleteRound(f.ctx, l, &service.IQShowcaseResult{ConfigRev: 1, GroupID: f.group, Success: true})
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, f.repo.ReleaseLease(f.ctx, l))
	still, _ := f.claim(survivor, service.IQShowcaseCheckLogic, "y")
	require.Nil(t, still)

	// A scheduled claim moves only its own check on.
	iqShowcaseExec(t, "DELETE FROM iq_showcase_group_leases WHERE group_id = $1", f.group)
	iqShowcaseExec(t, "UPDATE iq_showcase_items SET next_run_at = NOW(), logic_next_run_at = NOW() WHERE id = $1", survivor)
	it, err := f.repo.ClaimItem(f.ctx, survivor, service.IQShowcaseCheckLogic, "s", time.Minute, true)
	require.NoError(t, err)
	require.NotNil(t, it)
	require.WithinDuration(t, time.Now().Add(10*time.Minute), it.LogicNextRunAt, time.Minute)
	require.WithinDuration(t, time.Now(), it.NextRunAt, time.Minute)
	require.NoError(t, f.repo.ReleaseLease(f.ctx, service.IQShowcaseLease{GroupID: f.group, ItemID: survivor, Token: "s"}))
	it, err = f.repo.ClaimItem(f.ctx, survivor, service.IQShowcaseCheckLogic, "s2", time.Minute, true)
	require.NoError(t, err)
	require.Nil(t, it, "not due any more")
}

// An item moved while it runs keeps the lease of the old group and can take
// one in the new group; it is still one item.
func TestIQShowcaseMovedWhileRunning(t *testing.T) {
	f := newIQShowcaseFixture(t)
	it := f.item(nil)
	got, _ := f.claim(it.ID, service.IQShowcaseCheckLogic, "old")
	require.NotNil(t, got)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.GroupID = f.other })
	got, _ = f.claim(it.ID, service.IQShowcaseCheckSVG, "new")
	require.NotNil(t, got)
	list, err := f.repo.ListItems(f.ctx)
	require.NoError(t, err)
	n := 0
	for _, i := range list {
		if i.ID == it.ID {
			n++
			require.Equal(t, service.IQShowcaseCheckSVG, i.RunningCheck, "the current group wins")
		}
	}
	require.Equal(t, 1, n)
	got, err = f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Equal(t, service.IQShowcaseCheckSVG, got.RunningCheck)
}

func TestIQShowcaseCardsAndPrompts(t *testing.T) {
	f := newIQShowcaseFixture(t)
	it := f.item(nil)
	require.Equal(t, "sk-…ABCD", it.APIKeyMasked)
	require.Empty(t, it.KeyProblem)

	for i := 0; i < 3; i++ {
		require.True(t, f.draw(it.ID, nil))
	}
	require.True(t, f.draw(it.ID, func(r *service.IQShowcaseResult) { r.Success, r.SVG, r.Error = false, "", "boom" }))
	got, err := f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Equal(t, 2, got.SuccessCards, "only max_cards are kept and failures do not push them out")
	require.False(t, *got.LastSuccess)

	visible := func() *service.IQShowcaseVisibleItem {
		list, err := f.repo.ListVisibleItems(f.ctx)
		require.NoError(t, err)
		for _, v := range list {
			if v.ID == it.ID {
				return v
			}
		}
		return nil
	}
	require.False(t, *visible().LastDrawing)

	// A cosmetic edit keeps the rev, a new model starts one and the drawing
	// state is unknown until it ran.
	require.Equal(t, 1, f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Title = "x" }).ConfigRev)
	require.Equal(t, 2, f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Model = "gpt-y" }).ConfigRev)
	require.Nil(t, visible().LastDrawing)

	// Custom cards and those of a site-wide version have their own quota.
	it, err = f.repo.UpdateItem(f.ctx, it.ID, func(cur *service.IQShowcaseItem) (*service.IQShowcaseItem, bool, error) { return cur, true, nil })
	require.NoError(t, err)
	require.NotNil(t, it.PromptRev)
	first := *it.PromptRev
	for i := 0; i < 3; i++ {
		f.draw(it.ID, nil)
	}
	meta, err := f.repo.ListCardMeta(f.ctx, it.ID, f.group, first, 2)
	require.NoError(t, err)
	require.Len(t, meta, 4)

	same, err := f.repo.SavePrompt(f.ctx, it.Prompt)
	require.NoError(t, err)
	require.Equal(t, first, same.Rev, "the same text adds no version")
	saved, err := f.repo.SavePrompt(f.ctx, fmt.Sprintf("prompt %d", time.Now().UnixNano()))
	require.NoError(t, err)
	it, err = f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Equal(t, []any{saved.Rev, saved.Prompt, 4}, []any{*it.PromptRev, it.Prompt, it.ConfigRev})
	meta, err = f.repo.ListCardMeta(f.ctx, it.ID, f.group, saved.Rev, 2)
	require.NoError(t, err)
	require.Len(t, meta, 2, "custom cards stay whatever version is chosen")
	revs, err := f.repo.ListCardPromptRevs(f.ctx, []int64{it.ID})
	require.NoError(t, err)
	require.Equal(t, []int{first}, revs)

	// Publishing while items are created leaves none on an old version.
	var wg sync.WaitGroup
	ids := make([]int64, 6)
	for n := range ids {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			_, _ = f.repo.SavePrompt(f.ctx, fmt.Sprintf("race %d %d", n, time.Now().UnixNano()))
		}(n)
		go func(n int) {
			defer wg.Done()
			key := f.key
			created, err := f.repo.CreateItem(f.ctx, &service.IQShowcaseItem{Title: "r", GroupID: f.group, APIKeyID: &key, Protocol: "openai_chat", Model: "m",
				IntervalMinutes: 10, MaxCards: 1, LogicIntervalMinutes: 10}, true)
			if err == nil {
				ids[n] = created.ID
			}
		}(n)
	}
	wg.Wait()
	prompts, err := f.repo.ListPrompts(f.ctx)
	require.NoError(t, err)
	for _, id := range ids {
		created, err := f.repo.GetItem(f.ctx, id)
		require.NoError(t, err)
		require.Equal(t, prompts[0].Rev, *created.PromptRev)
		require.Equal(t, prompts[0].Prompt, created.Prompt)
	}

	// Only five site-wide versions are kept.
	for rev := 1; rev <= 7; rev++ {
		iqShowcaseExec(t, `INSERT INTO iq_showcase_results (item_id, config_rev, group_id, model, success, svg, prompt_rev) VALUES ($1, 1, $2, 'm', TRUE, '<svg/>', $3)`, it.ID, f.group, 1000+rev)
	}
	require.NoError(t, f.repo.Maintenance(f.ctx, time.Hour, time.Hour, time.Hour))
	revs, err = f.repo.ListCardPromptRevs(f.ctx, []int64{it.ID})
	require.NoError(t, err)
	require.ElementsMatch(t, []int{1003, 1004, 1005, 1006, 1007}, revs)

	// SVGs: public ones for users, all for administrators.
	meta, err = f.repo.ListCardMeta(f.ctx, it.ID, f.group, 1007, 2)
	require.NoError(t, err)
	svgs := func(public bool) int {
		out, err := f.repo.GetCardSVGs(f.ctx, []int64{meta[0].ID}, public)
		require.NoError(t, err)
		return len(out)
	}
	require.Equal(t, 1, svgs(true))
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Public = false })
	require.Nil(t, visible())
	require.Equal(t, []int{0, 1}, []int{svgs(true), svgs(false)})
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Public = true })
	require.Equal(t, service.IQShowcaseAccessAll, visible().Access)
	iqShowcaseExec(t, "UPDATE groups SET is_exclusive = TRUE WHERE id = $1", f.group)
	require.Equal(t, service.IQShowcaseAccessGranted, visible().Access)
	iqShowcaseExec(t, "UPDATE groups SET is_exclusive = FALSE, subscription_type = 'subscription' WHERE id = $1", f.group)
	require.Equal(t, service.IQShowcaseAccessSubscription, visible().Access)
	iqShowcaseExec(t, "UPDATE groups SET is_exclusive = TRUE WHERE id = $1", f.group)
	require.Equal(t, service.IQShowcaseAccessSubscription, visible().Access, "a subscription group stays one when exclusive too")
	byID, err := f.repo.GetCardSVGs(f.ctx, []int64{meta[0].ID}, true)
	require.NoError(t, err)
	require.Equal(t, service.IQShowcaseAccessSubscription, byID[0].Access)
	cards, err := f.repo.ListRecentCards(f.ctx, 3)
	require.NoError(t, err)
	require.Len(t, cards[it.ID], 3)

	// Moving to another group drops the old group's cards.
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.GroupID = f.other })
	all, err := f.repo.ListResults(f.ctx, it.ID, nil, 50)
	require.NoError(t, err)
	for _, r := range all {
		require.False(t, r.Success)
	}
}

func TestIQShowcaseLogicRounds(t *testing.T) {
	f := newIQShowcaseFixture(t)
	set, err := f.probe.CreateSet(f.ctx, &service.IQProbeQuestionSet{Name: "own"})
	require.NoError(t, err)
	q, err := f.probe.CreateQuestion(f.ctx, &service.IQProbeQuestion{SetID: set.ID, Title: "t", Prompt: "p", ExpectedAnswer: "1", JudgeType: "exact", Weight: 1, Enabled: true})
	require.NoError(t, err)
	it := f.item(func(i *service.IQShowcaseItem) { i.LogicSetID = set.ID })
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM iq_showcase_items WHERE id = $1", it.ID)
		_ = f.probe.DeleteSet(context.Background(), set.ID)
	})

	_, advanced := f.round(it.ID, 0.5, nil)
	require.True(t, advanced)
	got, err := f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Equal(t, []any{1, "low", "low"}, []any{got.ConsecutiveLow, got.AlertState, got.AlertPendingKind})
	f.round(it.ID, -1, nil)
	s := f.snap(it.ID)
	require.Len(t, s.Trend, 2)
	require.InDelta(t, 0.5, *s.Trend[0].Score, 1e-9, "oldest first")
	require.Nil(t, s.Trend[1].Score)
	require.Equal(t, []float64{0.5}, s.Scores)
	require.Equal(t, service.IQProbeRunInvalid, s.LastStatus)

	// A round that outlives a change is history only.
	_, advanced = f.round(it.ID, 0.9, func() { f.edit(it.ID, func(i *service.IQShowcaseItem) { i.AlertThreshold = 0.6 }) })
	require.False(t, advanced)
	require.Equal(t, 0.9, f.snap(it.ID).Scores[0], "an alert setting does not touch the score")
	got, _ = f.repo.GetItem(f.ctx, it.ID)
	require.Equal(t, []any{0, "ok", ""}, []any{got.ConsecutiveLow, got.AlertState, got.AlertPendingKind})
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Model = "gpt-z" })
	require.Empty(t, f.snap(it.ID).Trend)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Model = "gpt-x" })
	require.Empty(t, f.snap(it.ID).Trend, "changing back does not bring old scores back")
	_, advanced = f.round(it.ID, 0.9, func() { f.edit(it.ID, func(i *service.IQShowcaseItem) { i.ReasoningEffort = "low" }) })
	require.False(t, advanced)
	require.Empty(t, f.snap(it.ID).Trend)

	// Editing questions in place: the title is free, the text is not.
	f.round(it.ID, 0.9, nil)
	q.Title = "renamed"
	q, err = f.probe.UpdateQuestion(f.ctx, q)
	require.NoError(t, err)
	require.Len(t, f.snap(it.ID).Scores, 1)
	require.NoError(t, f.repo.Seed(f.ctx, &service.IQProbeQuestionSet{}, nil, "x"))
	require.Len(t, f.snap(it.ID).Scores, 1, "a restart finds nothing to repair")
	for _, text := range []string{"other", "p"} {
		q.Prompt = text
		q, err = f.probe.UpdateQuestion(f.ctx, q)
		require.NoError(t, err)
		require.Empty(t, f.snap(it.ID).Scores)
	}
	_, advanced = f.round(it.ID, 0.9, func() {
		q.Weight = 2
		_, err := f.probe.UpdateQuestion(f.ctx, q)
		require.NoError(t, err)
	})
	require.False(t, advanced)

	// An older image edits without raising revisions; Seed notices.
	f.round(it.ID, 0.9, nil)
	iqShowcaseExec(t, "UPDATE iq_probe_questions SET prompt = 'old image', updated_at = NOW() WHERE id = $1", q.ID)
	require.NoError(t, f.repo.Seed(f.ctx, &service.IQProbeQuestionSet{}, nil, "x"))
	require.Empty(t, f.snap(it.ID).Scores)
	f.round(it.ID, 0.9, nil)
	iqShowcaseExec(t, "UPDATE iq_showcase_items SET model = 'old image', prompt_rev = NULL WHERE id = $1", it.ID)
	require.NoError(t, f.repo.Seed(f.ctx, &service.IQProbeQuestionSet{}, nil, "x"))
	require.Empty(t, f.snap(it.ID).Scores)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.PromptRev = nil })
	_, err = f.repo.UpdateItem(f.ctx, it.ID, func(c *service.IQShowcaseItem) (*service.IQShowcaseItem, bool, error) { return c, true, nil })
	require.NoError(t, err)
	iqShowcaseExec(t, "UPDATE iq_showcase_items SET prompt = 'edited by the old image' WHERE id = $1", it.ID)
	require.NoError(t, f.repo.Seed(f.ctx, &service.IQProbeQuestionSet{}, nil, "x"))
	got, err = f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Nil(t, got.PromptRev, "an edited prompt is custom")

	// Taking over the suggestion checks what was on screen under a lock.
	f.round(it.ID, 0.9, nil)
	adopted, err := f.repo.AdoptThreshold(f.ctx, it.ID, func(cur *service.IQShowcaseItem, rev int, scores []float64) (float64, error) {
		require.Equal(t, f.snap(it.ID).SetRevision, rev)
		require.Equal(t, []float64{0.9}, scores)
		return 0.8, nil
	})
	require.NoError(t, err)
	require.True(t, adopted.AlertLowEnabled)
	require.InDelta(t, 0.8, adopted.AlertThreshold, 1e-9)
	require.Equal(t, got.AlertRev+1, adopted.AlertRev)

	err = f.probe.DeleteSet(f.ctx, set.ID)
	require.ErrorIs(t, err, service.ErrIQProbeSetInUse)
	sets, err := f.probe.ListSets(f.ctx)
	require.NoError(t, err)
	for _, s := range sets {
		if s.ID == set.ID {
			require.Equal(t, 1, s.MonitorCount)
		}
	}

	runs, total, err := f.repo.ListRuns(f.ctx, service.IQShowcaseRunFilter{ItemID: it.ID, Status: "invalid", Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, "own", runs[0].SetName)
	_, total, err = f.repo.ListRuns(f.ctx, service.IQShowcaseRunFilter{ItemID: it.ID, Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Greater(t, total, int64(5), "every round stays in the history")
}

func TestIQShowcaseAlertQueue(t *testing.T) {
	f := newIQShowcaseFixture(t)
	it := f.item(nil)
	tokens := 0
	mine := func() *service.IQShowcasePendingAlert {
		tokens++
		a, err := f.repo.NextAlert(f.ctx, fmt.Sprintf("t%d", tokens), 5*time.Minute)
		require.NoError(t, err)
		if a != nil {
			require.Equal(t, it.ID, a.ItemID)
		}
		return a
	}
	settle := func(a *service.IQShowcasePendingAlert, delivered bool, left ...string) {
		require.NoError(t, f.repo.SettleAlert(f.ctx, a, delivered, left))
	}
	item := func() *service.IQShowcaseItem {
		got, err := f.repo.GetItem(f.ctx, it.ID)
		require.NoError(t, err)
		return got
	}
	set := func(sql string) { iqShowcaseExec(t, "UPDATE iq_showcase_items SET "+sql+" WHERE id = $1", it.ID) }
	due := func() { set("alert_pending_next_at = NOW()") }
	leaseOver := func() { set("alert_send_until = NOW()") }
	// A normal round while a problem mail may be out queues its recovery.
	recovers := func() {
		require.True(t, item().AlertTold, "known before the mail goes out, so a crash loses nothing")
		set("alert_state = 'ok', alert_pending_kind = 'ok', alert_pending_attempts = 0, alert_pending_at = clock_timestamp(), alert_pending_next_at = NOW()")
	}

	f.round(it.ID, 0.1, nil)
	a := mine()
	require.Equal(t, []any{"low", "body", 1, false, false}, []any{a.Kind, a.Body, a.Attempts, a.Expired, a.WasTold})
	require.Nil(t, a.To)
	due()
	require.Nil(t, mine(), "one send at a time")
	set("alert_pending_next_at = NOW() + INTERVAL '1 minute'")
	settle(a, false)
	require.False(t, item().AlertTold)
	require.Nil(t, mine(), "the next attempt waits")
	due()
	a = mine()
	require.Equal(t, 2, a.Attempts)
	// Some got it: only the others are tried again.
	settle(a, true, "b@x")
	due()
	a = mine()
	require.Equal(t, []string{"b@x"}, a.To)
	settle(a, false)
	require.True(t, item().AlertTold, "the others were told")
	due()
	settle(mine(), true)
	require.Equal(t, []any{"", true}, []any{item().AlertPendingKind, item().AlertTold})
	f.round(it.ID, 0.1, nil)
	a = mine()
	require.Nil(t, a.To, "a new mail goes to everyone")
	settle(a, true)

	// Too old to send.
	f.round(it.ID, 0.1, nil)
	set("alert_pending_at = NOW() - INTERVAL '24 hours'")
	require.True(t, mine().Expired)
	require.Nil(t, mine())
	f.round(it.ID, 0.1, nil)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Enabled = false })
	require.Nil(t, mine(), "stopping an item drops its mail")
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Enabled = true })

	// Recovered while the mail was being sent: the recovery follows it.
	f.round(it.ID, 0.1, nil)
	a = mine()
	recovers()
	require.Nil(t, mine(), "not before the problem mail is settled")
	settle(a, true)
	b := mine()
	require.Equal(t, "ok", b.Kind)
	// Bad again while the recovery was being sent.
	f.round(it.ID, 0.1, nil)
	settle(b, true)
	require.False(t, item().AlertTold)
	a = mine()
	require.Equal(t, "low", a.Kind)
	recovers()
	// The problem mail failed after all: neither is sent.
	settle(a, false)
	require.False(t, item().AlertTold)
	require.Nil(t, mine())
	// The process died while sending.
	f.round(it.ID, 0.1, nil)
	mine()
	recovers()
	leaseOver()
	b = mine()
	require.Equal(t, "ok", b.Kind)
	settle(b, true)

	// The late outcome of an old send changes nothing about a newer one.
	f.round(it.ID, 0.1, nil)
	settle(mine(), true)
	recovers()
	b = mine()
	leaseOver()
	f.round(it.ID, 0.1, nil)
	a = mine()
	settle(b, true)
	require.True(t, item().AlertTold)
	require.Nil(t, mine(), "the newer send is still in progress")
	settle(a, true)
	require.True(t, item().AlertTold)
	require.Equal(t, "", item().AlertPendingKind)

	// Changed while it was sent: it starts over.
	f.round(it.ID, 0.1, nil)
	a = mine()
	require.True(t, a.WasTold)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.Model = "gpt-new" })
	f.round(it.ID, 0.1, nil)
	settle(a, false)
	require.False(t, item().AlertTold)
	settle(mine(), true)

	// Taking one mail leaves the others due.
	other := f.item(nil)
	f.round(other.ID, 0.1, nil)
	f.round(it.ID, 0.1, nil)
	first, err := f.repo.NextAlert(f.ctx, "x", time.Minute)
	require.NoError(t, err)
	require.Equal(t, other.ID, first.ItemID)
	settle(mine(), true)

	// Editing the questions makes a waiting mail outdated.
	own, err := f.probe.CreateSet(f.ctx, &service.IQProbeQuestionSet{Name: "mail"})
	require.NoError(t, err)
	q, err := f.probe.CreateQuestion(f.ctx, &service.IQProbeQuestion{SetID: own.ID, Title: "t", Prompt: "p", ExpectedAnswer: "1", JudgeType: "exact", Weight: 1, Enabled: true})
	require.NoError(t, err)
	it = f.item(func(i *service.IQShowcaseItem) { i.LogicSetID = own.ID })
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM iq_showcase_items WHERE id = $1", it.ID)
		_ = f.probe.DeleteSet(context.Background(), own.ID)
	})
	for _, change := range []func(){func() { q.ExpectedAnswer = "2" }, func() { q.Enabled = false }} {
		f.round(it.ID, 0.1, nil)
		change()
		q, err = f.probe.UpdateQuestion(f.ctx, q)
		require.NoError(t, err)
		require.Nil(t, mine())
		got, err := f.repo.GetItem(f.ctx, it.ID)
		require.NoError(t, err)
		require.Empty(t, got.AlertPendingKind, "dropped, not postponed")
	}
}

// An older image may delete the built-in set; the one Seed then creates
// starts at the same revision and must not inherit its scores.
func TestIQShowcaseBuiltinSetRecreated(t *testing.T) {
	f := newIQShowcaseFixture(t)
	it := f.item(nil)
	run, _ := f.round(it.ID, 0.9, nil)
	require.Len(t, f.snap(it.ID).Scores, 1)
	iqShowcaseExec(t, "DELETE FROM iq_probe_question_sets WHERE id = $1", f.builtin)
	require.NoError(t, f.repo.Seed(f.ctx, &service.IQProbeQuestionSet{Name: "builtin"}, []*service.IQProbeQuestion{
		{Title: "a", Prompt: "p", ExpectedAnswer: "1", JudgeType: "numeric", Weight: 1, Enabled: true},
	}, "default prompt"))
	iqShowcaseExec(t, "UPDATE iq_probe_question_sets SET revision = $1 WHERE builtin", run.SetRevision)
	s := f.snap(it.ID)
	require.NotEqual(t, run.SetID, s.SetID)
	require.Equal(t, run.SetRevision, s.SetRevision)
	require.Empty(t, s.Scores)
	require.Empty(t, s.Trend)
	require.Zero(t, s.LastRunID)
}

func TestIQShowcaseRoutes(t *testing.T) {
	f := newIQShowcaseFixture(t)
	client := testEntClient(t)
	account, err := client.Account.Create().SetName("acc-one").SetPlatform("openai").SetType("apikey").SetCredentials(map[string]any{}).SetExtra(map[string]any{}).Save(f.ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM usage_logs WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", account.ID)
	})
	it := f.item(nil)
	run, _ := f.round(it.ID, 0.5, nil)
	answer := func() *service.IQShowcaseAnswer {
		list, err := f.repo.ListAnswers(f.ctx, run.ID)
		require.NoError(t, err)
		return list[0]
	}
	resolve := func() { require.NoError(t, f.repo.ResolveRoutes(f.ctx)) }
	early, err := f.repo.RunRoutes(f.ctx, []int64{run.ID})
	require.NoError(t, err)
	require.Equal(t, "pending", early[run.ID][0].State, "known before the summary is stored")
	iqShowcaseExec(t, `INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, request_id, model, created_at) VALUES ($1, $2, $3, $4, $5, 'gpt-x', NOW())`,
		f.user, f.key, account.ID, f.group, answer().RequestID)
	resolve()
	require.Equal(t, "pending", answer().RouteState, "too fresh")
	// A long round: the request itself was 50 minutes before it was stored.
	iqShowcaseExec(t, "UPDATE iq_showcase_answers SET created_at = NOW() - INTERVAL '20 seconds', requested_at = NOW() - INTERVAL '50 minutes' WHERE run_id = $1", run.ID)
	resolve()
	require.Equal(t, []any{"pending", "acc-one"}, []any{answer().RouteState, answer().AccountName}, "no rule yet: look again")
	iqShowcaseExec(t, `INSERT INTO intent_route_hits (group_id, api_key_id, request_id, rule_name, created_at) VALUES ($1, $2, $3, '', NOW() - INTERVAL '50 minutes'), ($1, $2, $3, 'smart', NOW() - INTERVAL '49 minutes')`,
		f.group, f.key, answer().RequestID)
	resolve()
	require.Equal(t, []any{"resolved", "smart", account.ID}, []any{answer().RouteState, answer().IntentRule, *answer().AccountID})
	runs, _, err := f.repo.ListRuns(f.ctx, service.IQShowcaseRunFilter{ItemID: it.ID, Page: 1, PageSize: 1})
	require.NoError(t, err)
	require.Len(t, runs[0].Routes, 1)
	require.Equal(t, service.IQShowcaseRouteSummary{AccountID: &account.ID, AccountName: "acc-one", Rule: "smart", State: "resolved", Count: 1}, *runs[0].Routes[0])
	routes, err := f.repo.RunRoutes(f.ctx, []int64{run.ID})
	require.NoError(t, err)
	require.Equal(t, "smart", routes[run.ID][0].Rule)

	now := time.Now()
	f.draw(it.ID, func(r *service.IQShowcaseResult) {
		r.IQShowcaseRoute = service.IQShowcaseRoute{RequestedAt: &now, RequestID: "client:gone", RouteState: "pending"}
	})
	iqShowcaseExec(t, "UPDATE iq_showcase_results SET created_at = NOW() - INTERVAL '2 hours' WHERE item_id = $1", it.ID)
	resolve()
	all, err := f.repo.ListResults(f.ctx, it.ID, nil, 1)
	require.NoError(t, err)
	require.Equal(t, "unknown", all[0].RouteState)

	// A failed request may still be billed, and its usage may come late.
	f.draw(it.ID, func(r *service.IQShowcaseResult) {
		r.Success, r.SVG, r.Error = false, "", "broken stream"
		r.IQShowcaseRoute = service.IQShowcaseRoute{RequestedAt: &now, RequestID: "client:late", RouteState: "pending"}
	})
	iqShowcaseExec(t, "UPDATE iq_showcase_results SET created_at = NOW() - INTERVAL '6 minutes' WHERE request_id = 'client:late'")
	resolve()
	iqShowcaseExec(t, `INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, request_id, model, created_at) VALUES ($1, $2, $3, $4, 'client:late', 'gpt-x', NOW())`,
		f.user, f.key, account.ID, f.group)
	resolve()
	var state, name string
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, "SELECT route_state, account_name FROM iq_showcase_results WHERE request_id = 'client:late'").Scan(&state, &name))
	require.Equal(t, "resolved/acc-one", state+"/"+name)

	// The probe's own key does not count towards the suggested models.
	models, err := f.repo.TopModels(f.ctx, f.group, now.Add(-time.Hour), 5)
	require.NoError(t, err)
	require.Empty(t, models)
	f.edit(it.ID, func(i *service.IQShowcaseItem) { i.APIKeyID = nil })
	models, err = f.repo.TopModels(f.ctx, f.group, now.Add(-time.Hour), 5)
	require.NoError(t, err)
	require.Equal(t, "gpt-x", models[0].Model)

	// Answers go before their rounds.
	iqShowcaseExec(t, "UPDATE iq_showcase_answers SET created_at = NOW() - INTERVAL '8 days' WHERE run_id = $1", run.ID)
	require.NoError(t, f.repo.Maintenance(f.ctx, 30*24*time.Hour, 7*24*time.Hour, 90*24*time.Hour))
	list, err := f.repo.ListAnswers(f.ctx, run.ID)
	require.NoError(t, err)
	require.Empty(t, list)
	routes, err = f.repo.RunRoutes(f.ctx, []int64{run.ID})
	require.NoError(t, err)
	require.Equal(t, "smart", routes[run.ID][0].Rule, "the summary outlives the answers")
	_, total, err := f.repo.ListRuns(f.ctx, service.IQShowcaseRunFilter{ItemID: it.ID, Page: 1, PageSize: 1})
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
}

func TestIQShowcaseMonitorKey(t *testing.T) {
	f := newIQShowcaseFixture(t)
	client := testEntClient(t)
	var mu sync.Mutex
	created := 0
	create := func(ctx context.Context) (int64, error) {
		mu.Lock()
		created++
		n := created
		mu.Unlock()
		k, err := client.APIKey.Create().SetUserID(f.user).SetKey(fmt.Sprintf("sk-m-%d-%d", n, time.Now().UnixNano())).SetName("monitor").SetGroupID(f.group).Save(ctx)
		if err != nil {
			return 0, err
		}
		return k.ID, nil
	}
	ids := make([]int64, 8)
	var wg sync.WaitGroup
	for n := range ids {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			ids[n], _ = f.repo.WithMonitorKey(f.ctx, f.user, f.group, "monitor", create)
		}(n)
	}
	wg.Wait()
	require.Equal(t, 1, created)
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
	// Requests for different groups must not hold every connection while each
	// of them needs one more to create its key.
	integrationDB.SetMaxOpenConns(3)
	defer integrationDB.SetMaxOpenConns(0)
	short, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	errs := make([]error, 6)
	for n := range errs {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, errs[n] = f.repo.WithMonitorKey(short, f.user, int64(-1-n), "monitor", func(ctx context.Context) (int64, error) {
				time.Sleep(20 * time.Millisecond)
				var one int64
				return one, integrationDB.QueryRowContext(ctx, "SELECT 1").Scan(&one)
			})
		}(n)
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	iqShowcaseExec(t, "UPDATE api_keys SET quota = 1, quota_used = 1 WHERE id = $1", ids[0])
	id, err := f.repo.WithMonitorKey(f.ctx, f.user, f.group, "monitor", create)
	require.NoError(t, err)
	require.NotEqual(t, ids[0], id, "a used-up key is not reused")

	opts, err := f.repo.ListKeyOptions(f.ctx, f.group)
	require.NoError(t, err)
	require.Len(t, opts, 3)
	it := f.item(nil)
	iqShowcaseExec(t, "UPDATE users SET role = 'user' WHERE id = $1", f.user)
	opts, err = f.repo.ListKeyOptions(f.ctx, f.group)
	require.NoError(t, err)
	require.Empty(t, opts, "only administrators' keys are offered")
	it, err = f.repo.GetItem(f.ctx, it.ID)
	require.NoError(t, err)
	require.Equal(t, "not_admin", it.KeyProblem)
	run, err := f.repo.GetRunKey(f.ctx, f.key)
	require.NoError(t, err)
	require.Equal(t, "user", run.UserRole)
}

// Items made before migration 265 keep their drawing and visibility and start
// answering the built-in questions.
func TestIQShowcaseExistingRowDefaults(t *testing.T) {
	f := newIQShowcaseFixture(t)
	var id int64
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, `INSERT INTO iq_showcase_items (title, group_id, protocol, model, prompt) VALUES ('old', $1, 'openai_chat', 'm', 'mine') RETURNING id`, f.group).Scan(&id))
	it, err := f.repo.GetItem(f.ctx, id)
	require.NoError(t, err)
	require.True(t, it.Public && it.SVGEnabled && it.LogicEnabled && it.AlertInvalidEnabled)
	require.False(t, it.AlertLowEnabled)
	require.Nil(t, it.PromptRev)
	require.Equal(t, []any{int64(0), 10, "mine", "missing"}, []any{it.LogicSetID, it.LogicIntervalMinutes, it.Prompt, it.KeyProblem})
	require.Equal(t, f.builtin, f.snap(id).SetID)
	require.Equal(t, 1, f.snap(id).QuestionCount)
}
