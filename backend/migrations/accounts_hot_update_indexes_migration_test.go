package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountsHotUpdateIndexesMigration(t *testing.T) {
	content, err := FS.ReadFile("400_optimize_accounts_hot_update_indexes_notx.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_extra_gin;")
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_last_used_at;")
}
