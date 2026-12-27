-- +goose Up
-- A run makes several changes (spec 034): a draft is one step of its plan. Every column may be empty: a row without step
-- is of a core of an earlier release, and that core reads the rows as it did.
-- idx is the place in the list, confirm none or person, needs the steps before it that it stands on, state and reason
-- where it is (run.StepState), wait_id the question it was in, shown the names people see instead of numbers.
ALTER TABLE drafts ADD COLUMN step text,
    ADD COLUMN idx integer,
    ADD COLUMN function text,
    ADD COLUMN confirm text CHECK (confirm IN ('none', 'person')),
    ADD COLUMN important boolean,
    ADD COLUMN needs jsonb,
    ADD COLUMN state text,
    ADD COLUMN reason text,
    ADD COLUMN detail text,
    ADD COLUMN wait_id uuid,
    ADD COLUMN shown jsonb;

-- +goose Down
ALTER TABLE drafts DROP COLUMN step, DROP COLUMN idx, DROP COLUMN function, DROP COLUMN confirm, DROP COLUMN important,
    DROP COLUMN needs, DROP COLUMN state, DROP COLUMN reason, DROP COLUMN detail, DROP COLUMN wait_id, DROP COLUMN shown;
