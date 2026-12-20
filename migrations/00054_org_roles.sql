-- +goose Up
-- Roles of members of an organization (spec 022, S3): an admin does everything in the organization
-- (members, limits, its state, grants of connections), a member works with the agents it owns and the
-- objects it is on. The operator of the installation is not a role of a member: platform_roles.
ALTER TABLE organization_members ADD COLUMN role text NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member'));
-- whoever had the platform role administers the default organization, as it did before 022
UPDATE organization_members SET role = 'admin'
WHERE org_id = '00000000-0000-0000-0000-000000000001' AND account_id IN (SELECT account_id FROM platform_roles);

-- an account made later joins the default organization only while it is the only one: with several,
-- an administrator adds a person to an organization
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION organization_join() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
BEGIN
    IF (SELECT count(*) FROM organizations) = 1 THEN
        INSERT INTO organization_members (org_id, account_id)
        VALUES ('00000000-0000-0000-0000-000000000001', NEW.id) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- the organization a caller works in, over every organization, in one query: the one asked for if
-- the account is its member, else the one it joined first; orgs is how many it is a member of. No row:
-- not a member of the one asked for, or of none.
-- +goose StatementBegin
CREATE FUNCTION charter_caller(account uuid, want uuid, OUT org uuid, OUT role text, OUT orgs int) RETURNS SETOF record
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
    SELECT m.org_id, m.role, (SELECT count(*) FROM organization_members x WHERE x.account_id = account)::int
    FROM organization_members m
    WHERE m.account_id = account AND (want IS NULL OR m.org_id = want)
    ORDER BY m.joined_at, m.org_id
    LIMIT 1
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION charter_caller(uuid, uuid) FROM PUBLIC;

-- +goose Down
DROP FUNCTION charter_caller(uuid, uuid);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION organization_join() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, public SET charter.mode = 'system' AS $$
BEGIN
    INSERT INTO organization_members (org_id, account_id)
    VALUES ('00000000-0000-0000-0000-000000000001', NEW.id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER TABLE organization_members DROP COLUMN role;
