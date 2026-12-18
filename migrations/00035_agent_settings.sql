-- +goose Up
-- Settings of an agent in this installation (spec 012): an alias for people and the colour of its cube.
-- Not the package's: a new version and a transfer keep them. An alias is unique among aliases, any case.
ALTER TABLE agents ADD COLUMN alias text NOT NULL DEFAULT '' CHECK (char_length(alias) <= 40),
                   ADD COLUMN color text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX agents_alias_idx ON agents (lower(alias)) WHERE alias <> '';

-- +goose Down
-- loses the aliases and colours of the agents
DROP INDEX agents_alias_idx;
ALTER TABLE agents DROP COLUMN alias, DROP COLUMN color;
