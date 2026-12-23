-- +goose Up
-- Calls of attempts that were handed over: paid for, but not taken from what the run may still ask. Apart from
-- 00071: an older core works meanwhile, and one lock at a time cannot end in a deadlock with it.
ALTER TABLE runs ADD COLUMN handed_model_calls int NOT NULL DEFAULT 0, ADD COLUMN handed_tool_calls int NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE runs DROP COLUMN handed_tool_calls, DROP COLUMN handed_model_calls;
