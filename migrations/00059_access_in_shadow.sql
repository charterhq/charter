-- +goose Up
-- The platform lets the action of a scenario run while its connection is in shadow, for a function kept
-- to a sandbox. Accesses of before act only live.
ALTER TABLE tool_access ADD COLUMN in_shadow boolean NOT NULL DEFAULT false;
ALTER TABLE tool_access ADD CONSTRAINT tool_access_in_shadow CHECK (NOT in_shadow OR (via = 'action' AND approval = 'any'));

-- +goose Down
ALTER TABLE tool_access DROP CONSTRAINT tool_access_in_shadow;
ALTER TABLE tool_access DROP COLUMN in_shadow;
