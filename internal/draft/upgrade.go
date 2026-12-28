package draft

import (
	"maps"
	"path"
	"slices"
	"strings"
)

// The form of a package changes between releases, and agents published before are at work with files of the form of their
// day. Whoever changes one of them should not have to know that: the files are brought to the form of this core as they are
// read, and mean the same. A release that takes a form away adds its step here and a package of that form to
// internal/pkg/testdata/published, where every form that was ever published has to load.

// Upgrade brings the files of a published version to the form this core reads. A file it cannot rewrite exactly stays as it
// is, and the check of the package says what is wrong with it.
func Upgrade(files []File) []File {
	out := slices.Clone(files)
	steps := map[string]string{} // the id of the single change by scenario
	for i, f := range out {
		name, ok := ScenarioOf(f.Path)
		if !ok || f.Deleted {
			continue
		}
		if text, id, err := listOfActions(f.Content); err == nil && text != f.Content {
			out[i].Content, steps[name] = text, id
		}
	}
	for i, f := range out {
		dir, file := path.Split(f.Path)
		name, ok := strings.CutPrefix(strings.TrimSuffix(dir, "/eval/cases/"), "scenarios/")
		id, changed := steps[name]
		if !ok || !changed || f.Deleted || !strings.HasSuffix(file, ".yml") {
			continue
		}
		if text, err := checksOfActions(f.Content, id); err == nil {
			out[i].Content = text
		}
	}
	return out
}

// listOfActions puts the single action of a scenario.yml of before 0.40 into the list that took its place: spec.action,
// action_input, action_render, action_outcome and approval.required become spec.actions with one step. id is the step, ""
// for a scenario that had the fields and no action. A file of another form comes back as it was.
func listOfActions(content string) (text, id string, err error) {
	values, _, err := decode(content)
	if err != nil {
		return "", "", err
	}
	spec, _ := values["spec"].(map[string]any)
	approval, _ := spec["approval"].(map[string]any)
	required, asks := approval["required"].(bool)
	old := []string{"action", "action_input", "action_render", "action_outcome"}
	if !asks && !slices.ContainsFunc(old, func(k string) bool { return spec[k] != nil }) || spec["actions"] != nil {
		return content, "", nil
	}
	function, _ := spec["action"].(string)
	if function != "" {
		_, fn, _ := strings.Cut(function, ".")
		id = stepID(fn)
		step := map[string]any{"id": id, "title": function, "function": function, "confirm": "none"}
		if required {
			step["confirm"] = "person"
		}
		for from, to := range map[string]string{"action_input": "input", "action_render": "render", "action_outcome": "outcome"} {
			if v := spec[from]; v != nil {
				step[to] = v
			}
		}
		if content, err = setValue(content, []any{"spec", "actions"}, []any{step}); err != nil {
			return "", "", err
		}
	}
	// how the question is asked stays, a scenario that asks nothing has no use for it
	kept := maps.Clone(approval)
	delete(kept, "required")
	if function != "" && required && len(kept) > 0 {
		if content, err = remove(content, []any{"spec", "approval", "required"}); err != nil {
			return "", "", err
		}
	} else if approval != nil {
		old = append(old, "approval")
	}
	for _, k := range old {
		if spec[k] == nil {
			continue
		}
		if content, err = remove(content, []any{"spec", k}); err != nil {
			return "", "", err
		}
	}
	return content, id, nil
}

// checksOfActions names the step in the checks of a case: {action: true} was {actions: [id]} before there was a list.
func checksOfActions(content, id string) (string, error) {
	values, _, err := decode(content)
	if err != nil {
		return "", err
	}
	checks, _ := values["checks"].([]any)
	for i, c := range checks {
		m, _ := c.(map[string]any)
		does, ok := m["action"].(bool)
		if !ok || len(m) != 1 {
			continue
		}
		ids := []any{}
		if does && id != "" {
			ids = append(ids, id)
		}
		if content, err = setValue(content, []any{"checks", i, "actions"}, ids); err != nil {
			return "", err
		}
		if content, err = remove(content, []any{"checks", i, "action"}); err != nil {
			return "", err
		}
	}
	return content, nil
}

// remove takes a key with its value out of a block. Every other line stays.
func remove(content string, keys []any) (string, error) {
	was, root, err := decode(content)
	if err != nil {
		return "", err
	}
	parent, key, n, err := at(root, keys)
	if err != nil || n == nil || key == nil {
		return "", ErrUnsupported
	}
	lines := strings.SplitAfter(content, "\n")
	var out string
	if len(parent.Content) > 2 && parent.Line == last(parent) { // a block written in one line
		rest := map[string]any{}
		if err := parent.Decode(&rest); err != nil {
			return "", err
		}
		delete(rest, key.Value)
		if out, err = replaceSpan(lines, parent, flow(rest)); err != nil {
			return "", err
		}
	} else {
		if len(parent.Content) == 2 || strings.TrimSpace(lines[key.Line-1][:offset(lines[key.Line-1], key.Column)]) != "" {
			return "", ErrUnsupported
		}
		out = strings.Join(lines[:key.Line-1], "") + strings.Join(lines[last(n):], "")
	}
	return checked(out, was, keys, nil)
}
