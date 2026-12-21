-- +goose Up
-- An answer a run read has its number in the run (s<n> to the model), and in a run with a reference
-- argument it is kept whole with its size, the bytes the model saw and its hash: a function script gets
-- it by the number (spec 017). Rows of before have no number and no hash: nothing refers to them.
ALTER TABLE run_sources ADD COLUMN n int;
ALTER TABLE run_sources ADD COLUMN size int;
ALTER TABLE run_sources ADD COLUMN shown int;
ALTER TABLE run_sources ADD COLUMN sha256 bytea;
CREATE UNIQUE INDEX run_sources_run_n ON run_sources (run_id, n);
ALTER TABLE run_sources ADD CONSTRAINT run_sources_whole CHECK (
    sha256 IS NULL OR (n IS NOT NULL AND size = octet_length(text) AND shown IS NOT NULL AND shown <= size));
-- the answers a call of a script gets as files: [{name, sha256, text}], kept as long as the call
ALTER TABLE script_calls ADD COLUMN inputs jsonb NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE script_calls DROP COLUMN inputs;
ALTER TABLE run_sources DROP CONSTRAINT run_sources_whole;
DROP INDEX run_sources_run_n;
ALTER TABLE run_sources DROP COLUMN sha256;
ALTER TABLE run_sources DROP COLUMN shown;
ALTER TABLE run_sources DROP COLUMN size;
ALTER TABLE run_sources DROP COLUMN n;
