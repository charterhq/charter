-- +goose Up
-- Settings of agents (spec 026): the owner of an agent turns its connections live and back.

-- The owner turned the connection off: no version and no publication of the platform brings the live
-- mode back, only the owner or an administrator who grants it by hand.
ALTER TABLE connection_live ADD COLUMN off_by_owner boolean NOT NULL DEFAULT false;

-- Who turns the connections of agents live: their owners, within what the platform allowed, or only the
-- administrators of the organization.
ALTER TABLE organizations ADD COLUMN live_by text NOT NULL DEFAULT 'owner' CHECK (live_by IN ('owner', 'admin'));

-- When the agent went to another owner after the key was made: the former one knows it.
ALTER TABLE webhooks ADD COLUMN transferred_at timestamptz;

-- The right of an agent to write to a channel, proved by a code the core sent there. Which channel a
-- connection writes to is said by its package alone.
CREATE TABLE connection_places (
    org_id       uuid NOT NULL DEFAULT charter_org(),
    agent        text NOT NULL,
    system       text NOT NULL,
    channel      text NOT NULL,
    -- the code that waits for an answer, and how many wrong ones came
    code_hash    bytea,
    expires_at   timestamptz,
    attempts     int NOT NULL DEFAULT 0,
    confirmed_by uuid REFERENCES accounts (id) ON DELETE SET NULL,
    confirmed_at timestamptz,
    PRIMARY KEY (org_id, agent, system, channel),
    FOREIGN KEY (agent, org_id) REFERENCES agents (name, org_id) ON UPDATE CASCADE ON DELETE CASCADE
);
ALTER TABLE connection_places ENABLE ROW LEVEL SECURITY;
ALTER TABLE connection_places FORCE ROW LEVEL SECURITY;
CREATE POLICY connection_places_org ON connection_places FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE connection_places;
ALTER TABLE webhooks DROP COLUMN transferred_at;
ALTER TABLE organizations DROP COLUMN live_by;
ALTER TABLE connection_live DROP COLUMN off_by_owner;
