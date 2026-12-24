-- +goose Up
-- hands_over says the core lets go of a step another one took: what it began may be taken over when it is lost. A core of
-- an earlier release does not say it, and its work waits for the queue as before.
ALTER TABLE core_replicas ADD COLUMN hands_over boolean NOT NULL DEFAULT false;
-- asked_at is when people were asked: a step done again after a lost core does not ask twice.
ALTER TABLE waits ADD COLUMN asked_at timestamptz;

-- +goose Down
ALTER TABLE waits DROP COLUMN asked_at;
ALTER TABLE core_replicas DROP COLUMN hands_over;
