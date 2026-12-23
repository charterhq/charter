-- +goose Up
-- Systems an owner may connect an agent to: the section systems of the integrations file. spec is what
-- the file says of a system: where its MCP server is, how a key goes there, its functions with what each
-- of them changes. It holds no key: the key belongs to the connection of an agent.
CREATE TABLE integration_systems (
    name       text PRIMARY KEY,
    owner      text NOT NULL CHECK (owner IN ('file', 'ui')),
    spec       jsonb NOT NULL,
    orgs       text[],                         -- slugs of the organizations it is open to; NULL is "*"
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE integration_systems;
