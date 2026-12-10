//go:build unit

package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccountgroup "github.com/Wei-Shaw/sub2api/ent/accountgroup"
	dbgroup "github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/stretchr/testify/require"
)

func TestAccountRepository_LoadAccountGroupsSingleAccountGroupsQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newAccountRepositoryWithSQL(client, db, nil)

	now := time.Now().UTC()
	// Expect exactly ONE query against account_groups (carrying allowed_models directly)
	// and ONE query against groups (no redundant allowed_models roundtrip).
	mock.ExpectQuery(`SELECT .* FROM "account_groups"`).
		WithArgs(int64(42)).
		WillReturnRows(sqlmock.NewRows(dbaccountgroup.Columns).
			AddRow(int64(42), int64(7), 10, false, []byte(`["gpt-5.4","gpt-6*"]`), now))

	groupRow := make([]driver.Value, len(dbgroup.Columns))
	for i, col := range dbgroup.Columns {
		switch col {
		case dbgroup.FieldID:
			groupRow[i] = int64(7)
		case dbgroup.FieldCreatedAt, dbgroup.FieldUpdatedAt:
			groupRow[i] = now
		case dbgroup.FieldName:
			groupRow[i] = "openai-main"
		case dbgroup.FieldDescription:
			groupRow[i] = ""
		case dbgroup.FieldPlatform:
			groupRow[i] = "openai"
		case dbgroup.FieldStatus:
			groupRow[i] = "active"
		case dbgroup.FieldSubscriptionType:
			groupRow[i] = "standard"
		case dbgroup.FieldRateMultiplier:
			groupRow[i] = 1.0
		}
	}
	mock.ExpectQuery(`SELECT .* FROM "groups"`).
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows(dbgroup.Columns).AddRow(groupRow...))

	groupsByAccount, groupIDsByAccount, accountGroupsByAccount, err := repo.loadAccountGroups(context.Background(), []int64{42})
	require.NoError(t, err)
	require.Equal(t, []int64{7}, groupIDsByAccount[42])
	require.Len(t, groupsByAccount[42], 1)
	require.Equal(t, "openai-main", groupsByAccount[42][0].Name)
	require.Len(t, accountGroupsByAccount[42], 1)
	require.Equal(t, []string{"gpt-5.4", "gpt-6*"}, accountGroupsByAccount[42][0].AllowedModels)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountRepository_LoadAccountGroupsEmptySkipsGroupsQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newAccountRepositoryWithSQL(client, db, nil)

	mock.ExpectQuery(`SELECT .* FROM "account_groups"`).
		WithArgs(int64(99)).
		WillReturnRows(sqlmock.NewRows(dbaccountgroup.Columns))

	groupsByAccount, groupIDsByAccount, accountGroupsByAccount, err := repo.loadAccountGroups(context.Background(), []int64{99})
	require.NoError(t, err)
	require.Empty(t, groupsByAccount)
	require.Empty(t, groupIDsByAccount)
	require.Empty(t, accountGroupsByAccount)
	require.NoError(t, mock.ExpectationsWereMet())
}
