package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIntentRouteAllowPrefixesMigration(t *testing.T) {
	content, err := FS.ReadFile("262_intent_route_allow_prefixes.sql")
	require.NoError(t, err)
	sql := string(content)
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS intent_route_allow_prefixes")
	require.Contains(t, sql, "id                BIGSERIAL PRIMARY KEY")
	require.Contains(t, sql, "normalized_prefix TEXT NOT NULL")
	require.Contains(t, sql, "enabled           BOOLEAN NOT NULL DEFAULT TRUE")
	require.Contains(t, sql, "hit_count         BIGINT NOT NULL DEFAULT 0")
	require.Contains(t, sql, "CONSTRAINT intent_route_allow_prefixes_normalized_key UNIQUE (normalized_prefix)")
	require.NotContains(t, sql, "group_id", "allow prefixes are global")
}
