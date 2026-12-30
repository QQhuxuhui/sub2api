package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/paymentproviderinstance"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/chainverify"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Automatic settlement of USDT payments the gateway did not recognize.
//
// The gateway only recognizes a transfer whose amount equals the quote, so a
// payer who withdraws 150 USDT from an exchange and receives 149.93 is never
// called back, and now and then it misses an exact payment too. For USDT-quoted
// orders the auto-settler watches the merchant's receiving addresses on chain
// and settles such a transfer itself, once the order has expired both here and
// at the gateway, when it can be attributed beyond doubt:
//
//   - the amount is within max(2 USDT, 2%) of exactly one payer's order, and
//     that order was created before the transfer;
//   - no other transfer points at the same order;
//   - the gateway has not matched the transaction to any order, and no other
//     gateway order on the shared address (other sites included) could own it;
//   - the order passes the anti-ambush checks in
//     payment_usdt_auto_settle_guard.go.
//
// Anything else is left for an admin to settle by hash. The balance credited is
// what arrived, at the rate locked when the order was created.
const (
	auditActionAutoSettled = "ORDER_AUTO_SETTLED"
	auditActionAutoSkipped = "ORDER_AUTO_SETTLE_SKIPPED"
	claimSourceAuto        = "chain_auto"
	autoSettleOperator     = "system:auto-settle"

	autoSettleGraceAfterExpiry = 2 * time.Hour
	// Orders created further back than this cannot have a transfer in window.
	autoSettleOrderLookback = 6 * time.Hour
	// A transfer is re-evaluated (order still open, gateway or RPC hiccups)
	// until it is this old on chain; after that only an admin settles it.
	autoSettleTransferTTL = 3 * time.Hour
	// Past that it can no longer be credited, but it still counts as a rival for
	// younger transfers to the same order, so it is kept for one order window.
	autoSettleRivalTTL = autoSettleTransferTTL + autoSettleGatewayLookback
	// Public BSC nodes serve logs for about an hour; never start further back.
	autoSettleMaxCatchUpBlocks = 6000
	autoSettleScanChunk        = 2000
	// Gateway orders created this long before a transfer still compete for
	// it: the longest order lifetime plus the late-payment grace, with slack.
	autoSettleGatewayLookback = 3 * time.Hour
)

var (
	autoSettleToleranceFloor = decimal.NewFromInt(2)
	autoSettleToleranceRatio = decimal.RequireFromString("0.02")
)

// incomingScanner is the part of chainverify.Verifier the auto-settler uses.
type incomingScanner interface {
	transferFetcher
	HeadBlock(ctx context.Context, network string) (uint64, error)
	ScanIncoming(ctx context.Context, network, token string, addresses []string, fromBlock, toBlock uint64) ([]chainverify.IncomingTransfer, error)
}

// newIncomingScanner is swapped in tests.
var newIncomingScanner = func(overrides map[string][]string) incomingScanner {
	return chainverify.New(overrides)
}

type autoSettleTransfer struct {
	hash               string
	network            string
	token              string
	to                 string
	amount             decimal.Decimal
	blockTime          time.Time
	multipleRecipients bool
	// Why the last pass could not decide, for the audit line on expiry.
	lastReason string
	lastOrders []int64
	// A verdict that could not be written yet. It stands until it is.
	unrecorded *autoSettleDecision
}

func (t *autoSettleTransfer) deadline() time.Time { return t.blockTime.Add(autoSettleTransferTTL) }

// usdtAutoSettler keeps, per instance and network, the scan cursor and the
// transfers awaiting a decision. Instances may share a receiving address, so
// one instance giving up on a transfer must not take it from another. State
// lives in memory: after a restart the scan resumes from recent blocks.
type usdtAutoSettler struct {
	mu     sync.Mutex
	queues map[string]*autoSettleQueue
	now    func() time.Time
}

type autoSettleQueue struct {
	cursor    uint64
	transfers map[string]*autoSettleTransfer
	skipped   map[string]struct{}
}

func newUSDTAutoSettler() *usdtAutoSettler {
	return &usdtAutoSettler{queues: map[string]*autoSettleQueue{}, now: time.Now}
}

func (a *usdtAutoSettler) queueFor(key string) *autoSettleQueue {
	q, ok := a.queues[key]
	if !ok {
		q = &autoSettleQueue{transfers: map[string]*autoSettleTransfer{}, skipped: map[string]struct{}{}}
		a.queues[key] = q
	}
	return q
}

// AutoSettleUSDTTransfers runs one scan-and-settle pass over every enabled
// USDT-quoted Epusdt instance with a gateway admin login. It returns how many
// orders were settled.
func (s *PaymentService) AutoSettleUSDTTransfers(ctx context.Context) (int, error) {
	a := s.usdtAutoSettler
	if a == nil {
		return 0, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire(ctx, s)

	instances, err := s.entClient.PaymentProviderInstance.Query().Where(
		paymentproviderinstance.EnabledEQ(true),
		paymentproviderinstance.ProviderKeyEQ(payment.TypeEpusdt),
	).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("query epusdt instances: %w", err)
	}
	settled := 0
	var firstErr error
	for _, inst := range instances {
		n, err := s.autoSettleInstance(ctx, a, inst)
		settled += n
		if err != nil {
			slog.Warn("[USDTAutoSettle] instance pass failed", "instance", inst.ID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return settled, firstErr
}

func (s *PaymentService) autoSettleInstance(ctx context.Context, a *usdtAutoSettler, inst *dbent.PaymentProviderInstance) (int, error) {
	cfg, err := s.loadBalancer.GetInstanceConfig(ctx, int64(inst.ID))
	if err != nil {
		return 0, err
	}
	if !usdtAutoSettleReady(inst, cfg) {
		return 0, nil
	}
	prov, err := s.createProviderFromInstance(ctx, inst)
	if err != nil {
		return 0, err
	}
	ledger := prov.(payment.GatewayLedgerProvider)
	settler := prov.(payment.OnChainSettlementProvider)
	network, token, addresses := ledger.AutoSettleScope()
	network = chainverify.NormalizeNetwork(network)
	instanceID := strconv.FormatInt(int64(inst.ID), 10)
	now := a.now()
	all, err := s.entClient.PaymentOrder.Query().Where(
		paymentorder.ProviderInstanceIDEQ(instanceID),
		paymentorder.CreatedAtGTE(now.Add(-autoSettleOrderLookback)),
	).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("query candidate orders: %w", err)
	}
	var relevant []*dbent.PaymentOrder
	for _, o := range all {
		if strings.TrimSpace(o.PaymentTradeNo) != "" && orderUSDTQuote(o) != nil && (manualSettleAllowedStatus(o.Status) || PaymentOrderSettledBy(o) != "") {
			relevant = append(relevant, o)
		}
	}

	overrides, _ := chainverify.ParseEndpointOverrides(cfg["chainRpc"])
	scanner := newIncomingScanner(overrides)
	q := a.queueFor(instanceID + "/" + network)
	if err := a.scan(ctx, scanner, q, network, token, addresses, len(relevant) > 0); err != nil {
		return 0, err
	}
	if len(relevant) == 0 {
		return 0, nil
	}

	pass := &autoSettlePass{
		svc:       s,
		settler:   settler,
		ledger:    ledger,
		scanner:   scanner,
		all:       all,
		orders:    relevant,
		targets:   map[int64]*payment.OnChainSettlementTarget{},
		targetErr: map[int64]error{},
		gateway:   map[string][]payment.GatewayOrder{},
		now:       a.now,
		addresses: addresses,
	}
	settled := 0
	hashes := make([]string, 0, len(q.transfers))
	for h, t := range q.transfers {
		if containsAddress(network, addresses, t.to) {
			hashes = append(hashes, h)
		}
	}
	sort.Strings(hashes)
	decisions := pass.decide(ctx, q, hashes)
	for _, h := range hashes {
		t := q.transfers[h]
		decision := decisions[h]
		switch decision.kind {
		case autoSettleDone:
			settled++
			delete(q.transfers, h)
		case autoSettleDrop:
			delete(q.transfers, h)
		case autoSettleSkip:
			q.giveToAdmin(ctx, s, t, decision)
		case autoSettleRetry:
			if decision.reason != "" {
				t.lastReason = decision.reason
				if len(decision.orderIDs) > 0 {
					t.lastOrders = decision.orderIDs
				}
				slog.Info("[USDTAutoSettle] transfer deferred", "tx", h, "reason", decision.reason, "orders", decision.orderIDs)
			}
		}
	}
	return settled, nil
}

// scan advances the cursor and queues new incoming transfers. With no order
// that could own a transfer it only fast-forwards the cursor.
func (a *usdtAutoSettler) scan(ctx context.Context, scanner incomingScanner, q *autoSettleQueue, network, token string, addresses []string, active bool) error {
	head, err := scanner.HeadBlock(ctx, network)
	if err != nil {
		return fmt.Errorf("head block: %w", err)
	}
	conf := chainverify.MinConfirmations(network)
	if head <= conf {
		return nil
	}
	safe := head - conf
	cursor := q.cursor
	if !active {
		q.cursor = safe
		return nil
	}
	from := cursor + 1
	if cursor == 0 || safe-cursor > autoSettleMaxCatchUpBlocks {
		if cursor != 0 {
			slog.Warn("[USDTAutoSettle] scan gap, older blocks skipped", "network", network, "cursor", cursor, "safe", safe)
		}
		from = 0
		if safe > autoSettleMaxCatchUpBlocks {
			from = safe - autoSettleMaxCatchUpBlocks
		}
	}
	for from <= safe {
		to := from + autoSettleScanChunk - 1
		if to > safe {
			to = safe
		}
		found, err := scanner.ScanIncoming(ctx, network, token, addresses, from, to)
		if err != nil {
			return fmt.Errorf("scan %d-%d: %w", from, to, err)
		}
		q.add(a.now(), network, addresses, found)
		q.cursor = to
		from = to + 1
	}
	return nil
}

func (q *autoSettleQueue) add(now time.Time, network string, addresses []string, found []chainverify.IncomingTransfer) {
	// Several transfers to our addresses in one transaction add up, the way
	// manual settlement counts them.
	batch := map[string]*autoSettleTransfer{}
	var order []string
	for _, tr := range found {
		hash, err := chainverify.NormalizeTxHash(tr.TxHash)
		if err != nil {
			continue
		}
		if _, done := q.skipped[hash]; done {
			continue
		}
		if _, queued := q.transfers[hash]; queued {
			continue
		}
		if !now.Before(tr.BlockTime.Add(autoSettleRivalTTL)) {
			continue
		}
		if t, ok := batch[hash]; ok {
			t.amount = t.amount.Add(tr.Amount)
			t.multipleRecipients = t.multipleRecipients || !chainverify.SameAddress(network, t.to, tr.To)
			continue
		}
		to := tr.To
		for _, addr := range addresses {
			if chainverify.SameAddress(network, addr, tr.To) {
				to = addr
				break
			}
		}
		batch[hash] = &autoSettleTransfer{
			hash:      hash,
			network:   network,
			token:     tr.Token,
			to:        to,
			amount:    tr.Amount,
			blockTime: tr.BlockTime,
		}
		order = append(order, hash)
	}
	for _, h := range order {
		q.transfers[h] = batch[h]
	}
}

// expire gives up on transfers that stayed undecided too long, leaving a trace
// on the orders they may belong to. One that never got as far as naming an
// order stays, so that the coming pass can still compare it with the others.
func (a *usdtAutoSettler) expire(ctx context.Context, s *PaymentService) {
	now := a.now()
	for _, q := range a.queues {
		for h, t := range q.transfers {
			if now.Before(t.deadline()) {
				continue
			}
			switch {
			case t.unrecorded != nil:
				q.giveToAdmin(ctx, s, t, *t.unrecorded)
			case t.lastReason != "" && len(t.lastOrders) > 0:
				q.giveToAdmin(ctx, s, t, skipDecision("RETRY_TIMED_OUT", t.lastReason, t.lastOrders...))
			case !now.Before(t.blockTime.Add(autoSettleRivalTTL)):
				slog.Warn("[USDTAutoSettle] transfer left unsettled", "tx", h, "amount", t.amount.String())
				delete(q.transfers, h)
			}
		}
		if len(q.skipped) > 10000 {
			q.skipped = map[string]struct{}{}
		}
	}
}

// giveToAdmin ends the automatic handling of a transfer. The audit lines are
// what keeps its orders manual later on, so until they are written the transfer
// stays queued with its verdict and holds those orders back itself.
func (q *autoSettleQueue) giveToAdmin(ctx context.Context, s *PaymentService, t *autoSettleTransfer, d autoSettleDecision) {
	if err := recordAutoSettleSkip(ctx, s, t, d); err != nil {
		slog.Error("[USDTAutoSettle] could not record the manual decision, will retry", "tx", t.hash, "orders", d.orderIDs, "error", err)
		t.unrecorded = &d
		return
	}
	delete(q.transfers, t.hash)
	q.skipped[t.hash] = struct{}{}
}

// unrecordedVerdict returns the transfer whose unwritten verdict names the
// order. It looks at every queue: the transfer may have paid an address or
// network the instance no longer uses, and then no pass visits it.
func (a *usdtAutoSettler) unrecordedVerdict(orderID int64) string {
	for _, q := range a.queues {
		for h, t := range q.transfers {
			if t.unrecorded != nil && slices.Contains(t.unrecorded.orderIDs, orderID) {
				return h
			}
		}
	}
	return ""
}

// recordAutoSettleSkip writes one audit line per candidate order so the admin sees in
// the order history why a payment was not settled automatically. It must not be
// lost to the pass running out of time.
func recordAutoSettleSkip(ctx context.Context, s *PaymentService, t *autoSettleTransfer, d autoSettleDecision) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	slog.Warn("[USDTAutoSettle] transfer needs manual settlement", "tx", t.hash, "amount", t.amount.String(), "reason", d.reason, "orders", d.orderIDs)
	var errs []error
	for _, id := range d.orderIDs {
		// A restart rescans recent blocks; report each transfer once.
		reported, err := autoSettleSkipExists(ctx, s.entClient, id, t.hash)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if reported {
			continue
		}
		errs = append(errs, writePaymentAudit(ctx, s.entClient, id, auditActionAutoSkipped, autoSettleOperator, map[string]any{
			"txHash":         t.hash,
			"network":        t.network,
			"receivedAmount": t.amount.String(),
			"blockTime":      t.blockTime.UTC().Format(time.RFC3339),
			"reason":         d.reason,
			"detail":         d.detail,
		}))
	}
	return errors.Join(errs...)
}

type autoSettleDecisionKind int

const (
	autoSettleRetry autoSettleDecisionKind = iota
	autoSettleDone
	autoSettleDrop
	autoSettleSkip
)

type autoSettleDecision struct {
	kind     autoSettleDecisionKind
	reason   string
	detail   string
	orderIDs []int64
}

func retryDecision(reason string, orderIDs ...int64) autoSettleDecision {
	return autoSettleDecision{kind: autoSettleRetry, reason: reason, orderIDs: orderIDs}
}

func skipDecision(reason, detail string, orderIDs ...int64) autoSettleDecision {
	return autoSettleDecision{kind: autoSettleSkip, reason: reason, detail: detail, orderIDs: orderIDs}
}

// autoSettlePass caches gateway reads for one instance pass.
type autoSettlePass struct {
	svc     *PaymentService
	settler payment.OnChainSettlementProvider
	ledger  payment.GatewayLedgerProvider
	scanner incomingScanner
	// all holds every recent order of the instance, whatever became of it;
	// orders the USDT-quoted ones still unpaid or already settled from chain data.
	all          []*dbent.PaymentOrder
	orders       []*dbent.PaymentOrder
	targets      map[int64]*payment.OnChainSettlementTarget
	targetErr    map[int64]error
	gateway      map[string][]payment.GatewayOrder
	gatewaySince map[string]time.Time
	now          func() time.Time
	addresses    []string
}

type autoSettleCandidate struct {
	order    *dbent.PaymentOrder
	target   *payment.OnChainSettlementTarget
	expected decimal.Decimal
}

func autoSettleTolerance(expected decimal.Decimal) decimal.Decimal {
	return decimal.Max(expected.Mul(autoSettleToleranceRatio), autoSettleToleranceFloor)
}

func withinAutoSettleTolerance(amount, expected decimal.Decimal) bool {
	return amount.Sub(expected).Abs().LessThanOrEqual(autoSettleTolerance(expected))
}

// createdBeforeTransfer compares at the chain's precision: an order created in
// the very second of the transfer counts as created before it.
func createdBeforeTransfer(o *dbent.PaymentOrder, t *autoSettleTransfer) bool {
	return !o.CreatedAt.Truncate(time.Second).After(t.blockTime)
}

func inAutoSettleWindow(o *dbent.PaymentOrder, t *autoSettleTransfer) bool {
	return createdBeforeTransfer(o, t) && !t.blockTime.After(o.ExpiresAt.Add(autoSettleGraceAfterExpiry))
}

// decide attributes every transfer first and only then checks whether it may be
// credited, so that two transfers pointing at one order are seen together
// whatever their hashes and even if one of them could not be credited anyway.
func (p *autoSettlePass) decide(ctx context.Context, q *autoSettleQueue, hashes []string) map[string]autoSettleDecision {
	decisions := make(map[string]autoSettleDecision, len(hashes))
	chosen := map[string]*autoSettleAttribution{}
	byOrder := map[int64][]string{}
	// Transfers without a verdict of their own may still pay a chosen order.
	var open []string
	for _, h := range hashes {
		c, decision := p.attribute(ctx, q.transfers[h])
		if c != nil {
			chosen[h] = c
			byOrder[c.order.ID] = append(byOrder[c.order.ID], h)
			continue
		}
		decisions[h] = decision
		if decision.kind != autoSettleDrop {
			open = append(open, h)
		}
	}
	for _, h := range hashes {
		c, ok := chosen[h]
		if !ok {
			continue
		}
		if rivals := byOrder[c.order.ID]; len(rivals) > 1 {
			decisions[h] = skipDecision("MULTIPLE_TRANSFERS", "several transfers match this order: "+strings.Join(rivals, ", "), c.order.ID)
			continue
		}
		if rival := rivalDecision(q, open, decisions, c.autoSettleCandidate); rival != nil {
			decisions[h] = *rival
			continue
		}
		if obstacle := p.obstacle(ctx, q.transfers[h], c); obstacle != nil {
			decisions[h] = *obstacle
			continue
		}
		decisions[h] = p.settle(ctx, q.transfers[h], c.autoSettleCandidate)
	}
	return decisions
}

// rivalDecision holds an order back while another transfer that fits it is
// undecided, and disputes it when that transfer was given to an admin.
func rivalDecision(q *autoSettleQueue, open []string, decisions map[string]autoSettleDecision, c autoSettleCandidate) *autoSettleDecision {
	var wait *autoSettleDecision
	for _, h := range open {
		t := q.transfers[h]
		// A verdict binds every order it names, whether or not the amount fits.
		if decisions[h].kind == autoSettleSkip && slices.Contains(decisions[h].orderIDs, c.order.ID) {
			d := skipDecision("ALREADY_MANUAL", "transfer "+h+" already sent this order to an admin", c.order.ID)
			return &d
		}
		if !inAutoSettleWindow(c.order, t) || !withinAutoSettleTolerance(t.amount, c.expected) {
			continue
		}
		if decisions[h].kind == autoSettleSkip {
			d := skipDecision("MULTIPLE_TRANSFERS", "transfer "+h+" needs an admin and may pay the same order", c.order.ID)
			return &d
		}
		d := retryDecision("", c.order.ID)
		if decisions[h].reason != "" {
			d = retryDecision("transfer "+h+" could not be checked and may pay the same order", c.order.ID)
		}
		if wait == nil || d.reason != "" {
			wait = &d
		}
	}
	return wait
}

// autoSettleAttribution is the order a transfer pays, with what was read to
// find it.
type autoSettleAttribution struct {
	autoSettleCandidate
	candidates    []autoSettleCandidate
	gatewayOrders []payment.GatewayOrder
}

// attribute finds the one order a transfer pays. It returns either that order
// or the decision to take without one.
func (p *autoSettlePass) attribute(ctx context.Context, t *autoSettleTransfer) (*autoSettleAttribution, autoSettleDecision) {
	// First: the verdict may name other orders than the one that got the hash.
	if t.unrecorded != nil {
		return nil, *t.unrecorded
	}
	if usedBy, err := p.svc.orderUsingTxHash(ctx, t.hash); err != nil {
		return nil, retryDecision("claim lookup failed: " + err.Error())
	} else if usedBy != "" {
		return nil, autoSettleDecision{kind: autoSettleDrop}
	}

	candidates, undecided := p.candidates(ctx, t)
	if undecided != nil {
		return nil, *undecided
	}
	if len(candidates) == 0 {
		return nil, autoSettleDecision{kind: autoSettleDrop}
	}
	ids := make([]int64, 0, len(candidates))
	users := map[int64]struct{}{}
	for _, c := range candidates {
		ids = append(ids, c.order.ID)
		users[c.order.UserID] = struct{}{}
	}

	// Until every order it could pay has expired, the gateway may still
	// recognize the transfer. Judging ambiguity earlier would give it up.
	for _, c := range candidates {
		if !manualSettleAllowedStatus(c.order.Status) {
			continue
		}
		if p.now().Before(c.order.ExpiresAt) {
			return nil, retryDecision("")
		}
		if c.order.Status == OrderStatusPending {
			return nil, retryDecision(fmt.Sprintf("order %d is past its expiry but still pending", c.order.ID), ids...)
		}
	}

	gatewayOrders, err := p.gatewayOrders(ctx, t)
	if err != nil {
		return nil, retryDecision("gateway ledger unavailable: "+err.Error(), ids...)
	}
	for _, g := range gatewayOrders {
		if sameTxHash(g.TxHash, t.hash) {
			// The gateway matched this transfer itself; its callback settles
			// whichever order it belongs to.
			return nil, autoSettleDecision{kind: autoSettleDrop}
		}
	}

	if t.multipleRecipients {
		return nil, skipDecision("MULTIPLE_RECEIVING_ADDRESSES", "one transaction pays several receiving addresses; verify each transfer before settling", ids...)
	}
	if len(users) > 1 {
		return nil, skipDecision("AMBIGUOUS_ORDERS", "several users have open orders matching this amount", ids...)
	}
	// One payer with several orders: the newest one is the one they were paying.
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].order.CreatedAt.After(candidates[j].order.CreatedAt) })
	chosen := candidates[0]
	if !manualSettleAllowedStatus(chosen.order.Status) {
		return nil, skipDecision("MULTIPLE_TRANSFERS", "this order was already settled by another transfer", chosen.order.ID)
	}
	return &autoSettleAttribution{chosen, candidates, gatewayOrders}, autoSettleDecision{}
}

// obstacle reports why an attributed transfer may not be credited, or nil.
func (p *autoSettlePass) obstacle(ctx context.Context, t *autoSettleTransfer, a *autoSettleAttribution) *autoSettleDecision {
	if hash := p.svc.usdtAutoSettler.unrecordedVerdict(a.order.ID); hash != "" {
		d := skipDecision("ALREADY_MANUAL", "transfer "+hash+" already sent this order to an admin", a.order.ID)
		return &d
	}
	if !p.now().Before(t.deadline()) {
		d := skipDecision("RETRY_TIMED_OUT", "not settled within three hours of the transfer", a.order.ID)
		return &d
	}
	if decision := p.gatewayConflict(t, a.candidates, a.autoSettleCandidate, a.gatewayOrders); decision != nil {
		return decision
	}
	if reason := gatewayEvidenceProblem(t, a.autoSettleCandidate, a.gatewayOrders); reason != "" {
		d := retryDecision(reason, a.order.ID)
		return &d
	}
	return p.ambushGuard(ctx, t, a.autoSettleCandidate)
}

// candidates lists the orders whose window and amount fit the transfer. An
// order whose quote cannot be read might be one of them, so it blocks a verdict;
// the verdict still names every order that does fit, for the trace on expiry.
func (p *autoSettlePass) candidates(ctx context.Context, t *autoSettleTransfer) ([]autoSettleCandidate, *autoSettleDecision) {
	var out []autoSettleCandidate
	var blocked *autoSettleDecision
	block := func(o *dbent.PaymentOrder, reason string) {
		if blocked == nil {
			d := retryDecision(reason)
			blocked = &d
		}
		blocked.orderIDs = append(blocked.orderIDs, o.ID)
	}
	for _, o := range p.orders {
		if !inAutoSettleWindow(o, t) {
			continue
		}
		target, err := p.target(ctx, o)
		if err != nil {
			block(o, fmt.Sprintf("gateway quote of order %d unavailable: %v", o.ID, err))
			continue
		}
		expected, err := decimal.NewFromString(strings.TrimSpace(target.ExpectedAmount))
		if err != nil || !expected.IsPositive() || strings.TrimSpace(target.Network) == "" || strings.TrimSpace(target.Token) == "" {
			block(o, fmt.Sprintf("gateway quote of order %d is incomplete", o.ID))
			continue
		}
		if chainverify.NormalizeNetwork(target.Network) != t.network || !strings.EqualFold(target.Token, t.token) {
			continue
		}
		if withinAutoSettleTolerance(t.amount, expected) {
			out = append(out, autoSettleCandidate{order: o, target: target, expected: expected})
		}
	}
	if blocked != nil {
		for _, c := range out {
			blocked.orderIDs = append(blocked.orderIDs, c.order.ID)
		}
		return nil, blocked
	}
	return out, nil
}

func (p *autoSettlePass) settle(ctx context.Context, t *autoSettleTransfer, c autoSettleCandidate) autoSettleDecision {
	transfers, err := p.scanner.Transfers(ctx, t.network, t.hash)
	if err != nil {
		if errors.Is(err, chainverify.ErrTxFailed) {
			return autoSettleDecision{kind: autoSettleDrop}
		}
		return retryDecision("verify transaction: "+err.Error(), c.order.ID)
	}
	matched, received := matchSettlementTransfers(transfers, t.network, c.target)
	if len(matched) == 0 {
		return retryDecision("verified transaction pays none of the order's addresses", c.order.ID)
	}
	for _, tr := range matched[1:] {
		if !chainverify.SameAddress(t.network, matched[0].To, tr.To) {
			return autoSettleDecision{kind: autoSettleSkip, reason: "MULTIPLE_RECEIVING_ADDRESSES", detail: "verified transaction pays several receiving addresses; verify each transfer before settling", orderIDs: []int64{c.order.ID}}
		}
	}
	// The receipt is a second, independent read. The order was picked from the
	// scanned values, so crediting different ones would bypass that decision.
	if !chainverify.SameAddress(t.network, matched[0].To, t.to) || matched[0].BlockTime.Unix() != t.blockTime.Unix() || !received.Equal(t.amount) {
		return retryDecision("verified transaction differs from the scanned transfer", c.order.ID)
	}
	if paidBy, err := hashlessPaidOrderNear(ctx, p.svc.entClient, matched[0].BlockTime, c.order.ID); err != nil {
		return retryDecision("hashless check: "+err.Error(), c.order.ID)
	} else if paidBy != 0 {
		return autoSettleDecision{kind: autoSettleSkip, reason: "HASHLESS_PAYMENT_NEARBY", detail: fmt.Sprintf("order %d was credited around this time without a transaction hash", paidBy), orderIDs: []int64{c.order.ID}}
	}
	// Re-read: the order may have been paid by the gateway since the pass began.
	fresh, err := p.svc.entClient.PaymentOrder.Get(ctx, c.order.ID)
	if err != nil {
		return retryDecision("reload order: "+err.Error(), c.order.ID)
	}
	if !manualSettleAllowedStatus(fresh.Status) {
		return p.settledMeanwhile(ctx, t, fresh)
	}
	if !p.now().Before(t.deadline()) {
		return retryDecision("settlement deadline passed", c.order.ID)
	}
	outcome, err := p.svc.commitChainSettlement(ctx, fresh, chainSettlement{
		txHash:       t.hash,
		network:      t.network,
		transfers:    matched,
		received:     received,
		expected:     c.expected,
		quoteNetwork: c.target.Network,
		tradeNo:      strings.TrimSpace(fresh.PaymentTradeNo),
		operator:     autoSettleOperator,
		claimSource:  claimSourceAuto,
		auditAction:  auditActionAutoSettled,
		expired:      func() bool { return !p.now().Before(t.deadline()) },
	})
	if err != nil {
		// Somebody else may have settled the order while this waited for the lock.
		if cur, getErr := p.svc.entClient.PaymentOrder.Get(ctx, c.order.ID); getErr != nil {
			return retryDecision("reload order: "+getErr.Error(), c.order.ID)
		} else if !manualSettleAllowedStatus(cur.Status) {
			return p.settledMeanwhile(ctx, t, cur)
		}
		switch infraerrors.Reason(err) {
		case reviewPendingReason:
			return skipDecision(reviewPendingReason, err.Error(), c.order.ID)
		case settleDeadlineReason:
			return retryDecision("settlement deadline passed", c.order.ID)
		}
		return skipDecision("SETTLE_FAILED", err.Error(), c.order.ID)
	}
	slog.Info("[USDTAutoSettle] order settled", "orderID", fresh.ID, "tx", t.hash, "received", received.String(), "expected", c.expected.String(), "credited", outcome.creditedAmount)
	if outcome.fulfillErr != nil {
		slog.Error("[USDTAutoSettle] fulfillment failed after settlement", "orderID", fresh.ID, "error", outcome.fulfillErr)
	}
	return autoSettleDecision{kind: autoSettleDone}
}

// settledMeanwhile handles an order that was paid while its transfer was being
// verified. Settled from chain data by another transaction, this one is a
// second payment somebody has to look at.
func (p *autoSettlePass) settledMeanwhile(ctx context.Context, t *autoSettleTransfer, o *dbent.PaymentOrder) autoSettleDecision {
	if usedBy, err := p.svc.orderUsingTxHash(ctx, t.hash); err != nil {
		return retryDecision("claim lookup failed: "+err.Error(), o.ID)
	} else if usedBy == "" && PaymentOrderSettledBy(o) != "" {
		return skipDecision("MULTIPLE_TRANSFERS", "this order was settled by another transfer in the meantime", o.ID)
	}
	return autoSettleDecision{kind: autoSettleDrop}
}

func (p *autoSettlePass) target(ctx context.Context, o *dbent.PaymentOrder) (*payment.OnChainSettlementTarget, error) {
	if t, ok := p.targets[o.ID]; ok {
		return t, nil
	}
	// One failure per order and pass; a slow gateway must not eat the pass.
	if err, ok := p.targetErr[o.ID]; ok {
		return nil, err
	}
	t, err := p.settler.OnChainSettlementTarget(ctx, strings.TrimSpace(o.PaymentTradeNo))
	if err != nil {
		if p.targetErr == nil {
			p.targetErr = map[int64]error{}
		}
		p.targetErr[o.ID] = err
		return nil, err
	}
	p.targets[o.ID] = t
	return t, nil
}

func (p *autoSettlePass) gatewayOrders(ctx context.Context, t *autoSettleTransfer) ([]payment.GatewayOrder, error) {
	// Discovery time and block time can be far apart. Cache only the interval
	// actually queried and extend it whenever an older transfer needs it.
	key := strings.ToLower(t.network + "/" + t.token + "/" + t.to)
	from := t.blockTime.Add(-autoSettleGatewayLookback)
	orders, ok := p.gateway[key]
	since, covered := p.gatewaySince[key]
	if !ok || !covered || from.Before(since) {
		var err error
		orders, err = p.ledger.GatewayOrdersSince(ctx, t.network, t.token, t.to, from)
		if err != nil {
			return nil, err
		}
		if p.gateway == nil {
			p.gateway = make(map[string][]payment.GatewayOrder)
		}
		if p.gatewaySince == nil {
			p.gatewaySince = make(map[string]time.Time)
		}
		p.gateway[key] = orders
		p.gatewaySince[key] = from
	}
	out := make([]payment.GatewayOrder, 0, len(orders))
	for _, g := range orders {
		if !g.CreatedAt.Before(from) {
			out = append(out, g)
		}
	}
	return out, nil
}

// usdtAutoSettleReady reports whether the auto-settler will watch this
// instance, with the same checks autoSettleInstance applies.
func usdtAutoSettleReady(inst *dbent.PaymentProviderInstance, cfg map[string]string) bool {
	if inst == nil || !isUSDTQuotedConfig(inst.ProviderKey, cfg) {
		return false
	}
	prov, err := createPaymentProviderFromInstance(inst.ProviderKey, strconv.FormatInt(int64(inst.ID), 10), cfg)
	if err != nil {
		return false
	}
	ledger, ok := prov.(payment.GatewayLedgerProvider)
	if !ok || !ledger.AutoSettleConfigured() {
		return false
	}
	if _, ok := prov.(payment.OnChainSettlementProvider); !ok {
		return false
	}
	network, token, addresses := ledger.AutoSettleScope()
	return chainverify.ScanSupported(network) && token != "" && len(addresses) > 0
}

func containsAddress(network string, addresses []string, addr string) bool {
	for _, a := range addresses {
		if chainverify.SameAddress(network, a, addr) {
			return true
		}
	}
	return false
}

func sameTxHash(a, b string) bool {
	na, errA := chainverify.NormalizeTxHash(a)
	nb, errB := chainverify.NormalizeTxHash(b)
	return errA == nil && errB == nil && na == nb
}
