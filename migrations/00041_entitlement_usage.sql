-- +goose Up
-- What a meter of entitlements counted, by day in UTC (spec 021): runs started, tokens of models. A row
-- is written only while a limit is set on the name; the window of a limit is the sum of its days.
CREATE TABLE entitlement_usage (
    org_id  uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    name    text NOT NULL,
    per     text NOT NULL CHECK (per IN ('org', 'agent', 'account')),
    per_key text NOT NULL,
    day     date NOT NULL,
    amount  bigint NOT NULL,
    PRIMARY KEY (org_id, name, per, per_key, day)
);

-- +goose Down
DROP TABLE entitlement_usage;
