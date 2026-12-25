-- +goose Up
-- What the server of a system showed last, for a system whose file says tools: all. It is what people and the builder
-- choose from and gives no right: what an agent may do is agreed in its connection. No key and nothing of an
-- organization is here.
CREATE TABLE system_tools (
    system  text PRIMARY KEY REFERENCES integration_systems (name) ON DELETE CASCADE,
    url     text NOT NULL,                 -- the server it is of: with another address in the file it does not count
    tools   jsonb NOT NULL,                -- name, title, first words, whether it only reads, digest
    schemas jsonb NOT NULL DEFAULT '{}'    -- the arguments, by name
);

-- +goose Down
DROP TABLE system_tools;
