-- +goose Up
-- What a person chose by hand for a step of a draft (spec 034): a model that writes the scenario anew does not undo it.
-- function finds the step when it comes back under another id.
CREATE TABLE draft_step_choices (
    org_id    uuid NOT NULL DEFAULT charter_org(),
    object_id uuid NOT NULL,
    scenario  text NOT NULL,
    step      text NOT NULL,
    function  text NOT NULL,
    confirm   text CHECK (confirm IN ('none', 'person')),
    important boolean,
    chosen_by text NOT NULL,
    chosen_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (object_id, scenario, step),
    FOREIGN KEY (org_id, object_id) REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX draft_step_choices_org_idx ON draft_step_choices (org_id, object_id);
ALTER TABLE draft_step_choices ENABLE ROW LEVEL SECURITY;
ALTER TABLE draft_step_choices FORCE ROW LEVEL SECURITY;
CREATE POLICY draft_step_choices_org ON draft_step_choices FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE draft_step_choices;
