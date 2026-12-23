-- +goose Up
-- Connections of agents to systems of the installation: the address and the key of the owner, and what they
-- agreed the agent may do there. The key is in secret_values as sys-<id>-<field>. A connection belongs to an
-- agent and its owner, never to the server of the system. The agent may not exist yet: the connection of its
-- draft is known by object_id alone and takes no name from anybody until it is published.
CREATE TABLE system_connections (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id        uuid NOT NULL DEFAULT charter_org(),
    agent         text NOT NULL DEFAULT '',      -- '' while it is of a draft
    object_id     uuid,
    system        text NOT NULL,
    owner_account uuid NOT NULL REFERENCES accounts (id),
    address       text NOT NULL DEFAULT '',      -- one of the addresses the platform names, '' without any
    fields        jsonb NOT NULL DEFAULT '{}',   -- the fields that are no secret
    secrets       text[] NOT NULL DEFAULT '{}',  -- the names of those that are: their values are read by them
    key_rev       int NOT NULL DEFAULT 1,        -- +1 with every key: a session of an old key is closed
    acts_as       text NOT NULL DEFAULT '',      -- whose key it is, when the system tells
    -- revoked: the key and the agreement are gone, and the agent does not go back to an access of the file
    state         text NOT NULL CHECK (state IN ('ok', 'refused', 'revoked')),
    check_reason  text NOT NULL DEFAULT '',
    checked_at    timestamptz,
    functions     jsonb NOT NULL DEFAULT '{}',   -- what is agreed, by function: digest, effect, mode, who and when
    schemas       jsonb NOT NULL DEFAULT '{}',   -- what the model sees of a function: as it was when agreed
    draft         jsonb,                         -- what is agreed for the draft of an agent that works: object, functions, schemas
    waiting       jsonb,                         -- what is agreed for a published version not every connection of the agent runs yet
    seen          jsonb NOT NULL DEFAULT '{}',   -- the digests the server showed last, by function
    seen_at       timestamptz,
    set_by        uuid NOT NULL REFERENCES accounts (id),
    set_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((object_id IS NULL) = (agent <> ''))
);
CREATE UNIQUE INDEX system_connections_agent_idx ON system_connections (org_id, agent, system) WHERE object_id IS NULL;
CREATE INDEX system_connections_system_idx ON system_connections (system);
CREATE UNIQUE INDEX system_connections_object_idx ON system_connections (object_id, system) WHERE object_id IS NOT NULL;
ALTER TABLE system_connections ENABLE ROW LEVEL SECURITY;
ALTER TABLE system_connections FORCE ROW LEVEL SECURITY;
CREATE POLICY system_connections_org ON system_connections FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE system_connections;
