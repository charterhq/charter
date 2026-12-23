-- +goose Up
-- A trial on an event that came by /v1/hooks (spec 031): it is kept nowhere but in the run it started, so the
-- trial names the run and goes with it. An earlier core leaves the column empty and deletes the trial by its age.
ALTER TABLE trials ADD COLUMN run_id uuid;
CREATE INDEX trials_run_idx ON trials (run_id) WHERE run_id IS NOT NULL;

-- +goose Down
DROP INDEX trials_run_idx;
ALTER TABLE trials DROP COLUMN run_id;
