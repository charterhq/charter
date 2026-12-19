-- +goose Up
-- A bearer token with an owner acts as the account of its owner: it sees and publishes the agents of
-- the account and hands runs to them. Tokens of CHARTER_PLATFORM and the service account have none.
CREATE TABLE api_token_owners (
    name       text PRIMARY KEY,
    account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    bound_by   uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    bound_at   timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE api_token_owners;
