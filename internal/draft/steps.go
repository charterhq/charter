package draft

import (
	"path"
	"slices"
	"strings"
)

// Step is a change of a scenario as the files of a package have it.
type Step struct {
	ID       string
	Title    string
	Function string
	// Ask: a person agrees before it goes.
	Ask       bool
	Important bool
	// After and From are what it stands on: ids of steps, "step.value" by argument. Templates are the files of render.
	After     []string
	From      map[string]string
	Templates []string
	// Input is the field of the result with the arguments; Drawn are those its templates write.
	Input string
	Drawn []string
}

// ScenarioOf is the scenario a file belongs to as its scenario.yml; ok is false for any other file.
func ScenarioOf(p string) (name string, ok bool) {
	dir, file := path.Split(p)
	parent, name := path.Split(strings.TrimSuffix(dir, "/"))
	return name, file == "scenario.yml" && parent == "scenarios/" && name != ""
}

// OutputSchema is the file of the schema of the result a scenario.yml names.
func OutputSchema(content string) string {
	values, _, err := decode(content)
	if err != nil {
		return ""
	}
	spec, _ := values["spec"].(map[string]any)
	name, _ := spec["output_schema"].(string)
	return name
}

// Steps are the changes of a scenario.yml; none of one that does not read.
func Steps(content string) []Step {
	values, _, err := decode(content)
	if err != nil {
		return nil
	}
	spec, _ := values["spec"].(map[string]any)
	list, _ := spec["actions"].([]any)
	var out []Step
	for _, it := range list {
		m, _ := it.(map[string]any)
		text := func(k string) string { s, _ := m[k].(string); return s }
		s := Step{ID: text("id"), Title: text("title"), Function: text("function"), Ask: text("confirm") != "none", Input: text("input")}
		if s.ID == "" {
			return nil
		}
		s.Important, _ = m["important"].(bool)
		after, _ := m["after"].([]any)
		for _, a := range after {
			if id, ok := a.(string); ok {
				s.After = append(s.After, id)
			}
		}
		from, _ := m["from"].(map[string]any)
		for arg, v := range from {
			if ref, ok := v.(string); ok {
				if s.From == nil {
					s.From = map[string]string{}
				}
				s.From[arg] = ref
			}
		}
		draws, _ := m["render"].([]any)
		for _, d := range draws {
			r, _ := d.(map[string]any)
			if name, ok := r["template"].(string); ok {
				s.Templates = append(s.Templates, name)
			}
			if arg, ok := r["field"].(string); ok {
				s.Drawn = append(s.Drawn, arg)
			}
		}
		out = append(out, s)
	}
	return out
}

// Midway is a change the model of a scenario may make itself while it works.
type Midway struct {
	Function string
	Max      int
}

// MidwayChanges are those of a scenario.yml; none of one that does not read.
func MidwayChanges(content string) []Midway {
	values, _, err := decode(content)
	if err != nil {
		return nil
	}
	spec, _ := values["spec"].(map[string]any)
	list, _ := spec["changes"].([]any)
	var out []Midway
	for _, it := range list {
		m, _ := it.(map[string]any)
		fn, _ := m["function"].(string)
		most, _ := m["max"].(int)
		if fn != "" {
			out = append(out, Midway{Function: fn, Max: most})
		}
	}
	return out
}

// StepChoice is what a person says of a step; nil – nothing.
type StepChoice struct {
	Ask       *bool
	Important *bool
}

// SetStep writes a choice into a scenario.yml. Every other byte stays; a place that cannot be changed so is ErrUnsupported.
func SetStep(content, id string, c StepChoice) (string, error) {
	steps := Steps(content)
	i := slices.IndexFunc(steps, func(s Step) bool { return s.ID == id })
	if i < 0 {
		return "", ErrUnsupported
	}
	var err error
	if c.Ask != nil && *c.Ask != steps[i].Ask {
		confirm := "none"
		if *c.Ask {
			confirm = "person"
		}
		if content, err = setValue(content, []any{"spec", "actions", i, "confirm"}, confirm); err != nil {
			return "", err
		}
	}
	if c.Important != nil && *c.Important != steps[i].Important {
		if content, err = setValue(content, []any{"spec", "actions", i, "important"}, *c.Important); err != nil {
			return "", err
		}
	}
	return content, nil
}
