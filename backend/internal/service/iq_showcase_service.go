package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

const (
	iqShowcaseMaxConcurrent      = 4
	iqShowcaseLease              = 7 * time.Minute
	iqShowcaseRenewEvery         = time.Minute
	iqShowcaseRenewGrace         = 5 * time.Minute
	iqShowcaseLogicTimeout       = 60 * time.Minute
	iqShowcaseAnswerRetention    = 7 * 24 * time.Hour
	iqShowcaseRunRetention       = 90 * 24 * time.Hour
	iqShowcaseSVGTimeout         = 15 * time.Minute // some upstreams draw for over seven minutes
	iqShowcaseQuestionTimeout    = 5 * time.Minute
	iqShowcaseFinishTimeout      = 30 * time.Second
	iqShowcaseFailureRetention   = 30 * 24 * time.Hour
	iqShowcaseDueBatch           = 20
	iqShowcaseDefaultInterval    = 10
	iqShowcaseMaxInterval        = 1440
	iqShowcaseMinLogicInterval   = 10 // a round asks every question of the set
	iqShowcaseMaxLogicInterval   = 7 * 1440
	iqShowcaseDefaultMaxCards    = 12
	iqShowcaseMaxMaxCards        = 100
	iqShowcaseMaxPromptBytes     = 32 << 10
	iqShowcaseMaxOutputTokensCap = 200000
	iqShowcaseMaxSVGBatch        = 24
)

var iqShowcaseReasoningEfforts = map[string]bool{
	"": true, "none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true,
}

// iqShowcaseKeyService is the part of APIKeyService the showcase needs.
type iqShowcaseKeyService interface {
	Create(ctx context.Context, userID int64, req CreateAPIKeyRequest) (*APIKey, error)
	GetUserGroupVisibility(ctx context.Context, userID int64) (map[int64]struct{}, bool, error)
	ActiveSubscriptionGroupIDs(ctx context.Context, userID int64) (map[int64]struct{}, error)
}

// IQShowcaseService monitors groups: admin-configured items send a drawing
// prompt and logic questions through the real gateway. Users see the drawings
// and scores of public items, administrators see everything.
type IQShowcaseService struct {
	repo     IQShowcaseRepository
	settings *SettingService
	apiKeys  iqShowcaseKeyService
	sendMail func(ctx context.Context, only []string, first int, subject, body string) (left []string, err error)
	seeded   atomic.Bool // no round starts before Seed has succeeded
	models   iqShowcaseModelCache
	baseURL  string
	client   *http.Client
	now      func() time.Time

	svgTimeout, logicTimeout, questionTimeout, renewEvery time.Duration

	sem    chan struct{}
	wg     sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

func NewIQShowcaseService(repo IQShowcaseRepository, settings *SettingService, apiKeys *APIKeyService,
	ops *OpsService, email *EmailService, cfg *config.Config) *IQShowcaseService {
	port := 8080
	if cfg != nil && cfg.Server.Port > 0 {
		port = cfg.Server.Port
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &IQShowcaseService{
		repo:     repo,
		settings: settings,
		// Same loopback the intent classifier uses (intent_route_service.go):
		// the request enters the gateway like any client request.
		baseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		client: &http.Client{
			// Loopback never goes through a proxy; the context carries the deadline.
			Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: false, MaxIdleConnsPerHost: iqShowcaseMaxConcurrent},
		},
		sendMail: func(ctx context.Context, only []string, first int, subject, body string) ([]string, error) {
			return sendIQAlertMail(ctx, ops, email, only, first, subject, body)
		},
		now:             time.Now,
		svgTimeout:      iqShowcaseSVGTimeout,
		logicTimeout:    iqShowcaseLogicTimeout,
		questionTimeout: iqShowcaseQuestionTimeout,
		renewEvery:      iqShowcaseRenewEvery,
		sem:             make(chan struct{}, iqShowcaseMaxConcurrent),
		ctx:             ctx,
		cancel:          cancel,
	}
	if apiKeys != nil {
		s.apiKeys = apiKeys
	}
	return s
}

// Stop cancels running rounds and waits for them to record their outcome.
func (s *IQShowcaseService) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	s.wg.Wait()
}

func iqShowcaseBadRequest(reason, format string, a ...any) error {
	return infraerrors.BadRequest(reason, fmt.Sprintf(format, a...))
}

// ---- running ----

func newIQShowcaseLeaseToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *IQShowcaseService) tryAcquireSlot() bool {
	select {
	case s.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *IQShowcaseService) releaseSlot() { <-s.sem }

// RunDue starts every due check this instance has a free slot for. A slot is
// taken before the claim, so a claimed item never waits for one.
func (s *IQShowcaseService) RunDue(ctx context.Context) {
	if s.ctx.Err() != nil || !s.seeded.Load() {
		return
	}
	due, err := s.repo.ListDue(ctx, iqShowcaseDueBatch)
	if err != nil {
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] list due items: %v", err)
		return
	}
	for _, d := range due {
		if !s.tryAcquireSlot() {
			return
		}
		token := newIQShowcaseLeaseToken()
		item, err := s.repo.ClaimItem(ctx, d.ItemID, d.Check, token, iqShowcaseLease, true)
		if err != nil || item == nil {
			s.releaseSlot()
			if err != nil {
				logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] claim item=%d %s: %v", d.ItemID, d.Check, err)
			}
			continue
		}
		s.start(item, d.Check, token, iqShowcaseTriggerSchedule)
	}
}

// RunNow starts one check of an item right away, without moving its schedule.
func (s *IQShowcaseService) RunNow(ctx context.Context, id int64, check string) error {
	if check == "" {
		check = IQShowcaseCheckSVG
	}
	if check != IQShowcaseCheckSVG && check != IQShowcaseCheckLogic {
		return iqShowcaseBadRequest("IQ_SHOWCASE_CHECK_INVALID", "unknown check %q", check)
	}
	if _, err := s.repo.GetItem(ctx, id); err != nil {
		return err
	}
	if !s.seeded.Load() {
		return ErrIQShowcaseNotReady
	}
	if !s.tryAcquireSlot() {
		return ErrIQShowcaseNoSlot
	}
	token := newIQShowcaseLeaseToken()
	item, err := s.repo.ClaimItem(ctx, id, check, token, iqShowcaseLease, false)
	if err != nil {
		s.releaseSlot()
		return err
	}
	if item == nil {
		s.releaseSlot()
		return ErrIQShowcaseItemBusy
	}
	s.start(item, check, token, iqShowcaseTriggerManual)
	return nil
}

// start runs a claimed round in the background. The caller holds a slot,
// which the round gives back when it ends.
func (s *IQShowcaseService) start(item *IQShowcaseItem, check, token, trigger string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.releaseSlot()
		s.executeRound(item, check, token, trigger)
	}()
}

// executeRound runs one claimed round while a second goroutine keeps the
// lease. The probe has its own deadline and the bookkeeping a separate one, so
// a probe that used up its time still records its failure. A round that lost
// its lease or was cut short by a shutdown leaves no trace; ownership is
// checked again when writing.
func (s *IQShowcaseService) executeRound(item *IQShowcaseItem, check, token, trigger string) {
	lease := IQShowcaseLease{GroupID: item.GroupID, ItemID: item.ID, Token: token}
	ctx, cancel := context.WithCancel(s.ctx)
	lost := make(chan bool, 1)
	go func() { lost <- s.keepLease(ctx, cancel, lease) }()

	timeout := s.svgTimeout
	if check == IQShowcaseCheckLogic {
		timeout = s.logicTimeout
	}
	execCtx, stopExec := context.WithTimeout(ctx, timeout)
	var save func(ctx context.Context) (bool, error)
	complete := true
	if check == IQShowcaseCheckLogic {
		run, answers := s.runLogic(execCtx, item, trigger)
		complete = len(answers) == run.TotalCount
		save = func(ctx context.Context) (bool, error) {
			return s.repo.CompleteLogicRound(ctx, lease, run, answers, func(cur *IQShowcaseItem) *IQShowcaseAlertUpdate {
				return nextIQShowcaseAlert(cur, run)
			})
		}
	} else {
		result := s.probe(execCtx, item)
		complete = result.Success
		save = func(ctx context.Context) (bool, error) { return s.repo.CompleteRound(ctx, lease, result) }
	}
	stopExec()
	cancel()
	leaseLost := <-lost

	finishCtx, stop := context.WithTimeout(context.Background(), iqShowcaseFinishTimeout)
	defer stop()
	if leaseLost || (s.ctx.Err() != nil && !complete) {
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d %s round interrupted, dropped (lease lost: %v)", item.ID, check, leaseLost)
		if err := s.repo.ReleaseLease(finishCtx, lease); err != nil {
			logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d release lease: %v", item.ID, err)
		}
		return
	}
	owned, err := save(finishCtx)
	switch {
	case err != nil:
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d save %s round: %v", item.ID, check, err)
		if err := s.repo.ReleaseLease(finishCtx, lease); err != nil {
			logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d release lease: %v (it expires on its own)", item.ID, err)
		}
	case !owned:
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d lost its lease or was deleted, %s round dropped", item.ID, check)
	}
}

// keepLease renews the lease until ctx ends and reports whether it was lost:
// taken over, its item deleted, or not renewable for so long that it may run
// out. Losing it cancels the round.
func (s *IQShowcaseService) keepLease(ctx context.Context, cancel context.CancelFunc, l IQShowcaseLease) bool {
	ticker := time.NewTicker(s.renewEvery)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
		renewCtx, stop := context.WithTimeout(ctx, iqShowcaseFinishTimeout)
		at := time.Now()
		owned, err := s.repo.RenewLease(renewCtx, l, iqShowcaseLease)
		stop()
		switch {
		case ctx.Err() != nil:
			return false
		case err == nil && owned:
			last = at
		case err == nil, time.Since(last) > iqShowcaseRenewGrace:
			cancel()
			return true
		default:
			logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] item=%d renew lease: %v", l.ItemID, err)
		}
	}
}

// loadRunKey returns the usable key of the item, or why there is none.
func (s *IQShowcaseService) loadRunKey(ctx context.Context, item *IQShowcaseItem) (string, error) {
	group, err := s.repo.GetGroup(ctx, item.GroupID)
	if err != nil {
		return "", fmt.Errorf("load group: %w", err)
	}
	if group == nil {
		return "", fmt.Errorf("group %d has been deleted", item.GroupID)
	}
	var key *IQShowcaseRunKey
	if item.APIKeyID != nil {
		if key, err = s.repo.GetRunKey(ctx, *item.APIKeyID); err != nil {
			return "", fmt.Errorf("load API key: %w", err)
		}
	}
	if problem := IQShowcaseKeyProblem(key, item.GroupID, s.now()); problem != "" {
		return "", fmt.Errorf("API key not usable: %s", iqShowcaseKeyProblemText[problem])
	}
	return key.Key, nil
}

// probe sends the item's drawing prompt through the gateway and turns the
// answer into a result. Every failure is a failed result, never an error.
func (s *IQShowcaseService) probe(ctx context.Context, item *IQShowcaseItem) *IQShowcaseResult {
	started := s.now()
	result := &IQShowcaseResult{ItemID: item.ID, ConfigRev: item.ConfigRev, PromptRev: item.PromptRev, GroupID: item.GroupID,
		APIKeyID: item.APIKeyID, Model: item.Model}
	apiKey, err := s.loadRunKey(ctx, item)
	if err == nil {
		var ex *iqShowcaseExchange
		ex, err = s.ask(ctx, apiKey, item)
		result.HTTPStatus, result.IQShowcaseRoute = ex.HTTPStatus, ex.Route
		if err == nil {
			result.SVG, err = extractIQShowcaseSVG(ex.Text)
		}
	}
	result.LatencyMs = int(s.now().Sub(started).Milliseconds())
	if err != nil {
		result.SVG, result.Error = "", truncateIQShowcaseError(redactIQShowcaseKey(err.Error(), apiKey))
		return result
	}
	result.Success = true
	return result
}

// Seed writes the built-in question set and drawing prompt when missing and
// raises the revisions an older image did not. Rounds wait for it.
func (s *IQShowcaseService) Seed(ctx context.Context) error {
	set, questions, err := builtinIQProbeSet()
	if err != nil {
		return err
	}
	if err := s.repo.Seed(ctx, set, questions, IQShowcaseDefaultPrompt); err != nil {
		return err
	}
	s.seeded.Store(true)
	return nil
}

// Maintenance prunes old rows and stray cards.
func (s *IQShowcaseService) Maintenance(ctx context.Context) {
	if err := s.repo.Maintenance(ctx, iqShowcaseFailureRetention, iqShowcaseAnswerRetention, iqShowcaseRunRetention); err != nil {
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] maintenance: %v", err)
	}
}

// ---- user ----

// IQShowcaseViewer is who looks at the user page.
type IQShowcaseViewer struct {
	UserID int64
	Admin  bool
}

func (s *IQShowcaseService) enabled(ctx context.Context) bool {
	return s.settings.IsIQShowcaseEnabled(ctx)
}

// groupFilter returns which groups the viewer may see. A grant does not open a
// subscription group: without an active subscription the user cannot use it.
func (s *IQShowcaseService) groupFilter(ctx context.Context, v IQShowcaseViewer) (func(int64, IQShowcaseAccess) bool, error) {
	if v.Admin {
		return func(int64, IQShowcaseAccess) bool { return true }, nil
	}
	if s.apiKeys == nil {
		return func(_ int64, access IQShowcaseAccess) bool { return access == IQShowcaseAccessAll }, nil
	}
	granted, _, err := s.apiKeys.GetUserGroupVisibility(ctx, v.UserID)
	if err != nil {
		return nil, err
	}
	subscribed, err := s.apiKeys.ActiveSubscriptionGroupIDs(ctx, v.UserID)
	if err != nil {
		return nil, err
	}
	return func(groupID int64, access IQShowcaseAccess) bool {
		switch access {
		case IQShowcaseAccessAll:
			return true
		case IQShowcaseAccessGranted:
			_, ok := granted[groupID]
			return ok
		default:
			_, ok := subscribed[groupID]
			return ok
		}
	}, nil
}

// UserView lists the public items by group with their score, trend and cards,
// without SVG bodies. promptRev picks the drawings of one site-wide prompt
// version; 0 or an unknown one means the current version.
func (s *IQShowcaseService) UserView(ctx context.Context, viewer IQShowcaseViewer, promptRev int) (*IQShowcaseUserView, error) {
	if !s.enabled(ctx) {
		return nil, ErrIQShowcaseDisabled
	}
	allowed, err := s.groupFilter(ctx, viewer)
	if err != nil {
		return nil, err
	}
	items, err := s.repo.ListVisibleItems(ctx)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(it *IQShowcaseVisibleItem) bool { return !allowed(it.GroupID, it.Access) })
	view := &IQShowcaseUserView{Groups: []*IQShowcaseUserGroup{}, PromptRevs: []int{}}
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	prompts, err := s.repo.ListPrompts(ctx)
	if err != nil {
		return nil, err
	}
	if len(prompts) > 0 {
		view.CurrentPromptRev = prompts[0].Rev
	}
	revs, err := s.repo.ListCardPromptRevs(ctx, ids)
	if err != nil {
		return nil, err
	}
	if view.CurrentPromptRev > 0 && !slices.Contains(revs, view.CurrentPromptRev) {
		revs = append(revs, view.CurrentPromptRev)
	}
	slices.Sort(revs)
	slices.Reverse(revs)
	view.PromptRevs = append(view.PromptRevs, revs...)
	view.PromptRev = view.CurrentPromptRev
	if slices.Contains(revs, promptRev) {
		view.PromptRev = promptRev
	}
	snaps, err := s.repo.ListLogicSnapshots(ctx, ids)
	if err != nil {
		return nil, err
	}
	var current *IQShowcaseUserGroup
	for _, it := range items {
		cards, err := s.repo.ListCardMeta(ctx, it.ID, it.GroupID, view.PromptRev, it.MaxCards)
		if err != nil {
			return nil, err
		}
		if cards == nil {
			cards = []*IQShowcaseCardMeta{}
		}
		if current == nil || current.GroupID != it.GroupID {
			current = &IQShowcaseUserGroup{GroupID: it.GroupID, GroupName: it.GroupName, Items: []*IQShowcaseUserItem{}}
			view.Groups = append(view.Groups, current)
		}
		out := &IQShowcaseUserItem{ID: it.ID, Title: it.Title, Model: it.Model, Cards: cards, Trend: []IQShowcaseTrendPoint{},
			LogicState: IQShowcaseStateIdle, SVGState: IQShowcaseStateIdle}
		if it.SVGEnabled && it.LastDrawing != nil {
			out.SVGState = iqShowcaseState(*it.LastDrawing)
		}
		if snap := snaps[it.ID]; it.LogicEnabled && snap != nil {
			out.Trend = append(out.Trend, snap.Trend...)
			if len(snap.Scores) > 0 {
				score := snap.Scores[0]
				out.Score, out.ScoreAt = &score, snap.LastScoreAt
			}
			if snap.LastStatus != "" {
				out.LogicState = iqShowcaseState(snap.LastStatus == IQProbeRunScored)
			}
		}
		current.Items = append(current.Items, out)
	}
	return view, nil
}

func iqShowcaseState(ok bool) string {
	if ok {
		return IQShowcaseStateNormal
	}
	return IQShowcaseStateAbnormal
}

// CardSVGs returns the SVG of the cards among ids (at most 24) that the
// viewer can see on the user page.
func (s *IQShowcaseService) CardSVGs(ctx context.Context, viewer IQShowcaseViewer, ids []int64) ([]*IQShowcaseCardSVG, error) {
	if !s.enabled(ctx) {
		return nil, ErrIQShowcaseDisabled
	}
	allowed, err := s.groupFilter(ctx, viewer)
	if err != nil {
		return nil, err
	}
	cards, err := s.cardSVGs(ctx, ids, true)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(cards, func(c *IQShowcaseCardSVG) bool { return !allowed(c.GroupID, c.Access) }), nil
}

func (s *IQShowcaseService) cardSVGs(ctx context.Context, ids []int64, publicOnly bool) ([]*IQShowcaseCardSVG, error) {
	if len(ids) == 0 {
		return []*IQShowcaseCardSVG{}, nil
	}
	if len(ids) > iqShowcaseMaxSVGBatch {
		return nil, iqShowcaseBadRequest("IQ_SHOWCASE_TOO_MANY_IDS", "at most %d cards per request", iqShowcaseMaxSVGBatch)
	}
	out, err := s.repo.GetCardSVGs(ctx, ids, publicOnly)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []*IQShowcaseCardSVG{}
	}
	return out, nil
}
