-- +goose Up
-- An organization is a client of Charter: its members and its agents, and through the agents
-- everything else. An installation has one for now; the data of an installation before
-- organizations belong to it, by a fixed id the core knows (spec 021).
CREATE TABLE organizations (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL,
    -- the state an admin set: active, read_only (all agents paused), stopped (all stopped)
    state        text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'read_only', 'stopped')),
    state_reason text,
    state_by     uuid REFERENCES accounts (id) ON DELETE SET NULL,
    state_at     timestamptz,
    -- +1 on every change of the state or of what an admin restricts: replicas compare it to reread
    generation   bigint NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CHECK (state = 'active' OR state_reason IS NOT NULL)
);
INSERT INTO organizations (id, name) VALUES ('00000000-0000-0000-0000-000000000001', 'default');

CREATE TABLE organization_members (
    org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    joined_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, account_id)
);
CREATE INDEX organization_members_account_idx ON organization_members (account_id);
INSERT INTO organization_members (org_id, account_id)
SELECT '00000000-0000-0000-0000-000000000001', id FROM accounts;

-- with one organization per installation every account joins it as it appears: at the first login,
-- the service account, an account a tool makes
-- +goose StatementBegin
CREATE FUNCTION organization_join() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO organization_members (org_id, account_id)
    VALUES ('00000000-0000-0000-0000-000000000001', NEW.id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER accounts_join_organization AFTER INSERT ON accounts
    FOR EACH ROW EXECUTE FUNCTION organization_join();

ALTER TABLE agents ADD COLUMN org_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000001'
    REFERENCES organizations (id) ON DELETE RESTRICT;
CREATE INDEX agents_org_idx ON agents (org_id, owner_id);

-- +goose Down
DROP INDEX agents_org_idx;
ALTER TABLE agents DROP COLUMN org_id;
DROP TRIGGER accounts_join_organization ON accounts;
DROP FUNCTION organization_join();
DROP TABLE organization_members;
DROP TABLE organizations;
