-- Keep the recovery cursor and pending-first ordering index-backed during a backlog.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_billing_recovery_order
    ON usage_billing_events ((CASE WHEN state='pending' THEN 0 ELSE 1 END),next_attempt_at,staged_at,request_id,api_key_id)
    WHERE state IN ('pending','applied');
