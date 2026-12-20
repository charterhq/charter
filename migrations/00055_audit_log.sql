-- +goose Up
-- The audit log of spec 022: who did what in which organization, written only with the change it
-- tells of and never changed after. No personal data: an account is its id, its name is read from
-- accounts when the log is read. A row without an organization is of the installation: a login, a
-- logout, an account.
CREATE TABLE audit_log (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- the transaction that wrote the row: an export reads past a cursor (xid, id) only what committed
    xid               xid8 NOT NULL DEFAULT pg_current_xact_id(),
    org_id            uuid,
    at                timestamptz NOT NULL DEFAULT now(),
    actor_kind        text NOT NULL CHECK (actor_kind IN ('person', 'agent', 'token', 'operator', 'system')),
    -- no foreign key: removing an account later makes the log anonymous without changing it
    actor_account     uuid,
    actor_token       text NOT NULL DEFAULT '',
    on_behalf_account uuid,
    agent             text NOT NULL DEFAULT '',
    run_id            uuid,
    action            text NOT NULL,
    target            text NOT NULL DEFAULT '',
    outcome           text NOT NULL DEFAULT 'ok' CHECK (outcome IN ('ok', 'denied')),
    source            text NOT NULL DEFAULT 'api' CHECK (source IN ('ui', 'api', 'cli', 'chat', 'schedule', 'system')),
    details           jsonb NOT NULL DEFAULT '{}'
);
-- the feed of an organization, its export, and the log of the installation (logins and the operator)
CREATE INDEX audit_log_org_at_idx ON audit_log (org_id, at DESC, id DESC);
CREATE INDEX audit_log_org_xid_idx ON audit_log (org_id, xid, id);
CREATE INDEX audit_log_installation_idx ON audit_log (xid, id) WHERE org_id IS NULL OR actor_kind = 'operator';

-- the keys of a person leave the details at any depth
-- +goose StatementBegin
CREATE FUNCTION audit_strip(v jsonb) RETURNS jsonb LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
    CASE jsonb_typeof(v)
    WHEN 'object' THEN
        RETURN coalesce((SELECT jsonb_object_agg(k, audit_strip(x)) FROM jsonb_each(v) AS e(k, x)
                         WHERE k NOT IN ('email', 'username', 'name', 'display_name')), '{}'::jsonb);
    WHEN 'array' THEN
        RETURN coalesce((SELECT jsonb_agg(audit_strip(x) ORDER BY i) FROM jsonb_array_elements(v) WITH ORDINALITY AS e(x, i)), '[]'::jsonb);
    ELSE
        RETURN v;
    END CASE;
END
$$;
-- +goose StatementEnd

-- the rows of audit move over: an action of the default organization, a login and an account of the
-- installation; the name of a person is not kept, a token keeps its name
INSERT INTO audit_log (org_id, at, actor_kind, actor_account, actor_token, action, target, source, details)
SELECT CASE WHEN action LIKE 'auth.%' OR action LIKE 'account.%' THEN NULL ELSE charter_default_org() END,
       created_at,
       CASE WHEN actor_account IS NOT NULL THEN 'person' ELSE 'token' END,
       actor_account,
       CASE WHEN actor_account IS NULL THEN actor ELSE '' END,
       action, target, 'api',
       audit_strip(details)
FROM audit ORDER BY id;
DROP TABLE audit;
DROP FUNCTION audit_strip(jsonb);

-- append only: no role changes or removes a row, the owner of the schema included; only a change of the
-- schema, which the owner may make, takes the trigger away
-- +goose StatementBegin
CREATE FUNCTION audit_log_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'charter: the audit log is append only' USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd
CREATE TRIGGER audit_log_no_change BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_append_only();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_append_only();

-- kind append: an organization reads and adds its own rows; a row of the installation only over every
-- organization (charter.mode = system)
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log FORCE ROW LEVEL SECURITY;
CREATE POLICY audit_log_read ON audit_log FOR SELECT
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
CREATE POLICY audit_log_insert ON audit_log FOR INSERT
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- the names of the accounts of the log, over every organization: a member who left keeps the name
-- in the log. Only the accounts of ids that acted, or were acted for, in the log of org (NULL: of the
-- installation – its rows and the operator's) are named.
-- +goose StatementBegin
CREATE FUNCTION charter_audit_names(org uuid, ids uuid[], OUT account uuid, OUT name text) RETURNS SETOF record
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
    SELECT a.id, a.username FROM accounts a
    WHERE a.id = ANY (ids) AND EXISTS (
        SELECT 1 FROM audit_log l
        WHERE (l.actor_account = a.id OR l.on_behalf_account = a.id)
          AND (l.org_id = org OR org IS NULL AND (l.org_id IS NULL OR l.actor_kind = 'operator')))
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION charter_audit_names(uuid, uuid[]) FROM PUBLIC;

-- how long an organization keeps its log; NULL – as the installation says. No behaviour in 022.
ALTER TABLE organizations ADD COLUMN audit_retention_days int CHECK (audit_retention_days > 0);

-- +goose Down
ALTER TABLE organizations DROP COLUMN audit_retention_days;
DROP FUNCTION charter_audit_names(uuid, uuid[]);
CREATE TABLE audit (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor         text NOT NULL,
    action        text NOT NULL,
    target        text NOT NULL,
    details       jsonb NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now(),
    actor_account uuid REFERENCES accounts (id) ON DELETE RESTRICT
);
INSERT INTO audit (actor, action, target, details, created_at, actor_account)
SELECT actor_token, action, target, details, at, actor_account FROM audit_log
WHERE actor_account IS NULL OR actor_account IN (SELECT id FROM accounts)
ORDER BY id;
DROP TABLE audit_log;
DROP FUNCTION audit_log_append_only();
