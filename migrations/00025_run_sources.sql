-- +goose Up
-- What the model got from the functions it called in a run, as it got it (masked, cut): the checks of
-- the result search quotes in it, and a new attempt of the model step gets it as already read. Kept
-- until the run is recorded; not the journal.
CREATE TABLE run_sources (
    seq     bigserial PRIMARY KEY,
    run_id  uuid NOT NULL REFERENCES runs (id),
    attempt int NOT NULL,
    tool    text NOT NULL,
    args    jsonb,
    text    text NOT NULL DEFAULT '',
    cut     bool NOT NULL DEFAULT false
);
CREATE INDEX run_sources_run ON run_sources (run_id, seq);

-- +goose Down
DROP TABLE run_sources;
