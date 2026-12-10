-- +goose Up
-- The messages of an answer a channel took: written right after each post, so a repeated delivery
-- posts only what did not go out and keeps the thread under the same main message. part 0 is the main
-- message, 1.. the parts of its thread; system is the channel driver that took it. Kept until the run
-- is recorded; not the journal.
CREATE TABLE run_messages (
    run_id     uuid NOT NULL REFERENCES runs (id),
    part       int NOT NULL CHECK (part >= 0),
    system     text NOT NULL,
    message_id text NOT NULL,
    posted_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (run_id, part)
);

-- +goose Down
DROP TABLE run_messages;
