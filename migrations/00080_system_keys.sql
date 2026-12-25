-- +goose Up
-- The keys people gave to systems (spec 037): a key is of a person in an organization, has a name and serves any of the
-- agents of that person. What an agent may do with it stays in system_connections. The values of the secret fields are
-- in secret_values as <values_name>-<field>: values are encrypted together with their name, so a key that came from a
-- connection keeps the name it had there, and every new value gets a name of its own.
CREATE TABLE system_keys (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL DEFAULT charter_org(),
    account_id   uuid NOT NULL,
    system       text NOT NULL,
    address      text NOT NULL DEFAULT '',
    name         text NOT NULL CHECK (name <> '' AND length(name) <= 80),
    fields       jsonb NOT NULL DEFAULT '{}',   -- the fields that are no secret
    secrets      text[] NOT NULL DEFAULT '{}',  -- the names of those that are
    values_name  text NOT NULL UNIQUE,
    acts_as      text NOT NULL DEFAULT '',      -- whose key it is, when the system tells
    -- revoked: an administrator took it back; the value is gone, the person sees that it happened
    state        text NOT NULL CHECK (state IN ('ok', 'refused', 'revoked')),
    check_reason text NOT NULL DEFAULT '',
    checked_at   timestamptz,
    set_at       timestamptz NOT NULL DEFAULT now(),
    revoked_at   timestamptz,
    UNIQUE (org_id, id, system, account_id),    -- a connection names all four: a key of somebody else fits none
    FOREIGN KEY (org_id, account_id) REFERENCES organization_members (org_id, account_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX system_keys_name_idx ON system_keys (org_id, account_id, system, lower(name));
CREATE INDEX system_keys_system_idx ON system_keys (system);
ALTER TABLE system_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE system_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY system_keys_org ON system_keys FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE system_keys;
DELETE FROM secret_values WHERE name ~ '^key-[0-9a-f-]{36}-';
