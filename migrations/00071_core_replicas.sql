-- +goose Up
-- The cores that work with this database, each with its own row: what it is, whether it takes work or finishes
-- what it has begun, and until when. A row not seen for a minute is of a core that is gone. Of the installation.
CREATE TABLE core_replicas (
    id          text PRIMARY KEY,           -- new at every start
    host        text NOT NULL,
    version     text NOT NULL,
    schema      bigint NOT NULL,            -- the last migration the core knows
    state       text NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'draining')),
    running     int NOT NULL DEFAULT 0,     -- work begun and not finished
    drain_until timestamptz,                -- when what is left goes to another core
    started_at  timestamptz NOT NULL DEFAULT now(),
    seen_at     timestamptz NOT NULL DEFAULT now()
);

-- Every core hears a message of a chat: who writes the row first is who answers a person the agent does not
-- take messages from. Of the installation, for a day, no text of the message.
CREATE TABLE chat_refusals (
    agent      text NOT NULL,
    source     text NOT NULL,
    message_id text NOT NULL,
    at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent, source, message_id)
);

-- attempt counts the attempts of a stage in the journal; job_attempt is the number of the queue that opened the
-- row. A step handed over keeps its number in the queue and gets a new one here. NULL: an earlier release opened it.
ALTER TABLE run_steps ADD COLUMN job_attempt int;
-- An attempt that asks the model, acts or answers has begun under this row: whoever comes next opens another one,
-- also when the queue gives the step again under the same number.
ALTER TABLE run_steps ADD COLUMN begun boolean NOT NULL DEFAULT false;

-- Calls of attempts that were handed over: paid for, but not taken from what the run may still ask.
ALTER TABLE runs ADD COLUMN handed_model_calls int NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN handed_tool_calls int NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE runs DROP COLUMN handed_tool_calls;
ALTER TABLE runs DROP COLUMN handed_model_calls;
ALTER TABLE run_steps DROP COLUMN begun;
ALTER TABLE run_steps DROP COLUMN job_attempt;
DROP TABLE chat_refusals;
DROP TABLE core_replicas;
