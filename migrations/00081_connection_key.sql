-- +goose Up
-- The key a connection works with. NULL: the key is of the connection alone, as that of a system a package describes.
ALTER TABLE system_connections ADD COLUMN key_id uuid;
-- held_reason is why the agreement does not hold though the key works: other_account – the key is of another account
-- now, and the owner has to agree anew. state is refused meanwhile, for a core that does not know the column.
ALTER TABLE system_connections ADD COLUMN held_reason text NOT NULL DEFAULT '';
ALTER TABLE system_connections ADD CONSTRAINT system_connections_key_fkey FOREIGN KEY (org_id, key_id, system, owner_account)
    REFERENCES system_keys (org_id, id, system, account_id) ON DELETE SET NULL (key_id);
CREATE INDEX system_connections_key_idx ON system_connections (key_id) WHERE key_id IS NOT NULL;

-- +goose Down
SET LOCAL charter.mode = 'system';
-- a core of before reads the key under the name of the connection: the others are entered again
UPDATE system_connections c SET state = 'refused', check_reason = 'no_value'
    FROM system_keys k WHERE k.id = c.key_id AND c.state = 'ok' AND k.values_name <> 'sys-' || c.id || '-' || c.key_rev;
ALTER TABLE system_connections DROP COLUMN key_id;
ALTER TABLE system_connections DROP COLUMN held_reason;
