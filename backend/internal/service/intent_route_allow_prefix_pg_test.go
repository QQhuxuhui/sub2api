//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// intentAllowTestDSN points every connection of the pool at schema, for both
// URL and key=value DSNs.
func intentAllowTestDSN(dsn, schema string) string {
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " search_path=" + schema
}

func sqlIntentAllowTx(db *sql.DB) intentAllowTx {
	return func(ctx context.Context, fn func(db intentRouteHitDB) error) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
}

// Runs the allow-prefix store's SQL against a real PostgreSQL:
// INTENT_TEMPLATE_PG_DSN=postgres://... go test -tags=integration -run TestIntentAllowPrefixPG ./internal/service/
func TestIntentAllowPrefixPG_Store(t *testing.T) {
	dsn := os.Getenv("INTENT_TEMPLATE_PG_DSN")
	if dsn == "" {
		t.Skip("INTENT_TEMPLATE_PG_DSN not set")
	}
	// Everything happens in a schema of its own, dropped afterwards: the
	// database's real tables are never touched.
	base, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf("intent_allow_prefix_test_%d", time.Now().UnixNano())
	_, err = base.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	db, err := sql.Open("postgres", intentAllowTestDSN(dsn, schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = base.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = base.Close()
	})
	ctx := context.Background()
	var current string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&current))
	require.Equal(t, schema, current, "every pooled connection must use the test schema")
	migration, err := os.ReadFile("../../migrations/262_intent_route_allow_prefixes.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err, "idempotent")

	store := &pgIntentAllowPrefixStore{db: db, tx: sqlIntentAllowTx(db)}
	const limit = 200
	text := func(i int) string { return fmt.Sprintf("allow prefix number %04d with padding", i) }

	first, err := store.create(ctx, "  "+text(0)+" ", normalizeIntentAllowText(text(0), 0), limit)
	require.NoError(t, err)
	require.True(t, first.Enabled)
	require.Zero(t, first.HitCount)
	_, err = store.create(ctx, text(0), normalizeIntentAllowText(text(0), 0), limit)
	require.ErrorIs(t, err, errIntentAllowPrefixDuplicate)

	off, err := store.setEnabled(ctx, first.ID, false)
	require.NoError(t, err)
	require.False(t, off.Enabled)
	_, err = store.create(ctx, text(0), normalizeIntentAllowText(text(0), 0), limit)
	require.ErrorIs(t, err, errIntentAllowPrefixDuplicate, "a disabled entry still blocks its duplicate")
	_, err = store.setEnabled(ctx, 987654, true)
	require.ErrorIs(t, err, errIntentAllowPrefixNotFound)
	require.ErrorIs(t, store.remove(ctx, 987654), errIntentAllowPrefixNotFound)

	// Two instances adding at once: the stored count is their sum.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				require.NoError(t, store.addHits(ctx, first.ID, 3))
			}
		}()
	}
	wg.Wait()
	require.NoError(t, store.addHits(ctx, 987654, 5), "a deleted entry updates nothing and is not recreated")
	items, err := store.list(ctx)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, int64(300), items[0].HitCount)

	// From 199 rows, two transactions race for the last slot.
	for i := 1; i < limit-1; i++ {
		_, err := store.create(ctx, text(i), normalizeIntentAllowText(text(i), 0), limit)
		require.NoError(t, err)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			_, err := store.create(ctx, text(1000+i), normalizeIntentAllowText(text(1000+i), 0), limit)
			results <- err
		}(i)
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a, "one of the two gets the slot")
	require.True(t, errors.Is(b, errIntentAllowPrefixLimit), "the other is refused: %v", b)
	items, err = store.list(ctx)
	require.NoError(t, err)
	require.Len(t, items, limit)
	require.Greater(t, items[0].ID, items[1].ID, "newest first")

	require.NoError(t, store.remove(ctx, first.ID))
	_, err = store.create(ctx, text(0), normalizeIntentAllowText(text(0), 0), limit)
	require.NoError(t, err, "a freed slot and a freed text can be used again")
}
