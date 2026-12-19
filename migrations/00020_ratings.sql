-- +goose Up
-- Ratings of agents' answers by people (spec 004, S4): only appended, the current rating of a person
-- is their last row, a NULL value takes it back. The effective polarity of a run is the last current
-- rating of anybody, else the polarity of its result.
CREATE TABLE run_ratings (
    id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id uuid NOT NULL REFERENCES runs(id),
    person text NOT NULL,
    value  smallint CHECK (value IN (1, -1)),
    at     timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX run_ratings_run_idx ON run_ratings (run_id, person, id DESC);

-- +goose Down
DROP TABLE run_ratings;
