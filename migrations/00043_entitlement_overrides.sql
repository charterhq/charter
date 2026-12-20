-- +goose Up
-- What an admin of an organization restricts on top of the resolver: a name turned off, kept for the
-- platform role, or limited. The stricter of the two wins (spec 021). A change adds one to
-- organizations.generation in its transaction, so every replica rereads it within a second.
CREATE TABLE entitlement_overrides (
    org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
    name       text NOT NULL,
    enabled    bool NOT NULL DEFAULT true,
    admin_only bool NOT NULL DEFAULT false,
    -- [{"limit": 20, "period": "month" | null, "per": "org" | "agent" | "account"}]
    limits     jsonb NOT NULL DEFAULT '[]',
    set_by     uuid REFERENCES accounts (id) ON DELETE SET NULL,
    set_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, name)
);

-- +goose Down
DROP TABLE entitlement_overrides;
