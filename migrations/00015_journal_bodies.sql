-- +goose Up
-- Bodies of steps: what a model call added and answered, the arguments and the result of a tool, the
-- parameters and the answer of an action, the message of a delivery. Masked and clipped before they
-- are written; deleted by age, the step row stays with has_body to say a body was there.
CREATE TABLE run_step_bodies (
    run_id           uuid NOT NULL,
    seq              bigint NOT NULL,
    input            text,
    output           text,
    input_bytes      int NOT NULL DEFAULT 0,
    output_bytes     int NOT NULL DEFAULT 0,
    input_truncated  boolean NOT NULL DEFAULT false,
    output_truncated boolean NOT NULL DEFAULT false,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (run_id, seq),
    FOREIGN KEY (run_id, seq) REFERENCES run_steps (run_id, seq) ON DELETE CASCADE
);
-- B-tree, not BRIN: retention frees pages and new bodies fill them, so the table loses its time order.
CREATE INDEX run_step_bodies_created_idx ON run_step_bodies (created_at);

-- Instructions of model stages, once per text: sha256 of the masked text. created_at is refreshed at
-- most once a day while the text is in use, so retention deletes by age alone.
CREATE TABLE run_instructions (
    hash       text PRIMARY KEY,
    text       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE run_steps ADD COLUMN has_body boolean NOT NULL DEFAULT false;
ALTER TABLE runs ADD COLUMN instructions_hash text;

-- +goose Down
ALTER TABLE runs DROP COLUMN instructions_hash;
ALTER TABLE run_steps DROP COLUMN has_body;
DROP TABLE run_instructions;
DROP TABLE run_step_bodies;
