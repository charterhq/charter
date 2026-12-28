-- +goose Up
-- The changes of a system added in the interface an administrator lets agents make without a question, when the owner says
-- so too: {"<function>": {"target": "<argument that names what is changed>", "digest": "<the function as it was then>"}}.
-- A core of the release before does not read it and asks about every change there.
ALTER TABLE org_systems ADD COLUMN by_itself jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE org_systems DROP COLUMN by_itself;
