package eventmap

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Bounds of the search for where a value really is: enough for the body of any system seen, and no more work for
// one made to be deep.
const (
	searchDepth = 8
	searchNodes = 5000
	searchList  = 3
	searchFound = 3
)

// step is one selector of a path: a name, every element of a list, or something else that is not followed.
type step struct {
	name  string
	every bool
	other bool
}

// Missing says which paths of the map lead nowhere in the events that came, and where the value is when the same
// names stand deeper: a line each, with names of fields and never a value. docs are bodies as decoded from JSON; a
// path found in one of them is right. A field that may be absent, a condition and what a list that is empty would
// hold are told of only when the event has them in another place: that they are not in these events proves nothing.
func (s Spec) Missing(docs []any) []string {
	if len(docs) == 0 {
		return nil
	}
	var out []string
	look := func(at, path string, needed bool) {
		steps, ok := stepsOf(path)
		if !ok || slices.ContainsFunc(docs, func(d any) bool { return leads([]any{d}, steps) }) {
			return
		}
		var found []string
		for _, d := range docs {
			for _, p := range elsewhere(d, steps, needed) {
				if !slices.Contains(found, p) && len(found) < searchFound {
					found = append(found, p)
				}
			}
		}
		switch {
		case len(found) > 0:
			out = append(out, fmt.Sprintf("%s: %s is not in the event, it has %s", at, path, strings.Join(found, " or ")))
		case needed:
			out = append(out, fmt.Sprintf("%s: %s is not in the event", at, path))
		}
	}
	names := make([]string, 0, len(s.Input))
	for name := range s.Input {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		look("input."+name, s.Input[name].Path, !s.Input[name].Optional)
	}
	for _, ps := range []struct {
		at    string
		parts []Part
	}{{"object_key", s.ObjectKey}, {"delivery_id", s.DeliveryID}} {
		for i, p := range ps.parts {
			if p.Path != "" {
				look(fmt.Sprintf("%s[%d]", ps.at, i), p.Path, true)
			}
		}
	}
	for i, g := range s.When {
		for j, c := range g.All {
			look(fmt.Sprintf("when[%d].all[%d]", i, j), c.Path, false)
		}
	}
	return out
}

// stepsOf takes a path apart; false for one that does not parse: Compile says what is wrong with it.
func stepsOf(path string) ([]step, bool) {
	p, err := parse(path)
	if err != nil {
		return nil, false
	}
	// the canonical form: $["a"][*]["b"], the names in double quotes as in JSON
	rest, out := strings.TrimPrefix(p.String(), "$"), []step{}
	for rest != "" {
		if rest[0] != '[' {
			return nil, false
		}
		end, quoted := -1, false
		for i := 1; i < len(rest) && end < 0; i++ {
			switch c := rest[i]; {
			case quoted && c == '\\':
				i++
			case c == '"':
				quoted = !quoted
			case !quoted && c == ']':
				end = i
			}
		}
		if end < 0 {
			return nil, false
		}
		in := rest[1:end]
		rest = rest[end+1:]
		var name string
		switch {
		case in == "*":
			out = append(out, step{every: true})
		case strings.HasPrefix(in, `"`) && json.Unmarshal([]byte(in), &name) == nil:
			out = append(out, step{name: name})
		default:
			return append(out, step{other: true}), true
		}
	}
	return out, len(out) > 0
}

// leads follows the steps from the nodes. It is false only when a name is not there: past a null, an empty list or a
// selector it does not follow nothing can be told, and the path passes.
func leads(nodes []any, steps []step) bool {
	for _, s := range steps {
		if s.other {
			return true
		}
		var next []any
		blank := true // every node may hold the step in another event
		for _, n := range nodes {
			switch x := n.(type) {
			case nil:
			case map[string]any:
				if s.every {
					for _, v := range x {
						next = append(next, v)
					}
					continue
				}
				blank = false
				if v, ok := x[s.name]; ok {
					next = append(next, v)
				}
			case []any:
				if !s.every {
					blank = false
					continue
				}
				next = append(next, x...)
			default:
				blank = false
			}
		}
		if len(next) == 0 {
			return blank
		}
		nodes = next
	}
	return true
}

// Leads says whether a path leads somewhere from the nodes. It is false only when a name of the path is not there:
// what is past a null or an empty list nobody can tell, and the path passes.
func Leads(nodes []any, path string) bool {
	steps, _ := stepsOf(path)
	return leads(nodes, steps) // no steps: the path is the node itself
}

// elsewhere is where in a body the steps lead from below its top; loose looks for the last name alone when the whole
// tail is nowhere.
func elsewhere(doc any, steps []step, loose bool) []string {
	type place struct {
		path string
		node any
	}
	find := func(tail []step, from int) []string {
		var out []string
		level, seen := []place{{"$", doc}}, 0
		for depth := 0; depth <= searchDepth && len(level) > 0 && len(out) < searchFound; depth++ {
			var next []place
			for _, p := range level {
				if seen++; seen > searchNodes {
					return out
				}
				if m, ok := p.node.(map[string]any); ok {
					if _, has := m[tail[0].name]; has && depth >= from && tail[0].name != "" && leads([]any{m}, tail) && len(out) < searchFound {
						out = append(out, p.path+written(tail))
					}
					names := make([]string, 0, len(m))
					for k := range m {
						names = append(names, k)
					}
					sort.Strings(names)
					for _, k := range names {
						next = append(next, place{p.path + written([]step{{name: k}}), m[k]})
					}
				}
				if l, ok := p.node.([]any); ok {
					// the elements of a list are alike: the first ones say what is in them
					for _, v := range l[:min(len(l), searchList)] {
						next = append(next, place{p.path + "[*]", v})
					}
				}
			}
			level = next
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if out := find(steps, 1); len(out) > 0 || !loose {
		return out
	}
	for i := len(steps) - 1; i > 0; i-- {
		if steps[i].name != "" {
			return find(steps[i:], 0)
		}
	}
	return nil
}

// written are steps as people write them: .name, or ["a name"] when it needs quotes.
func written(steps []step) string {
	var b strings.Builder
	for _, s := range steps {
		plain := s.name != "" && !strings.ContainsFunc(s.name, func(r rune) bool {
			return r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
		}) && (s.name[0] < '0' || s.name[0] > '9')
		switch {
		case s.every:
			b.WriteString("[*]")
		case plain:
			b.WriteString("." + s.name)
		default:
			q, _ := json.Marshal(s.name)
			b.WriteString("[" + string(q) + "]")
		}
	}
	return b.String()
}
