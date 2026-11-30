-- +goose Up
-- The journal of a run: a row of run_steps is now a stage of the engine or a step inside it (a model
-- call, a tool call, an action, a delivery), with its status, error and usage; journal_events keeps
-- what happened to the journal itself; runs get the summary the feed reads without opening steps.
-- Every new column has a constant default: the tables are not rewritten, old step rows read as
-- closed stages.
ALTER TABLE run_steps
    ADD COLUMN kind             text NOT NULL DEFAULT 'stage',
    ADD COLUMN parent_seq       bigint,
    ADD COLUMN entry            int NOT NULL DEFAULT 1,
    ADD COLUMN status           text NOT NULL DEFAULT 'ok',
    ADD COLUMN name             text NOT NULL DEFAULT '',
    ADD COLUMN error            text NOT NULL DEFAULT '',
    ADD COLUMN model            text,
    ADD COLUMN provider         text,
    ADD COLUMN tokens_in        int,
    ADD COLUMN tokens_out       int,
    ADD COLUMN tokens_cached    int,
    ADD COLUMN tokens_reasoning int,
    ADD COLUMN cost             double precision, -- NULL: the call had no price
    ADD COLUMN updated_at       timestamptz NOT NULL DEFAULT now(),
    -- an open row has neither the next stage nor an end; the default of finished_at stays for the
    -- writers that insert a closed row
    ALTER COLUMN outcome DROP NOT NULL,
    ALTER COLUMN finished_at DROP NOT NULL;

-- run_id has no foreign key: an event may come without a run.
CREATE TABLE journal_events (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at        timestamptz NOT NULL DEFAULT now(),
    kind      text NOT NULL,
    run_id    uuid,
    step_seq  bigint,
    agent     text NOT NULL DEFAULT '',
    scenario  text NOT NULL DEFAULT '',
    data      jsonb NOT NULL DEFAULT '{}'
);

ALTER TABLE runs
    ADD COLUMN trigger_type     text NOT NULL DEFAULT '',
    ADD COLUMN shadow           boolean NOT NULL DEFAULT false,
    ADD COLUMN state_changed_at timestamptz,
    ADD COLUMN wait_ms          bigint NOT NULL DEFAULT 0,
    ADD COLUMN tokens_in        bigint NOT NULL DEFAULT 0,
    ADD COLUMN tokens_out       bigint NOT NULL DEFAULT 0,
    ADD COLUMN tokens_cached    bigint NOT NULL DEFAULT 0,
    ADD COLUMN tokens_reasoning bigint NOT NULL DEFAULT 0,
    ADD COLUMN tool_calls       int NOT NULL DEFAULT 0,
    ADD COLUMN tool_errors      int NOT NULL DEFAULT 0,
    ADD COLUMN cost             double precision NOT NULL DEFAULT 0,
    ADD COLUMN cost_unknown     boolean NOT NULL DEFAULT false,
    ADD COLUMN model            text NOT NULL DEFAULT '',
    ADD COLUMN provider         text NOT NULL DEFAULT '',
    ADD COLUMN finish_reason    text NOT NULL DEFAULT '',
    ADD COLUMN steps            int, -- NULL: the run was recorded before the journal
    ADD COLUMN failed_steps     int NOT NULL DEFAULT 0;

-- +goose Down
DELETE FROM run_steps WHERE kind <> 'stage' OR outcome IS NULL;
ALTER TABLE run_steps
    ALTER COLUMN outcome SET NOT NULL,
    ALTER COLUMN finished_at SET NOT NULL,
    DROP COLUMN kind,
    DROP COLUMN parent_seq,
    DROP COLUMN entry,
    DROP COLUMN status,
    DROP COLUMN name,
    DROP COLUMN error,
    DROP COLUMN model,
    DROP COLUMN provider,
    DROP COLUMN tokens_in,
    DROP COLUMN tokens_out,
    DROP COLUMN tokens_cached,
    DROP COLUMN tokens_reasoning,
    DROP COLUMN cost,
    DROP COLUMN updated_at;

DROP TABLE journal_events;

ALTER TABLE runs
    DROP COLUMN trigger_type,
    DROP COLUMN shadow,
    DROP COLUMN state_changed_at,
    DROP COLUMN wait_ms,
    DROP COLUMN tokens_in,
    DROP COLUMN tokens_out,
    DROP COLUMN tokens_cached,
    DROP COLUMN tokens_reasoning,
    DROP COLUMN tool_calls,
    DROP COLUMN tool_errors,
    DROP COLUMN cost,
    DROP COLUMN cost_unknown,
    DROP COLUMN model,
    DROP COLUMN provider,
    DROP COLUMN finish_reason,
    DROP COLUMN steps,
    DROP COLUMN failed_steps;
