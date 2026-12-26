-- +goose Up
-- A person reads links with one of the keys they have (spec 037): account_systems, a second store of keys for links
-- alone, gives its keys to system_keys. A core of the release before goes on with account_systems: what it writes there
-- comes here, and a key that is gone here is gone there. The table and the triggers on it are to be removed two weeks
-- after the release at the earliest, see CONTRIBUTING.md.
SET LOCAL charter.mode = 'system';
LOCK TABLE account_systems, secret_values IN SHARE ROW EXCLUSIVE MODE;

-- reads_links: links to the address are read with this key. Without the word of the person it is the only key they have.
ALTER TABLE system_keys ADD COLUMN reads_links boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT system_keys_reads_links_check CHECK (NOT reads_links OR state <> 'revoked');
CREATE UNIQUE INDEX system_keys_reads_links_idx ON system_keys (org_id, account_id, system, address) WHERE reads_links;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION charter_keep_key_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM system_keys k WHERE k.state <> 'revoked'
        AND k.values_name = substring(OLD.name FROM '^((?:sys|me)-[0-9a-f-]{36}-[0-9]+|key-[0-9a-f-]{36})-')) THEN
        RETURN NULL;
    END IF;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE OR REPLACE TRIGGER secret_values_keep_key BEFORE DELETE ON secret_values FOR EACH ROW
    WHEN (OLD.name LIKE 'sys-%' OR OLD.name LIKE 'key-%' OR OLD.name LIKE 'me-%') EXECUTE FUNCTION charter_keep_key_value();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION charter_erase_key_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.values_name <> OLD.values_name OR NEW.state = 'revoked' THEN
        DELETE FROM secret_values WHERE name LIKE OLD.values_name || '-%';
        IF OLD.values_name LIKE 'me-%' THEN
            DELETE FROM account_systems a WHERE 'me-' || a.id || '-' || a.key_rev = OLD.values_name;
        END IF;
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd

-- A key that comes to an address, new, moved or alive again, leaves the links there to the only key the person has had:
-- a key given to an agent does not change what reads links. One that leaves an address reads its links no more.
-- +goose StatementBegin
CREATE FUNCTION charter_key_comes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.reads_links OR NEW.state = 'revoked' THEN
            RETURN NEW;
        END IF;
    ELSIF NEW.address <> OLD.address THEN
        NEW.reads_links := false;
    ELSIF OLD.state <> 'revoked' OR NEW.state = 'revoked' THEN
        RETURN NEW;
    END IF;
    WITH there AS (SELECT id FROM system_keys k WHERE k.org_id = NEW.org_id AND k.account_id = NEW.account_id AND k.system = NEW.system
            AND k.address = NEW.address AND k.state <> 'revoked' AND k.id <> NEW.id)
        UPDATE system_keys SET reads_links = true WHERE id IN (SELECT id FROM there) AND (SELECT count(*) FROM there) = 1 AND NOT reads_links;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER system_keys_comes BEFORE INSERT OR UPDATE OF address, state ON system_keys FOR EACH ROW EXECUTE FUNCTION charter_key_comes();

-- To a core of the release before the key of an agent and the key for links are two: another key it enters for the agent
-- takes the place of neither.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION charter_connection_entered() RETURNS trigger LANGUAGE plpgsql AS $$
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
    IF NEW.key_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM system_connections o WHERE o.key_id = NEW.key_id AND o.id <> NEW.id)
        AND NOT EXISTS (SELECT 1 FROM system_keys k WHERE k.id = NEW.key_id AND (k.reads_links OR k.values_name LIKE 'me-%')) THEN
        UPDATE system_keys SET address = NEW.address, fields = NEW.fields, secrets = NEW.secrets, values_name = 'sys-' || NEW.id || '-' || NEW.key_rev,
            acts_as = NEW.acts_as, state = 'ok', check_reason = '', checked_at = NEW.checked_at, set_at = NEW.set_at WHERE id = NEW.key_id;
    ELSE
        NEW.key_id := charter_new_key(NEW);
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

-- charter_link_key makes a key of the person of what is in account_systems and reads links with it.
-- +goose StatementBegin
CREATE FUNCTION charter_link_key(a account_systems) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    base text;
    free text;
    n int := 1;
BEGIN
    base := left(coalesce((SELECT nullif(s.spec ->> 'title', '') FROM integration_systems s WHERE s.name = a.system), a.system), 74);
    free := base;
    WHILE EXISTS (SELECT 1 FROM system_keys k WHERE k.org_id = a.org_id AND k.account_id = a.account_id AND k.system = a.system AND lower(k.name) = lower(free)) LOOP
        n := n + 1;
        free := base || ' ' || n;
    END LOOP;
    UPDATE system_keys SET reads_links = false WHERE org_id = a.org_id AND account_id = a.account_id AND system = a.system AND address = a.address AND reads_links;
    INSERT INTO system_keys (org_id, account_id, system, address, name, fields, secrets, values_name, acts_as, state, check_reason, checked_at, set_at, reads_links)
        VALUES (a.org_id, a.account_id, a.system, a.address, free, a.fields, a.secrets, 'me-' || a.id || '-' || a.key_rev, a.acts_as, a.state,
            CASE a.state WHEN 'refused' THEN 'not_accepted' ELSE '' END, a.checked_at, a.set_at, true);
END $$;
-- +goose StatementEnd

-- AFTER, and not BEFORE: the core of before writes with ON CONFLICT, and BEFORE INSERT runs for a row that is not inserted.
-- +goose StatementBegin
CREATE FUNCTION charter_link_entered() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    had uuid;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        SELECT k.id INTO had FROM system_keys k WHERE k.values_name = 'me-' || OLD.id || '-' || OLD.key_rev AND k.state <> 'revoked'
            AND NOT EXISTS (SELECT 1 FROM system_connections c WHERE c.key_id = k.id);
    END IF;
    IF had IS NULL THEN
        PERFORM charter_link_key(NEW);
        RETURN NULL;
    END IF;
    UPDATE system_keys SET address = NEW.address, fields = NEW.fields, secrets = NEW.secrets, values_name = 'me-' || NEW.id || '-' || NEW.key_rev,
        acts_as = NEW.acts_as, state = NEW.state, check_reason = '', checked_at = NEW.checked_at, set_at = NEW.set_at WHERE id = had;
    UPDATE system_keys SET reads_links = false WHERE org_id = NEW.org_id AND account_id = NEW.account_id AND system = NEW.system AND address = NEW.address AND reads_links AND id <> had;
    UPDATE system_keys SET reads_links = true WHERE id = had;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER account_systems_entered AFTER INSERT OR UPDATE OF secrets ON account_systems FOR EACH ROW EXECUTE FUNCTION charter_link_entered();

-- A key taken away there goes, unless agents work with it by now.
-- +goose StatementBegin
CREATE FUNCTION charter_link_left() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM system_keys k WHERE k.values_name = 'me-' || OLD.id || '-' || OLD.key_rev AND k.state <> 'revoked'
        AND NOT EXISTS (SELECT 1 FROM system_connections c WHERE c.key_id = k.id);
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER account_systems_left AFTER DELETE ON account_systems FOR EACH ROW EXECUTE FUNCTION charter_link_left();

-- The keys there are. One that came here before a way down and up again only gets its mark back.
UPDATE system_keys k SET reads_links = true FROM account_systems a WHERE k.values_name = 'me-' || a.id || '-' || a.key_rev AND k.state <> 'revoked';
SELECT charter_link_key(a) FROM account_systems a
    WHERE NOT EXISTS (SELECT 1 FROM system_keys k WHERE k.values_name = 'me-' || a.id || '-' || a.key_rev) ORDER BY a.set_at, a.id;

-- +goose Down
DROP TRIGGER account_systems_left ON account_systems;
DROP TRIGGER account_systems_entered ON account_systems;
DROP FUNCTION charter_link_left();
DROP FUNCTION charter_link_entered();
DROP FUNCTION charter_link_key(account_systems);
DROP TRIGGER system_keys_comes ON system_keys;
DROP FUNCTION charter_key_comes();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION charter_connection_entered() RETURNS trigger LANGUAGE plpgsql AS $$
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION charter_erase_key_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.values_name <> OLD.values_name OR NEW.state = 'revoked' THEN
        DELETE FROM secret_values WHERE name LIKE OLD.values_name || '-%';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
ALTER TABLE system_keys DROP COLUMN reads_links;
