-- +goose Up
-- Who approved a draft by account, and whether as the platform: a publication from an object whose
-- creator has no account belongs to who approved it, and only the platform publishes over an agent
-- of someone else.
ALTER TABLE drafts ADD COLUMN approved_account uuid REFERENCES accounts (id) ON DELETE RESTRICT,
                   ADD COLUMN approved_platform boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE drafts DROP COLUMN approved_account, DROP COLUMN approved_platform;
