-- +goose Up
-- An application an administrator made at a service that registers nobody by itself (spec 045). What was entered is new until
-- somebody signs in by it: the one before works till then.
ALTER TABLE oauth_clients DROP CONSTRAINT oauth_clients_state_check;
ALTER TABLE oauth_clients ADD CONSTRAINT oauth_clients_state_check CHECK (state IN ('ok', 'refused', 'new') AND (state <> 'new' OR NOT current));

-- +goose Down
SET LOCAL charter.mode = 'system';
DELETE FROM sign_ins WHERE client IN (SELECT id FROM oauth_clients WHERE state = 'new');
DELETE FROM oauth_clients WHERE state = 'new';
ALTER TABLE oauth_clients DROP CONSTRAINT oauth_clients_state_check;
ALTER TABLE oauth_clients ADD CONSTRAINT oauth_clients_state_check CHECK (state IN ('ok', 'refused'));
