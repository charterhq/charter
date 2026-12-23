-- +goose NO TRANSACTION
-- Retention of runs (CHARTER_JOURNAL_RETENTION_DAYS): the selection by age and the deletion of a run
-- with everything that points at it, without a full scan of any table. Built concurrently: an
-- installation with a long history keeps taking runs while the indexes build.

-- +goose Up
SET lock_timeout = 0; -- cut in the middle a build leaves an invalid index
CREATE INDEX CONCURRENTLY IF NOT EXISTS runs_retention_idx ON runs (finished_at) WHERE object_id IS NULL AND state = 'done';
CREATE INDEX CONCURRENTLY IF NOT EXISTS deliveries_run_idx ON deliveries (run_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idempotency_run_idx ON idempotency (run_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS drafts_run_idx ON drafts (run_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS waits_run_idx ON waits (run_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS waits_draft_idx ON waits (draft_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS artifacts_run_idx ON artifacts (run_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS object_fields_run_idx ON object_fields (run_id) WHERE run_id IS NOT NULL;
RESET lock_timeout;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS object_fields_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS artifacts_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS waits_draft_idx;
DROP INDEX CONCURRENTLY IF EXISTS waits_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS drafts_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS idempotency_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS deliveries_run_idx;
DROP INDEX CONCURRENTLY IF EXISTS runs_retention_idx;
