-- +goose Up
-- What the model said the result of its run was (spec 004, S3b): every model attempt writes it, the
-- recording stage reads it. Not in the journal index.
ALTER TABLE runs ADD COLUMN outcome_said text;

-- +goose Down
ALTER TABLE runs DROP COLUMN outcome_said;
