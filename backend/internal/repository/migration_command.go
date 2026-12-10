package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/lib/pq"
)

// RunConfiguredMigrations opens only PostgreSQL and either applies or validates
// migrations. It deliberately avoids application wiring, Redis, workers, and
// startup seeders so deployment jobs have one auditable responsibility.
func RunConfiguredMigrations(ctx context.Context, cfg *config.Config, validateOnly bool) (result error) {
	if cfg == nil {
		return errors.New("nil config")
	}
	defer func() {
		if result != nil && cfg.Database.Password != "" {
			result = errors.New(strings.ReplaceAll(result.Error(), cfg.Database.Password, "[REDACTED]"))
		}
	}()
	d := cfg.Database
	u := url.URL{Scheme: "postgres", Path: "/" + d.DBName, User: url.UserPassword(d.User, d.Password)}
	q := url.Values{"host": {d.Host}, "port": {strconv.Itoa(d.Port)}, "TimeZone": {cfg.Timezone}}
	open := func(mode string) (*sql.DB, error) {
		q.Set("sslmode", mode)
		u.RawQuery = q.Encode()
		connector, err := pq.NewConnector(u.String())
		if err != nil {
			return nil, errors.New("invalid migration database connection settings")
		}
		db := sql.OpenDB(connector)
		db.SetMaxOpenConns(1)
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
		return db, nil
	}
	// lib/pq does not implement prefer, the default in config.example.yaml.
	// Only the server's explicit "no TLS" response allows a plaintext retry.
	mode := d.SSLMode
	if mode == "prefer" {
		mode = "require"
	}
	db, err := open(mode)
	if d.SSLMode == "prefer" && errors.Is(err, pq.ErrSSLNotSupported) {
		db, err = open("disable")
	}
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer db.Close()
	if validateOnly {
		return CheckMigrations(ctx, db)
	}
	return ApplyMigrations(ctx, db)
}
