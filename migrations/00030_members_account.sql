-- +goose Up
-- A role on an object belongs to an account: only a row with an account gives rights. Rows before it
-- name a person only; they take the account at the person's first login.
ALTER TABLE object_members ADD COLUMN account_id uuid REFERENCES accounts (id) ON DELETE RESTRICT;
CREATE INDEX object_members_account_idx ON object_members (account_id);

-- +goose Down
ALTER TABLE object_members DROP COLUMN account_id;
