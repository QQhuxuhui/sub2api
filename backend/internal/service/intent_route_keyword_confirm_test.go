//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

// newKeywordConfirmFixture: rule "coding" has the keywords 鹈鹕 (routes
// alone) and svg (needs Jev at or above 0.5).
func newKeywordConfirmFixture(t *testing.T, p float64, mutate func(*domain.IntentJevConfig)) (*intentRouteFixture, *scriptedProbeJudge, *recordingHitSink) {
	t.Helper()
	f := newIntentRouteFixture(t)
	judge := &scriptedProbeJudge{p: p}
	sink := &recordingHitSink{}
	f.svc.judge, f.svc.hits, f.svc.jevStats = judge, sink, newMemoryIntentJevStats()
	f.saveRouter(t, func(in *IntentRouterInput) {
		keywordOnly([]string{"鹈鹕", "SVG"}, []string{"笑话"})(in)
		in.JevAPIKey = "jev-secret"
		in.Jev = domain.IntentJevConfig{Enabled: true, Rule: "coding", ConfirmKeywords: []string{"svg"}}
		if mutate != nil {
			mutate(&in.Jev)
		}
	})
	return f, judge, sink
}

func TestIntentKeywordConfirm_ConfirmedHitRoutesAsTheKeyword(t *testing.T) {
	f, judge, sink := newKeywordConfirmFixture(t, 0.63, nil)
	d := f.svc.Decide(context.Background(), f.request(userTurns("用svg绘制一个猴子踢球的动画")))
	require.Equal(t, "coding", d.Intent)
	require.Equal(t, 1, judge.calls)
	require.Equal(t, []bool{false}, judge.asked, "only the probe question is asked")
	require.Equal(t, []bool{false}, judge.askedTimely)
	require.Len(t, sink.hits, 1)
	require.Equal(t, "SVG", sink.hits[0].Keyword)
	require.Equal(t, "coding", sink.hits[0].Rule)
}

func TestIntentKeywordConfirm_DeclinedHitGoesToOrdinaryScheduling(t *testing.T) {
	f, judge, sink := newKeywordConfirmFixture(t, 0.35, nil)
	requireNoPreference(t, f.svc.Decide(context.Background(), f.request(userTurns("图标自己画一个svg出来使用不要使用这种文字的"))))
	require.Equal(t, 1, judge.calls, "a declined hit is final: Jev is not asked a second time")
	require.Len(t, sink.hits, 1)
	require.Equal(t, "declined:0.35:SVG", sink.hits[0].Keyword)
	require.Empty(t, sink.hits[0].Rule)
	require.Contains(t, f.store.kinds(), "keyword_declined")
}

func TestIntentKeywordConfirm_ThresholdIsInclusiveAndConfigurable(t *testing.T) {
	f, _, _ := newKeywordConfirmFixture(t, 0.5, nil)
	require.Equal(t, "coding", f.svc.Decide(context.Background(), f.request(userTurns("an svg please"))).Intent)

	f, _, _ = newKeywordConfirmFixture(t, 0.63, func(j *domain.IntentJevConfig) { j.ConfirmThreshold = 0.7 })
	requireNoPreference(t, f.svc.Decide(context.Background(), f.request(userTurns("an svg please"))))
}

func TestIntentKeywordConfirm_DirectKeywordInTheSameMessageDecidesAlone(t *testing.T) {
	f, judge, sink := newKeywordConfirmFixture(t, 0.01, nil)
	d := f.svc.Decide(context.Background(), f.request(userTurns("用 SVG 画一只骑自行车的鹈鹕")))
	require.Equal(t, "coding", d.Intent)
	require.Zero(t, judge.calls)
	require.Equal(t, "鹈鹕", sink.hits[0].Keyword)
}

func TestIntentKeywordConfirm_UnlistedKeywordNeverAsks(t *testing.T) {
	f, judge, _ := newKeywordConfirmFixture(t, 0.01, nil)
	require.Equal(t, "coding", f.svc.Decide(context.Background(), f.request(userTurns("画一只鹈鹕"))).Intent)
	require.Zero(t, judge.calls)
}

func TestIntentKeywordConfirm_JevFailureKeepsTheKeywordHit(t *testing.T) {
	f, judge, sink := newKeywordConfirmFixture(t, 0, nil)
	judge.err = &intentJevStatusError{Status: 529, Body: "overloaded"}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		require.Equal(t, "coding", f.svc.Decide(ctx, f.request(userTurns("an svg please"))).Intent)
	}
	require.Equal(t, 2, judge.calls, "two failures pause Jev; paused, the keyword still routes without waiting")
	require.Len(t, sink.hits, 3)
	require.Equal(t, "SVG", sink.hits[2].Keyword)
}

func TestIntentKeywordConfirm_JevOffMeansNoConfirmation(t *testing.T) {
	f, judge, _ := newKeywordConfirmFixture(t, 0.01, func(j *domain.IntentJevConfig) { j.Enabled = false })
	require.Equal(t, "coding", f.svc.Decide(context.Background(), f.request(userTurns("an svg please"))).Intent)
	require.Zero(t, judge.calls)
}

func TestIntentKeywordConfirm_ScopeTurnLimitAndSamplingDoNotApply(t *testing.T) {
	f, judge, _ := newKeywordConfirmFixture(t, 0.2, func(j *domain.IntentJevConfig) {
		j.Scope, j.UserIDs, j.MaxTurns, j.SamplePercent = domain.IntentJevScopeListed, []int64{99}, 1, 1
	})
	f.svc.roll = func() int { return 99 }
	in := f.request(userTurns("第一轮", "第二轮", "第三轮里提到 svg 文件的改动说明，这句话足够长"))
	in.UserID = 14
	requireNoPreference(t, f.svc.Decide(context.Background(), in))
	require.Equal(t, 1, judge.calls)
}

func TestIntentKeywordConfirm_VerdictIsReusedForAWhile(t *testing.T) {
	f, judge, sink := newKeywordConfirmFixture(t, 0.2, nil)
	now := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	f.svc.now = func() time.Time { return now }
	ctx := context.Background()
	ask := func(text string) { requireNoPreference(t, f.svc.Decide(ctx, f.request(userTurns(text)))) }

	ask("把这个 gif 转为 svg")
	ask("把这个 gif 转为 svg")
	require.Equal(t, 1, judge.calls, "an agent turn repeats its message; the verdict is bought once")
	require.Len(t, sink.hits, 2, "every declined request is still recorded")
	ask("另一条带 svg 的消息")
	require.Equal(t, 2, judge.calls)
	now = now.Add(intentKeywordConfirmCacheTTL)
	ask("把这个 gif 转为 svg")
	require.Equal(t, 3, judge.calls, "expired")
}

func TestIntentKeywordConfirm_CacheStaysBounded(t *testing.T) {
	var cache intentKeywordConfirmCache
	now := time.Unix(1_800_000_000, 0)
	for i := 0; i < intentKeywordConfirmCacheMax+10; i++ {
		cache.put(intentKeywordConfirmCacheKey("m", string(rune('a'+i%26))+time.Duration(i).String()), 0.3, now)
	}
	require.LessOrEqual(t, len(cache.entries), intentKeywordConfirmCacheMax)
	key := intentKeywordConfirmCacheKey("m", "x")
	cache.put(key, 0.7, now)
	p, ok := cache.get(key, now.Add(time.Minute))
	require.True(t, ok)
	require.Equal(t, 0.7, p)
	_, ok = cache.get(intentKeywordConfirmCacheKey("other-model", "x"), now)
	require.False(t, ok)
}

func TestIntentKeywordConfirm_SaveKeepsOnlyRuleKeywords(t *testing.T) {
	f, _, _ := newKeywordConfirmFixture(t, 0, func(j *domain.IntentJevConfig) {
		j.ConfirmKeywords = []string{" svg ", "SVG", "不存在的关键字", "", "笑话"}
	})
	view := f.svc.mustRouter(t, f.groupID)
	require.Equal(t, []string{"SVG", "笑话"}, view.Jev.ConfirmKeywords, "trimmed, de-duplicated, written as the rule writes them")
	require.Equal(t, intentKeywordConfirmDefaultThreshold, view.Jev.ConfirmThreshold)

	for _, bad := range []float64{-0.1, 1.01} {
		in := IntentRouterInput{Enabled: true, JevAPIKey: "jev-secret"}
		in.Rules = []domain.IntentRule{{Name: "coding", Enabled: true, Keywords: []string{"svg"}, AccountIDs: []int64{f.accountID(t, "coding-1")}}}
		in.Jev = domain.IntentJevConfig{Enabled: true, Rule: "coding", ConfirmThreshold: bad}
		_, err := f.svc.SaveRouter(context.Background(), f.groupID, in)
		require.ErrorContains(t, err, "confirmation threshold", "threshold %v", bad)
	}
}

func TestIntentKeywordConfirm_TryItReportsTheDeclinedKeyword(t *testing.T) {
	f, judge, _ := newKeywordConfirmFixture(t, 0.2, nil)
	ctx := context.Background()
	res, err := f.svc.TestClassify(ctx, f.groupID, "把这个 gif 转为 svg")
	require.NoError(t, err)
	require.Equal(t, "keyword_declined", res.MatchedBy)
	require.Equal(t, "SVG", res.Keyword)
	require.Empty(t, res.Intent)
	require.InDelta(t, 0.2, *res.ProbeProbability, 1e-9)

	judge.p = 0.8
	res, err = f.svc.TestClassify(ctx, f.groupID, "用svg绘制一个猴子踢球的动画")
	require.NoError(t, err)
	require.Equal(t, "keyword", res.MatchedBy)
	require.Equal(t, "coding", res.Intent)

	judge.p = 0.01
	res, err = f.svc.TestClassify(ctx, f.groupID, "用 SVG 画一只鹈鹕")
	require.NoError(t, err)
	require.Equal(t, "keyword", res.MatchedBy)
	require.Equal(t, "鹈鹕", res.Keyword)
}
