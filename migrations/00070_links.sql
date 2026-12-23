-- +goose Up
-- The keys people read links with: a page or a file somebody names in a conversation is read with the rights of
-- who named it. A key is of a person in an organization and of no agent: the connections of agents are
-- system_connections. Its secret fields are in secret_values as me-<id>-<revision>-<field>.
CREATE TABLE account_systems (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id     uuid NOT NULL DEFAULT charter_org(),
    account_id uuid NOT NULL,
    system     text NOT NULL,
    address    text NOT NULL,                -- one of the addresses the platform names
    fields     jsonb NOT NULL DEFAULT '{}',  -- the fields that are no secret
    secrets    text[] NOT NULL DEFAULT '{}', -- the names of those that are
    key_rev    int NOT NULL DEFAULT 1,
    acts_as    text NOT NULL DEFAULT '',     -- whose key it is, when the system tells
    state      text NOT NULL CHECK (state IN ('ok', 'refused')),
    checked_at timestamptz NOT NULL DEFAULT now(),
    set_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (org_id, account_id, system),
    FOREIGN KEY (org_id, account_id) REFERENCES organization_members (org_id, account_id) ON DELETE CASCADE
);
ALTER TABLE account_systems ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_systems FORCE ROW LEVEL SECURITY;
CREATE POLICY account_systems_org ON account_systems FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- A text read by a link is a file of the conversation: source says where it came from (url, title, version, system,
-- partial, hidden), read_by whose key read it. Both are NULL for what people attach.
ALTER TABLE conversation_files ADD COLUMN source jsonb;
ALTER TABLE conversation_files ADD COLUMN read_by uuid;

-- The agents that may read links with the key of a person; NULL is the builder of the installation alone.
ALTER TABLE integrations_state ADD COLUMN links_for text[];

-- +goose Down
ALTER TABLE integrations_state DROP COLUMN links_for;
ALTER TABLE conversation_files DROP COLUMN read_by;
ALTER TABLE conversation_files DROP COLUMN source;
DELETE FROM secret_values WHERE name LIKE 'me-%';
DROP TABLE account_systems;
