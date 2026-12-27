package integration

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/schema"
)

// maxSystemCanaries is how many reads a trial of one system makes.
const maxSystemCanaries = 5

// SystemCanary is a call that reads, for the core to try the system with: does it answer as the package says.
type SystemCanary struct {
	Function string         `json:"function" yaml:"function"`
	Args     map[string]any `json:"args,omitempty" yaml:"args"`
	// Sample: people see its answer before they publish.
	Sample bool `json:"sample,omitempty" yaml:"sample"`
	// From are the arguments taken from the answer of another canary: the id of a record nobody can write beforehand.
	From map[string]CanaryFrom `json:"from,omitempty" yaml:"from"`
}

// CanaryFrom is a value in the answer of another canary, as the agent gets it.
type CanaryFrom struct {
	Function string `json:"function" yaml:"function"`
	Path     string `json:"path" yaml:"path"`
}

// checkCanaries says what is wrong with the canaries of a system a package describes.
func (s *System) checkCanaries(add func(string, string, ...any)) {
	if len(s.Canaries) > maxSystemCanaries {
		add("canaries", "more than %d", maxSystemCanaries)
	}
	plain := map[string]bool{} // those another one may take a value from
	for _, c := range s.Canaries {
		plain[c.Function] = plain[c.Function] || len(c.From) == 0
	}
	shown := false
	seen := map[string]bool{}
	for i, c := range s.Canaries {
		at := fmt.Sprintf("canaries[%d]", i)
		f, ok := s.Functions[c.Function]
		switch {
		case !ok:
			add(at+".function", "the system has no function %q", c.Function)
			continue
		case f.Effect != EffectRead:
			add(at+".function", "%s changes the system: a canary only reads", c.Function)
			continue
		case seen[c.Function]:
			add(at+".function", "%s is there twice", c.Function)
		}
		seen[c.Function] = true
		shown = shown || c.Sample
		var in struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		_ = json.Unmarshal(f.Schema, &in)
		for _, a := range slices.Sorted(maps.Keys(c.From)) {
			from := c.From[a]
			if _, ok := in.Properties[a]; !ok {
				add(at+".from."+a, "%s has no such argument", c.Function)
			}
			if _, twice := c.Args[a]; twice {
				add(at+".from."+a, "is in args too")
			}
			if !plain[from.Function] || from.Function == c.Function {
				add(at+".from."+a, "%q is no other canary that takes nothing from others", from.Function)
			}
			if err := eventmap.CheckPath(from.Path); err != nil {
				add(at+".from."+a, "%v", err)
			}
		}
		if len(c.From) > 0 {
			for _, a := range in.Required {
				_, given := c.Args[a]
				if _, taken := c.From[a]; !given && !taken {
					add(at, "%s needs the argument %s", c.Function, a)
				}
			}
			continue
		}
		b, err := json.Marshal(c.arguments(nil))
		if err != nil {
			add(at+".args", "%v", err)
			continue
		}
		for _, w := range schema.Check(f.Schema, b) {
			add(at+".args", "%s", w)
		}
	}
	if !shown {
		add("canaries", "mark one with sample: true: its answer is what people see before they publish")
	}
}

func (c SystemCanary) arguments(taken map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, c.Args)
	maps.Copy(out, taken)
	return out
}

// Arguments are those of the call, with the values taken from the answers of the canaries before it; of is the
// function that gave none, "" – they are whole.
func (c SystemCanary) Arguments(answers map[string]any) (args json.RawMessage, of string) {
	taken := map[string]any{}
	for _, a := range slices.Sorted(maps.Keys(c.From)) {
		v, ok := eventmap.Select(answers[c.From[a].Function], c.From[a].Path)
		if !ok {
			return nil, c.From[a].Function
		}
		taken[a] = v
	}
	args, _ = json.Marshal(c.arguments(taken))
	return args, ""
}

// CanariesInOrder are the canaries with those that take from others after them.
func (s *System) CanariesInOrder() []SystemCanary {
	out := slices.Clone(s.Canaries)
	slices.SortStableFunc(out, func(a, b SystemCanary) int { return min(len(a.From), 1) - min(len(b.From), 1) })
	return out
}
