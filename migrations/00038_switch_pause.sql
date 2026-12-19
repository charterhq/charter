-- +goose Up
-- A switch pauses too: paused stops new runs and lets the begun ones finish, off stops them all.
ALTER TABLE switches DROP CONSTRAINT switches_state_check;
ALTER TABLE switches ADD CONSTRAINT switches_state_check
    CHECK (state IN ('on', 'paused_owner', 'paused_platform', 'off_owner', 'off_platform'));

-- +goose Down
UPDATE switches SET state = 'off_owner' WHERE state = 'paused_owner';
UPDATE switches SET state = 'off_platform' WHERE state = 'paused_platform';
ALTER TABLE switches DROP CONSTRAINT switches_state_check;
ALTER TABLE switches ADD CONSTRAINT switches_state_check
    CHECK (state IN ('on', 'off_owner', 'off_platform'));
