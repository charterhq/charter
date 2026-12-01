-- +goose Up
-- Results of runs (spec 004, S3a): the package declares them, an action or a transition sets them.
-- runs keeps the current result and the effective polarity the journal counts by; run_outcomes keeps
-- every result set, accepted or not, only appended. Columns have constant defaults: no rewrite.
ALTER TABLE runs
    ADD COLUMN outcomes_declared boolean NOT NULL DEFAULT false,
    ADD COLUMN outcome_id        text,
    ADD COLUMN outcome_polarity  text,
    ADD COLUMN outcome_source    text,
    ADD COLUMN outcome_at        timestamptz,
    ADD COLUMN eff_polarity      text;

CREATE TABLE run_outcomes (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id   uuid NOT NULL REFERENCES runs(id),
    outcome  text NOT NULL,
    polarity text NOT NULL CHECK (polarity IN ('positive', 'negative', 'neutral')),
    source   text NOT NULL CHECK (source IN ('action', 'transition', 'agent')),
    accepted boolean NOT NULL,
    at       timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX run_outcomes_run_idx ON run_outcomes (run_id);

-- +goose Down
DROP TABLE run_outcomes;
ALTER TABLE runs
    DROP COLUMN outcomes_declared,
    DROP COLUMN outcome_id,
    DROP COLUMN outcome_polarity,
    DROP COLUMN outcome_source,
    DROP COLUMN outcome_at,
    DROP COLUMN eff_polarity;
