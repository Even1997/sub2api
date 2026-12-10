//go:build integration

package qqbot

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestQueueGateUsesSavedConfigAndPreservesQueuedWork(t *testing.T) {
	db := testDB(t)
	s := savedBot(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.watchQueues(ctx) }()
	defer func() { cancel(); <-done }()
	wait := func(jobs, mod bool) {
		require.Eventually(t, func() bool { return s.queuePolling.Load() == jobs && s.moderationPolling.Load() == mod }, 8*time.Second, 20*time.Millisecond)
	}
	wait(true, true)
	writer := newMatureFixtureService(db, testEncryptor{}, true, nil)
	cfg, err := writer.Config(ctx)
	require.NoError(t, err)
	cfg.Enabled = false
	_, err = writer.SaveConfig(ctx, cfg)
	require.NoError(t, err)
	wait(false, false)
	_, err = db.ExecContext(ctx, `INSERT INTO qq_bot_jobs(id,app_id,event_key,event_type,group_id,payload,kind,status) VALUES('old','app','old','GROUP_MEMBER_ADD','group','{}','event','queued')`)
	require.NoError(t, err)
	wait(true, false)
	var status string
	require.NoError(t, db.QueryRow("SELECT status FROM qq_bot_jobs WHERE id='old'").Scan(&status))
	require.Equal(t, "queued", status)
	s.runOne(ctx)
	require.NoError(t, db.QueryRow("SELECT status FROM qq_bot_jobs WHERE id='old'").Scan(&status))
	require.Equal(t, "failed", status)
	cfg.Enabled = true
	_, err = writer.SaveConfig(ctx, cfg)
	require.NoError(t, err)
	wait(true, true)
}
