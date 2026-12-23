-- +goose Up
-- Trials on real inputs (spec 031): what a trial goes on is an event a system sent or what a person gave, and
-- one input is tried once on the same files. An earlier core runs such a trial as any other and leaves these as
-- they are.
ALTER TABLE trials
    -- the event the input was read from; NULL – a person gave it, or it is a case
    ADD COLUMN event_id     uuid,
    -- why it was started: event, case, prepare, mapping, asked; '' – before this column
    ADD COLUMN origin       text NOT NULL DEFAULT '',
    -- the preparation of the draft that started it, '' – none
    ADD COLUMN prepare_id   text NOT NULL DEFAULT '',
    ADD COLUMN input_digest text NOT NULL DEFAULT '',
    -- when the input came: it is kept no longer for being tried again. NULL – with the trial
    ADD COLUMN input_at     timestamptz;

-- +goose Down
ALTER TABLE trials DROP COLUMN input_at, DROP COLUMN input_digest, DROP COLUMN prepare_id, DROP COLUMN origin, DROP COLUMN event_id;
