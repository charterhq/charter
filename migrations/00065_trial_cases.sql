-- +goose Up
-- The case of the evaluation set a trial goes on (spec 025, S4): the last result is shown beside its case.
-- "" – an event of a webhook, or an input of no case.
ALTER TABLE trials ADD COLUMN case_id text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE trials DROP COLUMN case_id;
