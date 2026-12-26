-- +goose Up
SET LOCAL charter.mode = 'system';
SELECT 1 FROM integrations_state FOR UPDATE;

-- A value is erased with its key and never before: a core of the release before erases sys-<connection>-*, and other
-- agents may work with that key by now.
-- +goose StatementBegin
CREATE FUNCTION charter_keep_key_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM system_keys k WHERE k.state <> 'revoked'
        AND k.values_name = substring(OLD.name FROM '^(sys-[0-9a-f-]{36}-[0-9]+|key-[0-9a-f-]{36})-')) THEN
        RETURN NULL;
    END IF;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER secret_values_keep_key BEFORE DELETE ON secret_values FOR EACH ROW
    WHEN (OLD.name LIKE 'sys-%' OR OLD.name LIKE 'key-%') EXECUTE FUNCTION charter_keep_key_value();

-- A key that is deleted or taken back stops every agent that works with it, whoever does it: the person, an
-- administrator, or the end of a membership.
-- +goose StatementBegin
CREATE FUNCTION charter_key_gone() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND (NEW.state <> 'revoked' OR OLD.state = 'revoked') THEN
        RETURN NEW;
    END IF;
    UPDATE system_connections SET state = 'revoked', check_reason = CASE TG_OP WHEN 'DELETE' THEN 'key_deleted' ELSE 'key_revoked' END,
        held_reason = '', functions = '{}', schemas = '{}', draft = NULL, waiting = NULL, fields = '{}', acts_as = '',
        key_rev = key_rev + 1, key_id = NULL WHERE key_id = OLD.id;
    IF FOUND THEN
        UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER system_keys_gone BEFORE DELETE OR UPDATE OF state ON system_keys FOR EACH ROW EXECUTE FUNCTION charter_key_gone();

-- +goose StatementBegin
CREATE FUNCTION charter_erase_key_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.values_name <> OLD.values_name OR NEW.state = 'revoked' THEN
        DELETE FROM secret_values WHERE name LIKE OLD.values_name || '-%';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER system_keys_value AFTER DELETE OR UPDATE OF values_name, state ON system_keys FOR EACH ROW EXECUTE FUNCTION charter_erase_key_value();

-- charter_new_key makes the key of a connection as a core of before wrote it, and gives its id; NULL – the owner is no
-- member, or the system is described by a package and its key stays with the connection.
-- +goose StatementBegin
CREATE FUNCTION charter_new_key(c system_connections) RETURNS uuid LANGUAGE plpgsql AS $$
DECLARE
    base text;
    free text;
    n int := 1;
    made uuid;
BEGIN
    SELECT coalesce(nullif(s.spec ->> 'title', ''), s.name) || ' – ' || coalesce(nullif(c.agent, ''), (SELECT nullif(o.title, '') FROM objects o WHERE o.id = c.object_id), 'draft')
        INTO base FROM integration_systems s WHERE s.name = c.system;
    IF base IS NULL OR NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account) THEN
        RETURN NULL;
    END IF;
    base := left(base, 74);
    free := base;
    WHILE EXISTS (SELECT 1 FROM system_keys k WHERE k.org_id = c.org_id AND k.account_id = c.owner_account AND k.system = c.system AND lower(k.name) = lower(free)) LOOP
        n := n + 1;
        free := base || ' ' || n;
    END LOOP;
    INSERT INTO system_keys (org_id, account_id, system, address, name, fields, secrets, values_name, acts_as, state, check_reason, checked_at, set_at)
        VALUES (c.org_id, c.owner_account, c.system, c.address, free, c.fields, c.secrets, 'sys-' || c.id || '-' || c.key_rev, c.acts_as, c.state, c.check_reason, c.checked_at, c.set_at)
        RETURNING id INTO made;
    RETURN made;
END $$;
-- +goose StatementEnd

-- While a core of the release before works next to this one, and after people went back to it: it knows nothing of
-- key_id. A connection it takes back or hands over lets go of its key, and a key it enters becomes one of the person.
-- To be removed two weeks after the release at the earliest, see CONTRIBUTING.md.
-- +goose StatementBegin
CREATE FUNCTION charter_connection_left() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state = 'revoked' OR NEW.owner_account <> OLD.owner_account THEN
        NEW.held_reason := '';
        IF NEW.key_id = OLD.key_id THEN
            NEW.key_id := NULL;
        END IF;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER system_connections_a_left BEFORE UPDATE ON system_connections FOR EACH ROW EXECUTE FUNCTION charter_connection_left();

-- +goose StatementBegin
CREATE FUNCTION charter_connection_entered() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state <> 'ok' OR cardinality(NEW.secrets) = 0 THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'INSERT' THEN
        IF NEW.key_id IS NULL THEN
            NEW.key_id := charter_new_key(NEW);
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.key_id IS DISTINCT FROM OLD.key_id AND NEW.key_id IS NOT NULL THEN
        RETURN NEW;
    END IF;
    NEW.held_reason := '';
    IF NEW.key_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM system_connections o WHERE o.key_id = NEW.key_id AND o.id <> NEW.id) THEN
        UPDATE system_keys SET address = NEW.address, fields = NEW.fields, secrets = NEW.secrets, values_name = 'sys-' || NEW.id || '-' || NEW.key_rev,
            acts_as = NEW.acts_as, state = 'ok', check_reason = '', checked_at = NEW.checked_at, set_at = NEW.set_at WHERE id = NEW.key_id;
    ELSE
        NEW.key_id := charter_new_key(NEW);
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER system_connections_b_entered BEFORE INSERT OR UPDATE OF secrets ON system_connections FOR EACH ROW EXECUTE FUNCTION charter_connection_entered();

-- A core of the release before may have removed a person after 00079 and left the key: there is no member to give it to.
WITH agents AS (UPDATE system_connections c SET state = 'revoked', check_reason = 'owner_left', functions = '{}', schemas = '{}',
             draft = NULL, waiting = NULL, fields = '{}', acts_as = '', key_rev = key_rev + 1
         WHERE c.object_id IS NULL AND c.state <> 'revoked' AND c.owner_account IN (SELECT id FROM accounts WHERE issuer <> 'charter')
         AND NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account)
         RETURNING 'sys-' || c.id AS name),
     drafts AS (DELETE FROM system_connections c WHERE c.object_id IS NOT NULL AND c.owner_account IN (SELECT id FROM accounts WHERE issuer <> 'charter')
         AND NOT EXISTS (SELECT 1 FROM organization_members m WHERE m.org_id = c.org_id AND m.account_id = c.owner_account)
         RETURNING 'sys-' || c.id AS name),
     gone AS (SELECT name FROM agents UNION ALL SELECT name FROM drafts),
     erased AS (DELETE FROM secret_values WHERE name LIKE ANY (SELECT name || '-%' FROM gone))
UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1 WHERE EXISTS (SELECT 1 FROM gone);

-- The keys there are, one of each connection. Equal ones are not joined: only the person knows that they are.
-- +goose StatementBegin
DO $$
DECLARE
    c system_connections;
    made uuid;
    moved boolean := false;
BEGIN
    FOR c IN SELECT * FROM system_connections WHERE state <> 'revoked' AND cardinality(secrets) > 0 ORDER BY set_at, id LOOP
        made := charter_new_key(c);
        IF made IS NOT NULL THEN
            UPDATE system_connections SET key_id = made WHERE id = c.id;
            moved := true;
        END IF;
    END LOOP;
    IF moved THEN
        UPDATE integrations_state SET generation = generation + 1, values_generation = values_generation + 1;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER system_connections_b_entered ON system_connections;
DROP TRIGGER system_connections_a_left ON system_connections;
DROP TRIGGER system_keys_value ON system_keys;
DROP TRIGGER system_keys_gone ON system_keys;
DROP TRIGGER secret_values_keep_key ON secret_values;
DROP FUNCTION charter_connection_entered();
DROP FUNCTION charter_connection_left();
DROP FUNCTION charter_new_key(system_connections);
DROP FUNCTION charter_erase_key_value();
DROP FUNCTION charter_key_gone();
DROP FUNCTION charter_keep_key_value();
