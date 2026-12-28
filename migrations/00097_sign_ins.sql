-- +goose Up
-- A person signs in to a system on the page of its service (spec 045) and pastes no key. What comes of it is a key of the
-- person like any other, a row of system_keys, with key_sign_ins beside it: when it ends and how it is renewed. Its
-- values are in secret_values as <values_name>-access and <values_name>-refresh, and secrets of the row is empty: a core of
-- the release before looks for the fields of the system, finds none and says that the key is not readable. It would call an
-- ended token refused.

-- How the server where people sign in knows this organization. Another address of Charter needs another registration, and
-- what was given to the one before is renewed by that one: only one is current.
CREATE TABLE oauth_clients (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL DEFAULT charter_org() REFERENCES organizations (id) ON DELETE CASCADE,
    issuer       text NOT NULL,
    auth_url     text NOT NULL,
    token_url    text NOT NULL,                      -- a right to renew goes to this address only
    revoke_url   text NOT NULL DEFAULT '',
    names_itself boolean NOT NULL DEFAULT false,     -- the server promised iss in what the browser brings back
    client_id    text NOT NULL,
    auth_method  text NOT NULL CHECK (auth_method IN ('none', 'client_secret_basic', 'client_secret_post')),
    redirect_uri text NOT NULL,
    values_name  text NOT NULL UNIQUE CHECK (values_name ~ '^oac-[0-9a-f-]{36}$'), -- the secret is <values_name>-secret
    secret_until timestamptz,                        -- when the server forgets the secret, NULL – never
    source       text NOT NULL CHECK (source IN ('self', 'person')),
    current      boolean NOT NULL DEFAULT true,
    state        text NOT NULL DEFAULT 'ok' CHECK (state IN ('ok', 'refused')),
    made_by      uuid REFERENCES accounts (id) ON DELETE SET NULL,
    made_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (org_id, id)
);
CREATE UNIQUE INDEX oauth_clients_current_idx ON oauth_clients (org_id, issuer) WHERE current;

CREATE TABLE key_sign_ins (
    key_id          uuid PRIMARY KEY REFERENCES system_keys (id) ON DELETE CASCADE,
    org_id          uuid NOT NULL DEFAULT charter_org(),
    values_name     text NOT NULL,                   -- the row counts only while the key has this name: a core of before may put a pasted key there
    client          uuid NOT NULL,
    resource        text NOT NULL,
    scopes          text[] NOT NULL DEFAULT '{}',
    expires_at      timestamptz,                     -- of the token, NULL – the server did not say
    renews          boolean NOT NULL,
    renewed_at      timestamptz NOT NULL DEFAULT now(),
    ends_at         timestamptz,                     -- of the whole sign-in, NULL – not known
    rev             bigint NOT NULL DEFAULT 1,       -- +1 with every token: a refusal counts only for the token there is
    lease           uuid,                            -- who renews now
    lease_until     timestamptz,
    next_try_at     timestamptz,                     -- not before, after a renewal that failed
    fails           int NOT NULL DEFAULT 0,
    told_refused_at timestamptz,
    told_ending_at  timestamptz,
    CHECK ((lease IS NULL) = (lease_until IS NULL)),
    FOREIGN KEY (org_id, client) REFERENCES oauth_clients (org_id, id)
);
CREATE INDEX key_sign_ins_client_idx ON key_sign_ins (org_id, client);
CREATE INDEX key_sign_ins_renewed_idx ON key_sign_ins (renewed_at) WHERE renews;

-- A sign-in somebody began. The verifier is in the browser only; here is what it has to match.
CREATE TABLE sign_ins (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id      uuid NOT NULL DEFAULT charter_org(),
    account_id  uuid NOT NULL,
    state_hash  text NOT NULL UNIQUE,
    challenge   text NOT NULL,
    system      text NOT NULL DEFAULT '',            -- of the organization, '' – one that is being added
    server      text NOT NULL,                       -- the address the token is for
    private     boolean NOT NULL DEFAULT false,      -- somebody let the core go to that address though it is not a public one
    client      uuid NOT NULL,
    resource    text NOT NULL,
    scopes      text[] NOT NULL DEFAULT '{}',
    ends_after  int NOT NULL DEFAULT 0,              -- days a sign-in lasts by the entry, 0 – not known
    return_to   text NOT NULL,
    state       text NOT NULL DEFAULT 'started' CHECK (state IN ('started', 'exchanging', 'ready', 'used', 'failed', 'expired')),
    error       text NOT NULL DEFAULT '',
    values_name text NOT NULL UNIQUE CHECK (values_name ~ '^key-[0-9a-f-]{36}$'),
    token_until timestamptz,
    renews      boolean NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    FOREIGN KEY (org_id, account_id) REFERENCES organization_members (org_id, account_id) ON DELETE CASCADE,
    FOREIGN KEY (org_id, client) REFERENCES oauth_clients (org_id, id)
);
CREATE INDEX sign_ins_expires_idx ON sign_ins (expires_at);
CREATE INDEX sign_ins_client_idx ON sign_ins (org_id, client);
CREATE INDEX sign_ins_account_idx ON sign_ins (org_id, account_id);

-- How people sign in to a system of the organization. Not in spec: a core of before writes that whole and would lose it.
ALTER TABLE org_systems ADD COLUMN sign_in jsonb;

ALTER TABLE oauth_clients ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_clients FORCE ROW LEVEL SECURITY;
CREATE POLICY oauth_clients_org ON oauth_clients FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
ALTER TABLE key_sign_ins ENABLE ROW LEVEL SECURITY;
ALTER TABLE key_sign_ins FORCE ROW LEVEL SECURITY;
CREATE POLICY key_sign_ins_org ON key_sign_ins FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
ALTER TABLE sign_ins ENABLE ROW LEVEL SECURITY;
ALTER TABLE sign_ins FORCE ROW LEVEL SECURITY;
CREATE POLICY sign_ins_org ON sign_ins FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- The values go with the row whatever takes it: a person who left, an organization, the cleaning. What a sign-in gave to a
-- key stays: secret_values_keep_key keeps the values of a live key.
-- +goose StatementBegin
CREATE FUNCTION charter_erase_sign_in_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.state IN ('failed', 'expired') THEN
        DELETE FROM secret_values WHERE name IN (OLD.values_name || '-access', OLD.values_name || '-refresh');
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER sign_ins_value AFTER DELETE OR UPDATE OF state ON sign_ins FOR EACH ROW EXECUTE FUNCTION charter_erase_sign_in_value();

-- +goose StatementBegin
CREATE FUNCTION charter_erase_client_value() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM secret_values WHERE name = OLD.values_name || '-secret';
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER oauth_clients_value AFTER DELETE ON oauth_clients FOR EACH ROW EXECUTE FUNCTION charter_erase_client_value();

-- +goose Down
SET LOCAL charter.mode = 'system';
-- nobody could renew these, and a core of before cannot read them
DELETE FROM system_keys k USING key_sign_ins s WHERE s.key_id = k.id AND s.values_name = k.values_name;
DROP TABLE sign_ins;
DROP TABLE key_sign_ins;
DROP TABLE oauth_clients;
DROP FUNCTION charter_erase_sign_in_value();
DROP FUNCTION charter_erase_client_value();
ALTER TABLE org_systems DROP COLUMN sign_in;
