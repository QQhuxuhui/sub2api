//go:build unit

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/payment"
)

func TestEpusdtGatewayOrdersSinceLogsInAndPagesUntilWindowStart(t *testing.T) {
	var logins, lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case epusdtAdminLoginPath:
			logins.Add(1)
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "reader", body["username"])
			require.Equal(t, "pw", body["password"])
			_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":{"token":"jwt-1","username":"reader","user_id":2}}`))
		case epusdtAdminOrdersPath:
			lists.Add(1)
			require.Equal(t, "Bearer jwt-1", r.Header.Get("Authorization"))
			q := r.URL.Query()
			require.Equal(t, "binance", q.Get("network"))
			require.Equal(t, "USDT", q.Get("token"))
			require.Equal(t, "0xabc", q.Get("address"))
			require.Equal(t, "1793062800", q.Get("start_at"), "the gateway filters the window server-side")
			_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":{"list":[
				{"trade_id":"t3","order_id":"tomapi-9","actual_amount":150,"receive_address":"0xabc","token":"USDT","network":"binance","status":1,"created_at":"2026-10-27 09:50:00"},
				{"trade_id":"t2","order_id":"sub2_x","block_transaction_id":"0xdead","actual_amount":149.93,"receive_address":"0xabc","token":"USDT","network":"binance","status":2,"created_at":"2026-10-27 09:40:00"},
				{"trade_id":"t1","order_id":"old","actual_amount":10,"receive_address":"0xabc","token":"USDT","network":"binance","status":3,"created_at":"2026-10-27 06:00:00"}
			],"total":3,"page":1,"page_size":200}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := epusdtTestConfig(srv.URL)
	cfg["adminUsername"] = "reader"
	cfg["adminPassword"] = "pw"
	cfg["network"] = "binance"
	cfg["token"] = "usdt"
	cfg["receiveAddresses"] = "TP525BEN7X9N1pfkVdc9Pv1W43M2LzU6pe, 0x4c1349a30c3a91d2cd69329c48dfb02c10d812c7"
	e, err := NewEpusdt("1", cfg)
	require.NoError(t, err)
	require.True(t, e.AutoSettleConfigured())
	network, token, addresses := e.AutoSettleScope()
	require.Equal(t, "binance", network)
	require.Equal(t, "USDT", token)
	require.Equal(t, []string{"0x4c1349a30c3a91d2cd69329c48dfb02c10d812c7"}, addresses, "TRON addresses do not belong to a BSC scan")

	since := time.Date(2026, 10, 27, 9, 0, 0, 0, epusdtGatewayZone)
	orders, err := e.GatewayOrdersSince(context.Background(), "binance", "USDT", "0xabc", since)
	require.NoError(t, err)
	require.Len(t, orders, 2, "orders before the window are cut off")
	require.Equal(t, payment.GatewayOrderWaiting, orders[0].Status)
	require.Equal(t, "150", orders[0].ActualAmount.String())
	require.Equal(t, payment.GatewayOrderPaid, orders[1].Status)
	require.Equal(t, "0xdead", orders[1].TxHash)
	require.Equal(t, time.Date(2026, 10, 27, 1, 40, 0, 0, time.UTC), orders[1].CreatedAt.UTC())

	_, err = e.GatewayOrdersSince(context.Background(), "binance", "USDT", "0xabc", since)
	require.NoError(t, err)
	require.Equal(t, int32(1), logins.Load(), "the login token is reused")
	require.Equal(t, int32(2), lists.Load())
}

func TestEpusdtAdminLoginMustBeComplete(t *testing.T) {
	cfg := epusdtTestConfig("https://pay.example")
	cfg["adminUsername"] = "reader"
	_, err := NewEpusdt("1", cfg)
	require.ErrorContains(t, err, "adminUsername and adminPassword")

	delete(cfg, "adminUsername")
	e, err := NewEpusdt("1", cfg)
	require.NoError(t, err)
	require.False(t, e.AutoSettleConfigured())
}

// The deployed gateway sends created_at as a bare clock time. Without the date
// every auto-settle pass failed with "bad created_at" and deferred forever.
func TestParseEpusdtGatewayTimeResolvesClockOnlyValues(t *testing.T) {
	at := func(d, h, m, s int) time.Time { return time.Date(2026, 11, d, h, m, s, 0, epusdtGatewayZone) }
	for _, tc := range []struct {
		name, raw  string
		since, now time.Time
		want       time.Time
		err        string
	}{
		{"same day", "09:34:05", at(15, 6, 35, 0), at(15, 9, 46, 0), at(15, 9, 34, 5), ""},
		{"same second as the window start", "06:35:00", at(15, 6, 35, 0).Add(500), at(15, 9, 46, 0), at(15, 6, 35, 0), ""},
		{"after midnight", "00:10:00", at(14, 22, 0, 0), at(15, 1, 0, 0), at(15, 0, 10, 0), ""},
		{"before midnight, UTC window", "23:10:00", at(14, 22, 0, 0).UTC(), at(15, 1, 0, 0), at(14, 23, 10, 0), ""},
		{"with a date", " 2026-11-10 09:40:00 ", at(14, 22, 0, 0), at(15, 1, 0, 0), at(10, 9, 40, 0), ""},
		{"slightly ahead of our clock", "01:01:30", at(14, 22, 0, 0), at(15, 1, 0, 0), at(15, 1, 1, 30), ""},
		{"window of a day", "09:34:05", at(14, 1, 0, 0), at(15, 1, 0, 0), time.Time{}, "exceeds a day"},
		{"in the future", "05:00:00", at(14, 22, 0, 0), at(15, 1, 0, 0), time.Time{}, "outside the window"},
		{"garbage", "yesterday", at(14, 22, 0, 0), at(15, 1, 0, 0), time.Time{}, "bad created_at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseEpusdtGatewayTime(tc.raw, tc.since, tc.now)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.True(t, tc.want.Equal(got), "got %s", got)
		})
	}
}

func TestEpusdtGatewayOrdersSinceRefusesDoubtfulLists(t *testing.T) {
	row := func(id, clock string) string {
		return fmt.Sprintf(`{"trade_id":%q,"actual_amount":150,"receive_address":"0xabc","token":"USDT","network":"binance","status":3,"created_at":"2026-10-27 %s"}`, id, clock)
	}
	page := func(total string, rows ...string) string {
		return `{"list":[` + strings.Join(rows, ",") + `]` + total + `}`
	}
	total := func(n int) string { return `,"total":` + strconv.Itoa(n) }
	full := row("a", "09:50:00")
	for _, tc := range []struct {
		name  string
		pages []string
		want  int
		err   string
	}{
		{"nothing in the window", []string{page(total(0))}, 0, ""},
		{"several pages, times out of order", []string{page(total(3), row("a", "09:10:00"), row("b", "08:00:00")), page(total(3), row("c", "09:50:00"))}, 2, ""},
		{"no total", []string{page("", full)}, 0, "no total"},
		{"rows missing", []string{page(total(2), full), page(total(2))}, 0, "read 1 of 2"},
		{"page repeated", []string{page(total(2), full), page(total(2), full)}, 0, "read 1 of 2"},
		{"total grows while paging", []string{page(total(2), full), page(total(3), row("b", "09:40:00")), page(total(3))}, 0, "read 2 of 3"},
		{"too many", []string{page(total(9), row("a", "09:00:00")), page(total(9), row("b", "09:00:00")), page(total(9), row("c", "09:00:00")), page(total(9), row("d", "09:00:00")), page(total(9), row("e", "09:00:00"))}, 0, "more than"},
		{"no trade id", []string{page(total(1), row("", "09:50:00"))}, 0, "missing fields"},
		{"no amount", []string{page(total(1), strings.Replace(full, `"actual_amount":150,`, "", 1))}, 0, "missing fields"},
		{"no status", []string{page(total(1), strings.Replace(full, `"status":3,`, "", 1))}, 0, "missing fields"},
		{"no address", []string{page(total(1), strings.Replace(full, `"0xabc"`, `""`, 1))}, 0, "missing fields"},
		{"no token", []string{page(total(1), strings.Replace(full, `"USDT"`, `""`, 1))}, 0, "missing fields"},
		{"no network", []string{page(total(1), strings.Replace(full, `"binance"`, `""`, 1))}, 0, "missing fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data := `{"token":"jwt"}`
				if r.URL.Path == epusdtAdminOrdersPath {
					n, _ := strconv.Atoi(r.URL.Query().Get("page"))
					data = tc.pages[n-1]
				}
				_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":` + data + `}`))
			}))
			defer srv.Close()
			cfg := epusdtTestConfig(srv.URL)
			cfg["adminUsername"], cfg["adminPassword"] = "reader", "pw"
			e, err := NewEpusdt("1", cfg)
			require.NoError(t, err)
			got, err := e.GatewayOrdersSince(context.Background(), "binance", "USDT", "0xabc", time.Date(2026, 10, 27, 9, 0, 0, 0, epusdtGatewayZone))
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, tc.want)
		})
	}
}
