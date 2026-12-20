-- +goose Up
-- The organization a connection acts in (spec 022): the pool of the core sets charter.org (an
-- organization) or charter.mode = 'system' (work over every organization) before a query, and the
-- policies of the tables of an organization compare their rows with charter_org(). A connection
-- without a label acts in the only organization of the installation; with two or more it fails.

-- +goose StatementBegin
CREATE FUNCTION charter_system() RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT coalesce(current_setting('charter.mode', true), '') = 'system'
$$;
-- +goose StatementEnd

-- the only organization of the installation, read over every organization; an error with two or more
-- +goose StatementBegin
CREATE FUNCTION charter_sole_org() RETURNS uuid LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
DECLARE
    ids uuid[];
BEGIN
    SELECT array_agg(id) INTO ids FROM (SELECT id FROM organizations LIMIT 2) o;
    IF coalesce(array_length(ids, 1), 0) <> 1 THEN
        RAISE EXCEPTION 'charter: no organization in context';
    END IF;
    RETURN ids[1];
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION charter_org() RETURNS uuid LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN charter_system() THEN NULL
                ELSE coalesce(nullif(current_setting('charter.org', true), '')::uuid, charter_sole_org()) END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION charter_default_org() RETURNS uuid LANGUAGE sql IMMUTABLE AS $$
    SELECT '00000000-0000-0000-0000-000000000001'::uuid
$$;
-- +goose StatementEnd

-- the role of the core gets them with db.Grant
REVOKE EXECUTE ON FUNCTION charter_system(), charter_sole_org(), charter_org(), charter_default_org() FROM PUBLIC;

-- the address of an organization in the UI: /o/<slug>/
ALTER TABLE organizations ADD COLUMN slug text;
UPDATE organizations SET slug = CASE WHEN id = '00000000-0000-0000-0000-000000000001' THEN 'default'
                                     ELSE 'org-' || left(replace(id::text, '-', ''), 12) END;
ALTER TABLE organizations ALTER COLUMN slug SET NOT NULL,
    ADD CONSTRAINT organizations_slug_key UNIQUE (slug),
    ADD CONSTRAINT organizations_slug_check CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$');

-- +goose Down
ALTER TABLE organizations DROP COLUMN slug;
DROP FUNCTION charter_org();
DROP FUNCTION charter_sole_org();
DROP FUNCTION charter_system();
DROP FUNCTION charter_default_org();
