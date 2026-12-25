-- +goose Up
-- Who besides its owner and the administrators sees an agent and talks to it in the chat of the UI: nobody (owner, what
-- a new agent has), its organization (org) or every organization of the installation (installation). Users and groups
-- named in the package narrow the last two. The agents of people are closed. Two kinds stay as they were: those of the
-- service account, which have no person to open them again, and those whose package always named who may talk.
SET LOCAL charter.mode = 'system';
ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_visible_to_check;
ALTER TABLE agents ADD CONSTRAINT agents_visible_to_check CHECK (visible_to IN ('owner', 'org', 'installation')
    AND (visible_to <> 'installation' OR org_id = charter_default_org()));
ALTER TABLE agents ALTER COLUMN visible_to SET DEFAULT 'owner';
WITH web AS (
    SELECT v.agent, v.org_id, bool_and(jsonb_path_exists(t.value, '$.users[0]') OR jsonb_path_exists(t.value, '$.groups[0]')) AS named
    FROM agent_versions v
    CROSS JOIN LATERAL jsonb_path_query(v.package, '$.connections.*.triggers.*') AS t(value)
    WHERE t.value ->> 'receiver' = 'web'
    GROUP BY v.agent, v.org_id
)
UPDATE agents a SET visible_to = 'owner' WHERE a.visible_to = 'org'
    AND a.owner_id IS DISTINCT FROM (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')
    AND NOT EXISTS (SELECT 1 FROM web WHERE web.agent = a.name AND web.org_id = a.org_id AND web.named);

-- +goose Down
SET LOCAL charter.mode = 'system';
ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_visible_to_check;
UPDATE agents SET visible_to = 'org' WHERE visible_to = 'owner';
ALTER TABLE agents ALTER COLUMN visible_to SET DEFAULT 'org';
ALTER TABLE agents ADD CONSTRAINT agents_visible_to_check CHECK (visible_to IN ('org', 'installation')
    AND (visible_to = 'org' OR org_id = charter_default_org()));
