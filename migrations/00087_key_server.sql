-- +goose Up
-- The server a key was entered for: a key does not go to another system that has the name later. org_system is NULL for a
-- system of the file. The key of a system of the organization leaves with it.
ALTER TABLE system_keys ADD COLUMN org_system uuid, ADD COLUMN server text NOT NULL DEFAULT '',
    ADD CONSTRAINT system_keys_org_system_fkey FOREIGN KEY (org_id, org_system) REFERENCES org_systems (org_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT system_keys_server_check CHECK ((org_system IS NULL) = (server = ''));
CREATE INDEX system_keys_org_system_idx ON system_keys (org_id, org_system) WHERE org_system IS NOT NULL;

-- +goose Down
SET LOCAL charter.mode = 'system';
-- a core of before would send them to whatever has the name
DELETE FROM system_keys WHERE org_system IS NOT NULL;
ALTER TABLE system_keys DROP COLUMN org_system, DROP COLUMN server;
