-- +goose Up
-- A person has an account from the first login: the key is the issuer and the subject of the
-- provider, which stay when the username changes. The service account of the platform has no login:
-- the agents nobody owns yet and the platform tokens act as it.
CREATE TABLE accounts (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issuer        text NOT NULL,
    subject       text NOT NULL,
    -- preferred_username, renewed at every login; '' once another account of the issuer took it
    username      text NOT NULL,
    name          text NOT NULL DEFAULT '',
    email         text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    UNIQUE (issuer, subject)
);
CREATE INDEX accounts_username_idx ON accounts (username);
INSERT INTO accounts (issuer, subject, username) VALUES ('charter', 'platform', 'platform');

-- The platform role of a person, given by the platform. A role from the provider's group is not here.
CREATE TABLE platform_roles (
    account_id uuid PRIMARY KEY REFERENCES accounts (id) ON DELETE RESTRICT,
    granted_by uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    granted_at timestamptz NOT NULL DEFAULT now()
);

-- every session is of an account: the sessions before it end, everyone logs in again
DELETE FROM sessions;
ALTER TABLE sessions
    ADD COLUMN account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    -- the platform token a session was opened with; '' for a person
    ADD COLUMN token_name text NOT NULL DEFAULT '';

-- who acted, as an account; actor stays the name at that moment. NULL for a service token.
ALTER TABLE audit ADD COLUMN actor_account uuid REFERENCES accounts (id) ON DELETE RESTRICT;

-- +goose Down
ALTER TABLE audit DROP COLUMN actor_account;
DELETE FROM sessions;
ALTER TABLE sessions DROP COLUMN token_name, DROP COLUMN account_id;
DROP TABLE platform_roles;
DROP TABLE accounts;
