package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadForMigrationsIgnoresBusinessConfiguration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, []byte(`database:
  host: file-host
  dbname: fixturedb
redis:
  port: not-a-number
oidc:
  enabled: true
jwt:
  secret: short
`), 0600))
	t.Setenv("CONFIG_FILE", file)
	t.Setenv("DATABASE_HOST", "env-host")
	t.Setenv("TZ", "UTC")
	cfg, err := LoadForMigrations()
	require.NoError(t, err)
	require.Equal(t, "env-host", cfg.Database.Host)
	require.Equal(t, "fixturedb", cfg.Database.DBName)
	require.Equal(t, "UTC", cfg.Timezone)
}

func TestLoadForMigrationsErrorsDoNotExposeValues(t *testing.T) {
	for _, body := range []string{"database: [broken-fixture-secret", "database:\n  port: fixture-secret\n"} {
		file := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(file, []byte(body), 0600))
		t.Setenv("CONFIG_FILE", file)
		_, err := LoadForMigrations()
		require.Error(t, err)
		require.NotContains(t, err.Error(), "fixture-secret")
	}
}
