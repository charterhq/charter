-- +goose Up
-- Values of the db backend of secrets: only the ciphertext, AES-256-GCM under the master key of the
-- installation, the name as associated data.
CREATE TABLE secret_values (
    name       text PRIMARY KEY,                 -- <name> of db:<name>
    key_id     text NOT NULL,                    -- the first 8 bytes of sha256 of the master key, hex
    nonce      bytea NOT NULL,                   -- 12 bytes
    ciphertext bytea NOT NULL,
    set_by     text NOT NULL,
    set_at     timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE secret_values;
