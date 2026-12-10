-- Drop write-amplifying indexes on accounts so last_used_at and extra updates
-- can execute as PostgreSQL Heap-Only Tuple (HOT) updates instead of rewriting
-- large GIN/btree index pages on every request.
DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_extra_gin;

DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_last_used_at;
