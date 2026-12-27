-- +goose Up
-- "4 of 5" of a run that makes several changes; empty for the others.
ALTER TABLE runs ADD COLUMN changes_total integer, ADD COLUMN changes_done integer;

-- +goose Down
ALTER TABLE runs DROP COLUMN changes_total, DROP COLUMN changes_done;
