-- +goose Up
-- Events of actions for subscribers (spec 021): an outbox written in the transaction of the action,
-- only while a subscriber is configured. A subscriber reads them in the order of transaction ids:
-- seq is taken before a transaction commits, so a cursor by seq alone would skip a slow one; the
-- dispatcher reads only what committed before any open transaction began (xid < xmin).
CREATE TABLE action_events (
    seq           bigserial PRIMARY KEY,
    key           text NOT NULL UNIQUE,
    org_id        uuid NOT NULL,
    action        text NOT NULL,
    actor_account uuid,
    actor_token   text NOT NULL DEFAULT '',
    agent         text NOT NULL DEFAULT '',
    object_id     uuid,
    run_id        uuid,
    quantities    jsonb NOT NULL DEFAULT '{}',
    attrs         jsonb NOT NULL DEFAULT '{}',
    at            timestamptz NOT NULL DEFAULT now(),
    xid           xid8 NOT NULL DEFAULT pg_current_xact_id()
);
CREATE INDEX action_events_order_idx ON action_events (xid, seq);

-- where each subscriber stopped: the last event it was given
CREATE TABLE action_subscribers (
    name       text PRIMARY KEY,
    xid        xid8 NOT NULL DEFAULT '0',
    seq        bigint NOT NULL DEFAULT 0,
    last_error text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE action_subscribers;
DROP TABLE action_events;
