-- +goose Up
-- What a person agrees to is the rest of the plan, not one draft; empty – the question of an earlier release or about a
-- transition, its fingerprint is of the draft.
ALTER TABLE waits ADD COLUMN fingerprint text;

-- +goose Down
ALTER TABLE waits DROP COLUMN fingerprint;
