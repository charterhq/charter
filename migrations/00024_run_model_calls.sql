-- +goose Up
-- Calls to the model a run made over all its attempts: max_steps is a budget of the run, an attempt after
-- a failed validation or an error gets what is left of it.
ALTER TABLE runs ADD COLUMN model_calls int NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE runs DROP COLUMN model_calls;
