//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestStagedBillingBatchAmbiguousCommitRequiresEveryReceipt(t *testing.T) {
	for _, state := range []string{"complete", "pending", "missing", "other_settler"} {
		t.Run(state, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			keys := []service.UsageBillingEventKey{{RequestID: "one", APIKeyID: 2}, {RequestID: "two", APIKeyID: 2}}
			journal := sqlmock.NewRows([]string{"request_id", "api_key_id", "schema_version", "payload", "state", "result", "request_fingerprint"})
			for _, key := range keys {
				cmd := service.UsageBillingCommand{RequestID: key.RequestID, APIKeyID: 2, UserID: 1, AccountID: 3}
				cmd.Normalize()
				payload, err := json.Marshal(service.UsageBillingEvent{Version: 1, Command: cmd, Usage: service.UsageLog{RequestID: key.RequestID, APIKeyID: 2, UserID: 1, AccountID: 3, CreatedAt: time.Now()}})
				require.NoError(t, err)
				initial := "applied"
				if state == "other_settler" {
					initial = "pending"
				}
				journal.AddRow(key.RequestID, key.APIKeyID, 1, payload, initial, `{"Applied":true,"NewBalance":99}`, cmd.RequestFingerprint)
			}
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT e.request_id,e.api_key_id,e.schema_version").WillReturnRows(journal)
			if state == "other_settler" {
				mock.ExpectQuery("INSERT INTO usage_billing_dedup").WillReturnRows(sqlmock.NewRows([]string{"id", "request_id", "api_key_id"}).AddRow(1, "one", 2).AddRow(2, "two", 2))
				mock.ExpectQuery("FROM usage_billing_dedup_archive").WillReturnRows(sqlmock.NewRows([]string{"request_id", "api_key_id", "request_fingerprint"}))
				mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
				mock.ExpectExec("INSERT INTO usage_logs").WillReturnResult(sqlmock.NewResult(0, 2))
				mock.ExpectExec("UPDATE usage_billing_events e SET state=v.state").WillReturnResult(sqlmock.NewResult(0, 2))
			}
			mock.ExpectCommit().WillReturnError(errors.New("commit response lost"))
			confirmed := sqlmock.NewRows([]string{"request_id", "api_key_id", "state", "result"}).AddRow("one", 2, "complete", `{"Applied":true,"NewBalance":42}`)
			if state != "missing" {
				receiptState := state
				if state == "other_settler" {
					receiptState = "applied"
				}
				confirmed.AddRow("two", 2, receiptState, `{"Applied":true,"NewBalance":41}`)
			}
			mock.ExpectQuery("SELECT e.request_id,e.api_key_id,e.state,e.result").WillReturnRows(confirmed)
			out, err := (&usageBillingRepository{db: db}).applyStagedUsageBillingBatch(context.Background(), "1", keys)
			if state == "complete" || state == "other_settler" {
				require.NoError(t, err)
				require.Len(t, out, 2)
				require.Equal(t, 42.0, *out[0].Result.NewBalance, "authoritative stored result replaces speculative result")
				for i, r := range out {
					require.True(t, r.Settled)
					require.False(t, r.Result.Applied)
					require.Equal(t, i == 1 && state == "other_settler", r.NeedsCache)
				}
			} else {
				require.ErrorIs(t, err, service.ErrUsageBillingOutcomeUnknown)
				require.Nil(t, out)
			}
			require.NoError(t, mock.ExpectationsWereMet(), "an ambiguous commit cannot issue monetary replay")
		})
	}
}

func TestStagedBillingBatchBatchesQuotesLogsAndSkipsUnlimitedPlatformQuota(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	keys := []service.UsageBillingEventKey{{RequestID: "q1", APIKeyID: 2}, {RequestID: "q2", APIKeyID: 2}}
	journal := sqlmock.NewRows([]string{"request_id", "api_key_id", "schema_version", "payload", "state", "result", "request_fingerprint"})
	now := time.Now().UTC()
	for _, key := range keys {
		q := 0.123456789
		cmd := service.UsageBillingCommand{
			RequestID:             key.RequestID,
			APIKeyID:              2,
			UserID:                1,
			AccountID:             3,
			QuotedActualCost:      &q,
			PlatformQuotaCost:     0.12,
			PlatformQuotaPlatform: "openai",
			PlatformUsageAt:       now,
		}
		cmd.Normalize()
		payload, err := json.Marshal(service.UsageBillingEvent{
			Version: 1,
			Command: cmd,
			Usage:   service.UsageLog{RequestID: key.RequestID, APIKeyID: 2, UserID: 1, AccountID: 3, CreatedAt: now},
		})
		require.NoError(t, err)
		journal.AddRow(key.RequestID, key.APIKeyID, 1, payload, "pending", nil, cmd.RequestFingerprint)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT e.request_id,e.api_key_id,e.schema_version").WillReturnRows(journal)
	mock.ExpectQuery("INSERT INTO usage_billing_dedup").WillReturnRows(sqlmock.NewRows([]string{"id", "request_id", "api_key_id"}).AddRow(1, "q1", 2).AddRow(2, "q2", 2))
	mock.ExpectQuery("FROM usage_billing_dedup_archive").WillReturnRows(sqlmock.NewRows([]string{"request_id", "api_key_id", "request_fingerprint"}))
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	// Single platform quota lock+check query returning 0 rows skips per-row quota queries.
	mock.ExpectQuery("SELECT platform,.*FROM user_platform_quotas").WillReturnRows(sqlmock.NewRows([]string{"platform", "limited"}))
	// Single batched quote insert and single batched usage_logs insert (2 statements instead of 4).
	mock.ExpectExec("INSERT INTO usage_billing_quotes").WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec("INSERT INTO usage_logs").WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec("UPDATE usage_billing_events e SET state=v.state").WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	out, err := (&usageBillingRepository{db: db}).applyStagedUsageBillingBatch(context.Background(), "1", keys)
	require.NoError(t, err)
	require.Len(t, out, 2)
	for _, r := range out {
		require.True(t, r.Settled)
		require.True(t, r.Result.Applied)
		require.True(t, r.Result.PlatformQuotaApplied)
		require.True(t, r.NeedsCache)
	}
	require.NoError(t, mock.ExpectationsWereMet())
}
