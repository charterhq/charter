-- +goose Up
-- What people switched on and off in a system for all their agents, and what an administrator closed for the
-- organization (spec 038). It stands above what an owner agreed to for one agent and gives nobody anything.
SET LOCAL charter.mode = 'system';
SELECT 1 FROM integrations_state FOR UPDATE;

-- Only what a person chose is here: {"delete_issue": {"on": false, "effect": "change"}}; effect is what the function did
-- when they chose.
CREATE TABLE system_choices (
    org_id     uuid NOT NULL DEFAULT charter_org(),
    account_id uuid NOT NULL,
    system     text NOT NULL,   -- no reference: a system that leaves the file and comes back finds the choice
    functions  jsonb NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, account_id, system),
    FOREIGN KEY (org_id, account_id) REFERENCES organization_members (org_id, account_id) ON DELETE CASCADE
);
ALTER TABLE system_choices ENABLE ROW LEVEL SECURITY;
ALTER TABLE system_choices FORCE ROW LEVEL SECURITY;
CREATE POLICY system_choices_org ON system_choices FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

CREATE TABLE system_closed (
    org_id    uuid NOT NULL DEFAULT charter_org(),
    system    text NOT NULL,
    function  text NOT NULL,
    closed_by text NOT NULL,
    closed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, system, function)
);
ALTER TABLE system_closed ENABLE ROW LEVEL SECURITY;
ALTER TABLE system_closed FORCE ROW LEVEL SECURITY;
CREATE POLICY system_closed_org ON system_closed FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- The functions that change a system and are not new: those its server showed first. One that comes later is off until
-- a person switches it on.
CREATE TABLE system_known (
    system    text PRIMARY KEY,
    functions text[] NOT NULL
);

-- What was shown and what somebody agreed to is known: the last key may have seen less than the one before, and nothing
-- that works stops here.
INSERT INTO system_known (system, functions)
SELECT t.system, array(
    SELECT x ->> 'name' FROM jsonb_array_elements(t.tools) x WHERE NOT coalesce((x ->> 'read')::boolean, false)
    UNION
    SELECT f.key FROM system_connections c,
        LATERAL (VALUES (c.functions), (c.draft -> 'functions'), (c.waiting -> 'functions')) a (fns),
        LATERAL jsonb_each(CASE jsonb_typeof(a.fns) WHEN 'object' THEN a.fns ELSE '{}' END) f
    WHERE c.system = t.system AND f.value ->> 'effect' = 'change'
    ORDER BY 1)
FROM system_tools t;

-- +goose Down
DROP TABLE system_known;
DROP TABLE system_closed;
DROP TABLE system_choices;
