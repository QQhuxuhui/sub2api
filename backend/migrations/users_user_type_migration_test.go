//go:build unit

package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsersUserTypeMigration(t *testing.T) {
	content, err := FS.ReadFile("258_users_user_type.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql,
		"ALTER TABLE users ADD COLUMN IF NOT EXISTS user_type VARCHAR(20) NOT NULL DEFAULT 'normal';")
	require.NotContains(t, sql, "CHECK")
	require.NotContains(t, sql, "CREATE INDEX")
}
