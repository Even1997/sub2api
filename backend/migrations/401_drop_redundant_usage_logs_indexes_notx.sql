-- Drop single-column indexes on usage_logs that are strictly left-prefix covered
-- by existing composite indexes, reducing INSERT write amplification and index bloat.
DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_account_id;

DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_api_key_id;

DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_user_id;

DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_model;

DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_subscription_id;
