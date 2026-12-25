-- +goose Up
-- The keys of people who are no members of the organization of their agent any more: until now they stayed when a
-- person was removed, and the agents went on with them. Service accounts are no members of anything and are left alone.
-- The erased keys do not come back.
SET LOCAL charter.mode = 'system';
SELECT 1 FROM integrations_state FOR UPDATE;
WITH people AS (SELECT id FROM accounts WHERE issuer <> 'charter'),
     accesses AS (DELETE FROM integration_accesses c WHERE c.owner_account IN (SELECT id FROM people)
         AND NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account)
         RETURNING 'acc-' || c.id AS name),
     drafts AS (DELETE FROM system_connections c WHERE c.object_id IS NOT NULL AND c.owner_account IN (SELECT id FROM people)
         AND NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account)
         RETURNING 'sys-' || c.id AS name),
     agents AS (UPDATE system_connections c SET state = 'revoked', check_reason = 'owner_left', functions = '{}', schemas = '{}',
             draft = NULL, waiting = NULL, fields = '{}', acts_as = '', key_rev = key_rev + 1
         WHERE c.object_id IS NULL AND c.state <> 'revoked' AND c.owner_account IN (SELECT id FROM people)
         AND NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account)
         RETURNING 'sys-' || c.id AS name),
     gone AS (SELECT name FROM accesses UNION ALL SELECT name FROM drafts UNION ALL SELECT name FROM agents),
     erased AS (DELETE FROM secret_values WHERE name LIKE ANY (SELECT name || '-%' FROM gone))
UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1 WHERE EXISTS (SELECT 1 FROM gone);

-- +goose Down
SELECT 1;
