-- +goose Up
-- Systems an administrator adds for the organization in the interface (spec 039), beside those of the integrations file
-- (integration_systems). A name is of the organization: inside it a system of its own comes before one of the file, and
-- nobody else sees it. A core of the release before does not read the table: its agents are refused there.
CREATE TABLE org_systems (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id     uuid NOT NULL DEFAULT charter_org() REFERENCES organizations (id) ON DELETE CASCADE,
    name       text NOT NULL,
    spec       jsonb NOT NULL,                          -- as integration_systems.spec; no key
    rev        int NOT NULL DEFAULT 1,                  -- +1 on every change: a key is entered for the revision that was looked at
    -- one: the key of one person, for nobody has seen that the server keeps keys apart; each: everybody enters theirs
    keys       text NOT NULL DEFAULT 'one' CHECK (keys IN ('one', 'each')),
    keys_by    uuid REFERENCES accounts (id) ON DELETE SET NULL,
    keys_at    timestamptz,                             -- NULL: nobody was asked yet
    -- what told a good key from a wrong one: the list of functions, a function that reads, or nothing
    proof      text NOT NULL CHECK (proof IN ('list', 'function', 'none')),
    private_by uuid REFERENCES accounts (id) ON DELETE SET NULL,
    private_at timestamptz,                             -- somebody let the core go to this address though it is not a public one
    added_by   uuid REFERENCES accounts (id) ON DELETE SET NULL,
    added_at   timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- what the server showed last, as system_tools and system_known have it for a system of the file
    tools      jsonb,
    schemas    jsonb NOT NULL DEFAULT '{}',
    known      text[],
    UNIQUE (org_id, name),
    UNIQUE (org_id, id)
);
ALTER TABLE org_systems ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_systems FORCE ROW LEVEL SECURITY;
CREATE POLICY org_systems_org ON org_systems FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE org_systems;
