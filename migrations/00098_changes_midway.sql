-- +goose Up
-- When the model read it: what was read before the last change of the run may say what is no longer so, and a new attempt
-- is told to read it again. The number of this migration is also the mark of a core that lets a model make changes while
-- it works (spec.changes): no such agent is published while an earlier one is at work.
ALTER TABLE run_sources ADD COLUMN at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE run_sources DROP COLUMN at;
