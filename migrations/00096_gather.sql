-- +goose Up
-- A run that read everything before its model and found nothing ends with the result its scenario names (spec.gather.empty):
-- the source of that result is gather. The number of this migration is also the mark of a core that gathers: an earlier
-- one would ask the model without the data, so no such agent is published while it is at work.
ALTER TABLE run_outcomes DROP CONSTRAINT run_outcomes_source_check;
ALTER TABLE run_outcomes ADD CONSTRAINT run_outcomes_source_check CHECK (source IN ('action', 'transition', 'agent', 'gather')) NOT VALID;
ALTER TABLE run_outcomes VALIDATE CONSTRAINT run_outcomes_source_check;

-- +goose Down
ALTER TABLE run_outcomes DROP CONSTRAINT run_outcomes_source_check;
ALTER TABLE run_outcomes ADD CONSTRAINT run_outcomes_source_check CHECK (source IN ('action', 'transition', 'agent')) NOT VALID;
