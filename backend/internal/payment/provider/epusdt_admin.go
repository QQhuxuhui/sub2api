package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

// The gateway's admin API is the only place that knows about orders of every
// merchant sharing the same wallet. Auto-settlement reads it to make sure a
// short transfer cannot belong to another site's order; it needs a gateway
// admin login (adminUsername/adminPassword on the instance) and is disabled
// without one.

const (
	epusdtAdminLoginPath  = "/admin/api/v1/auth/login"
	epusdtAdminOrdersPath = "/admin/api/v1/orders"
	epusdtAdminPageSize   = 200
	epusdtAdminMaxPages   = 5
	epusdtAdminClockSkew  = 2 * time.Minute
	// Gateway timestamps are rendered in its local zone without an offset;
	// the deployment runs on Asia/Shanghai.
	epusdtAdminTokenTTL = 30 * time.Minute
)

var epusdtGatewayZone = time.FixedZone("CST", 8*3600)

var (
	epusdtAdminTokensMu sync.Mutex
	epusdtAdminTokens   = map[string]epusdtAdminToken{}
)

type epusdtAdminToken struct {
	token   string
	expires time.Time
}

// AutoSettleConfigured reports whether a gateway admin login is configured.
func (e *Epusdt) AutoSettleConfigured() bool {
	return e != nil && e.config["adminUsername"] != "" && e.config["adminPassword"] != ""
}

// AutoSettleScope returns the instance's locked chain and the configured
// receiving addresses on it.
func (e *Epusdt) AutoSettleScope() (string, string, []string) {
	network := strings.ToLower(e.config["network"])
	var addresses []string
	for _, addr := range strings.FieldsFunc(e.config["receiveAddresses"], func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' '
	}) {
		addr = strings.TrimSpace(addr)
		if network != "tron" && (!strings.HasPrefix(strings.ToLower(addr), "0x") || len(addr) != 42) {
			continue
		}
		if network == "tron" && !strings.HasPrefix(addr, "T") {
			continue
		}
		addresses = append(addresses, addr)
	}
	return network, strings.ToUpper(e.config["token"]), addresses
}

// GatewayOrdersSince lists gateway orders (all merchants, including chain
// sub-orders) paying into address on network/token created at or after since.
// Money is attributed from this list, so anything that leaves its completeness
// or a row's meaning in doubt is an error rather than a shorter list.
func (e *Epusdt) GatewayOrdersSince(ctx context.Context, network, token, address string, since time.Time) ([]payment.GatewayOrder, error) {
	if !e.AutoSettleConfigured() {
		return nil, fmt.Errorf("epusdt admin login not configured")
	}
	since = since.Truncate(time.Second)
	now := time.Now()
	var out []payment.GatewayOrder
	seen := map[string]struct{}{}
	total := 0
	for page := 1; page <= epusdtAdminMaxPages; page++ {
		q := url.Values{}
		q.Set("network", strings.ToLower(network))
		q.Set("token", strings.ToUpper(token))
		q.Set("address", address)
		// The gateway filters on start_at (unix seconds, inclusive). It is what
		// makes clock-only created_at values resolvable below.
		q.Set("start_at", strconv.FormatInt(since.Unix(), 10))
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", strconv.Itoa(epusdtAdminPageSize))
		var data struct {
			List  []epusdtAdminOrderRow `json:"list"`
			Total *int                  `json:"total"`
		}
		if err := e.adminGet(ctx, epusdtAdminOrdersPath+"?"+q.Encode(), &data); err != nil {
			return nil, err
		}
		if data.Total == nil {
			return nil, fmt.Errorf("epusdt admin orders: page %d has no total", page)
		}
		total = max(total, *data.Total)
		progressed := false
		for _, row := range data.List {
			order, err := row.gatewayOrder(since, now)
			if err != nil {
				return nil, err
			}
			if _, dup := seen[order.TradeNo]; dup {
				continue
			}
			seen[order.TradeNo] = struct{}{}
			progressed = true
			if !order.CreatedAt.Before(since) {
				out = append(out, order)
			}
		}
		if len(seen) >= total {
			return out, nil
		}
		if !progressed {
			return nil, fmt.Errorf("epusdt admin orders: read %d of %d orders", len(seen), total)
		}
	}
	return nil, fmt.Errorf("epusdt admin orders: more than %d orders in the window", epusdtAdminPageSize*epusdtAdminMaxPages)
}

type epusdtAdminOrderRow struct {
	TradeID            string   `json:"trade_id"`
	OrderID            string   `json:"order_id"`
	ParentTradeID      string   `json:"parent_trade_id"`
	BlockTransactionID string   `json:"block_transaction_id"`
	ActualAmount       *float64 `json:"actual_amount"`
	ReceiveAddress     string   `json:"receive_address"`
	Token              string   `json:"token"`
	Network            string   `json:"network"`
	Status             *int     `json:"status"`
	CreatedAt          string   `json:"created_at"`
}

func (r epusdtAdminOrderRow) gatewayOrder(since, now time.Time) (payment.GatewayOrder, error) {
	tradeNo := strings.TrimSpace(r.TradeID)
	if tradeNo == "" || r.ActualAmount == nil || r.Status == nil ||
		strings.TrimSpace(r.ReceiveAddress) == "" || strings.TrimSpace(r.Token) == "" || strings.TrimSpace(r.Network) == "" {
		return payment.GatewayOrder{}, fmt.Errorf("epusdt admin orders: order %q is missing fields", tradeNo)
	}
	created, err := parseEpusdtGatewayTime(r.CreatedAt, since, now)
	if err != nil {
		return payment.GatewayOrder{}, err
	}
	return payment.GatewayOrder{
		TradeNo:        tradeNo,
		OrderID:        strings.TrimSpace(r.OrderID),
		ParentTradeNo:  strings.TrimSpace(r.ParentTradeID),
		TxHash:         strings.TrimSpace(r.BlockTransactionID),
		ActualAmount:   decimal.NewFromFloat(*r.ActualAmount),
		ReceiveAddress: strings.TrimSpace(r.ReceiveAddress),
		Token:          strings.ToUpper(strings.TrimSpace(r.Token)),
		Network:        strings.ToLower(strings.TrimSpace(r.Network)),
		Status:         epusdtGatewayStatus(*r.Status),
		CreatedAt:      created,
	}, nil
}

// parseEpusdtGatewayTime reads an order's created_at. The gateway renders it
// in its local zone, and the admin API as deployed sends only the clock part
// ("09:34:05") with no date. Rows are already filtered to created_at >= since,
// so a clock-only value is the first instant at or after since with that time
// of day; that is unambiguous only while the window is shorter than a day.
func parseEpusdtGatewayTime(raw string, since, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, epusdtGatewayZone); err == nil {
		return t, nil
	}
	clock, err := time.Parse("15:04:05", raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("epusdt admin orders: bad created_at %q", raw)
	}
	if now.Sub(since) >= 24*time.Hour {
		return time.Time{}, fmt.Errorf("epusdt admin orders: created_at %q has no date and the window exceeds a day", raw)
	}
	start := since.In(epusdtGatewayZone).Truncate(time.Second)
	t := time.Date(start.Year(), start.Month(), start.Day(), clock.Hour(), clock.Minute(), clock.Second(), 0, epusdtGatewayZone)
	if t.Before(start) {
		t = t.AddDate(0, 0, 1)
	}
	// Later than now means the zone or the window filter is not what we assume.
	if t.After(now.Add(epusdtAdminClockSkew)) {
		return time.Time{}, fmt.Errorf("epusdt admin orders: created_at %q falls outside the window", raw)
	}
	return t, nil
}

func epusdtGatewayStatus(status int) string {
	switch status {
	case 1:
		return payment.GatewayOrderWaiting
	case 2:
		return payment.GatewayOrderPaid
	case 3:
		return payment.GatewayOrderExpired
	default:
		return payment.GatewayOrderSelecting
	}
}

func (e *Epusdt) adminGet(ctx context.Context, path string, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := e.adminToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.apiBase()+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		body, status, err := e.do(req)
		if err != nil {
			return fmt.Errorf("epusdt admin: %w", err)
		}
		if status == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if err := decodeEpusdtEnvelope(body, status, out); err != nil {
			return fmt.Errorf("epusdt admin: %w", err)
		}
		return nil
	}
	return fmt.Errorf("epusdt admin: unauthorized")
}

func (e *Epusdt) adminToken(ctx context.Context, refresh bool) (string, error) {
	key := e.apiBase() + "\x00" + e.config["adminUsername"]
	epusdtAdminTokensMu.Lock()
	cached, ok := epusdtAdminTokens[key]
	epusdtAdminTokensMu.Unlock()
	if ok && !refresh && time.Now().Before(cached.expires) {
		return cached.token, nil
	}
	payload, _ := json.Marshal(map[string]string{
		"username": e.config["adminUsername"],
		"password": e.config["adminPassword"],
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.apiBase()+epusdtAdminLoginPath, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	body, status, err := e.do(req)
	if err != nil {
		return "", fmt.Errorf("epusdt admin login: %w", err)
	}
	var data struct {
		Token string `json:"token"`
	}
	if err := decodeEpusdtEnvelope(body, status, &data); err != nil {
		return "", fmt.Errorf("epusdt admin login: %w", err)
	}
	if strings.TrimSpace(data.Token) == "" {
		return "", fmt.Errorf("epusdt admin login: empty token")
	}
	epusdtAdminTokensMu.Lock()
	epusdtAdminTokens[key] = epusdtAdminToken{token: data.Token, expires: time.Now().Add(epusdtAdminTokenTTL)}
	epusdtAdminTokensMu.Unlock()
	return data.Token, nil
}
