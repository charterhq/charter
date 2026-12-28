package draft

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Connection is what the owner of a draft chose in the card of a system: the core writes it into the files of
// the package, no model does (spec 030).
type Connection struct {
	System   string
	Scenario string
	// Reads are the functions the model calls while it works.
	Reads []string
	// Changes are the functions the scenario changes something with: a new one goes last in its list, one that is there
	// stays in its place.
	Changes []NewChange
}

// NewChange is a change a scenario is to make.
type NewChange struct {
	Function string
	// Title is what it does, for people.
	Title string
	// Arguments is the JSON Schema of its arguments, When – when the agent does it.
	Arguments json.RawMessage
	When      string
	// Auto – the owner lets it go by itself: a step that asks would ask all the same.
	Auto bool
}

// gathers says whether the core reads by the function before the model of the scenario.
func gathers(scenario, function string) bool {
	var doc struct {
		Spec struct {
			Gather []struct {
				Function string `yaml:"function"`
			} `yaml:"gather"`
		} `yaml:"spec"`
	}
	if yaml.Unmarshal([]byte(scenario), &doc) != nil {
		return false
	}
	for _, g := range doc.Spec.Gather {
		if g.Function == function {
			return true
		}
	}
	return false
}

// ScenarioFile is the file of a scenario.
func ScenarioFile(name string) string { return path.Join("scenarios", name, "scenario.yml") }

// Connect writes a connection into the files of a package and returns the files that changed, whole. Every other
// byte of them stays; a place the core cannot change in this way is ErrUnsupported and nothing is written.
func Connect(files []File, c Connection) ([]File, error) {
	texts := map[string]string{}
	for _, f := range files {
		if !f.Deleted {
			texts[f.Path] = f.Content
		}
	}
	scenario := ScenarioFile(c.Scenario)
	for _, p := range []string{AgentFile, scenario} {
		if _, ok := texts[p]; !ok {
			return nil, fmt.Errorf("the package has no %s", p)
		}
	}
	was := map[string]string{AgentFile: texts[AgentFile], scenario: texts[scenario]}

	functions := slices.Clone(c.Reads)
	for _, ch := range c.Changes {
		functions = append(functions, ch.Function)
	}
	var err error
	if texts[AgentFile], err = declare(texts[AgentFile], c.System, functions); err != nil {
		return nil, fmt.Errorf("%s: %w", AgentFile, err)
	}
	text := texts[scenario]
	// what the core gathers before the model is agreed to in the same card, and is no tool of the model for that
	reads := slices.DeleteFunc(slices.Clone(c.Reads), func(r string) bool { return gathers(text, c.System+"."+r) })
	for _, r := range reads {
		if text, err = addItem(text, []any{"spec", "tools"}, c.System+"."+r); err != nil {
			return nil, fmt.Errorf("%s: %w", scenario, err)
		}
	}
	values, _, err := decode(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", scenario, err)
	}
	spec, _ := values["spec"].(map[string]any)
	if len(reads) > 0 && spec["level"] == 1 {
		if text, err = setValue(text, []any{"spec", "level"}, 2); err != nil {
			return nil, fmt.Errorf("%s: %w", scenario, err)
		}
	}
	if len(c.Changes) > 0 {
		name, _ := spec["output_schema"].(string)
		output := path.Join("scenarios", c.Scenario, name)
		schema, ok := texts[output]
		if !ok || name == "" {
			return nil, fmt.Errorf("the package has no schema of the result of %s", c.Scenario)
		}
		was[output] = schema
		for _, ch := range c.Changes {
			if text, texts[output], err = addChange(text, texts[output], c.System, ch); err != nil {
				return nil, fmt.Errorf("%s: %w", scenario, err)
			}
		}
		if text, err = setValue(text, []any{"spec", "autonomy"}, "act"); err != nil {
			return nil, fmt.Errorf("%s: %w", scenario, err)
		}
	}
	texts[scenario] = text

	out := []File{}
	for p, before := range was {
		if texts[p] != before {
			out = append(out, File{Path: p, Content: texts[p]})
		}
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// addChange puts a change into the list of a scenario and its arguments into the schema of the result.
func addChange(text, schema, system string, c NewChange) (string, string, error) {
	values, _, err := decode(text)
	if err != nil {
		return "", "", err
	}
	spec, _ := values["spec"].(map[string]any)
	steps, _ := spec["actions"].([]any)
	function, ids := system+"."+c.Function, []string{}
	midway, _ := spec["changes"].([]any)
	for _, it := range midway {
		if m, _ := it.(map[string]any); m["function"] == function {
			return text, schema, nil // the model calls it while it works, its arguments are no part of the result
		}
	}
	for i, it := range steps {
		step, _ := it.(map[string]any)
		id, _ := step["id"].(string)
		ids = append(ids, id)
		if step["function"] != function {
			continue
		}
		// it is there: the arguments are those the system shows now, the place and the words stay
		input, _ := step["input"].(string)
		if schema, input, err = argument(schema, system, c, input); err != nil {
			return "", "", err
		}
		if text, err = setValue(text, []any{"spec", "actions", i, "input"}, input); err != nil {
			return "", "", err
		}
		if c.Auto {
			text, err = setValue(text, []any{"spec", "actions", i, "confirm"}, "none")
		}
		return text, schema, err
	}
	for _, it := range steps {
		if step, _ := it.(map[string]any); step["input"] == nil {
			return "", "", fmt.Errorf("the action %v takes the whole result for its arguments, a second one has no place: %w", step["id"], ErrUnsupported)
		}
	}
	var input string
	if schema, input, err = argument(schema, system, c, ""); err != nil {
		return "", "", err
	}
	id := stepID(c.Function)
	for n := 2; slices.Contains(ids, id); n++ {
		id = fmt.Sprintf("%s_%d", stepID(c.Function), n)
	}
	title, confirm := strings.Join(strings.Fields(c.Title), " "), "person"
	if title == "" {
		title = c.Function
	}
	if c.Auto {
		confirm = "none"
	}
	text, err = addItem(text, []any{"spec", "actions"}, map[string]any{"id": id, "title": title, "function": function, "input": input, "confirm": confirm})
	return text, schema, err
}

// stepID is an id of a step made of the name of a function.
func stepID(fn string) string {
	id := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return '_'
	}, strings.ToLower(fn))
	if id == "" || id[0] < 'a' || id[0] > 'z' {
		id = "do_" + id
	}
	return id[:min(len(id), 60)]
}

// Declare names functions of a system in agent.yml alone and leaves the scenarios as they are. The files come
// back whole.
func Declare(files []File, system string, functions []string) ([]File, error) {
	out := slices.Clone(files)
	for i, f := range out {
		if f.Path != AgentFile || f.Deleted {
			continue
		}
		text, err := declare(f.Content, system, functions)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", AgentFile, err)
		}
		out[i] = File{Path: f.Path, Content: text, Base: f.Base && text == f.Content}
		return out, nil
	}
	return nil, fmt.Errorf("the package has no %s", AgentFile)
}

// declare names the system with its functions among the tools of the agent.
func declare(content, system string, functions []string) (string, error) {
	values, _, err := decode(content)
	if err != nil {
		return "", err
	}
	spec, _ := values["spec"].(map[string]any)
	tools, _ := spec["tools"].([]any)
	for i, t := range tools {
		m, _ := t.(map[string]any)
		if m["ref"] != system {
			continue
		}
		if have, _ := m["functions"].([]any); len(have) == 0 {
			return content, nil // every function of the system is declared
		}
		for _, f := range functions {
			if content, err = addItem(content, []any{"spec", "tools", i, "functions"}, f); err != nil {
				return "", err
			}
		}
		return content, nil
	}
	list := []any{}
	for _, f := range functions {
		list = append(list, f)
	}
	return addItem(content, []any{"spec", "tools"}, map[string]any{"ref": system, "functions": list})
}

// argument puts the arguments of the change into the schema of the result: a property the model fills when it
// is time for the change and leaves out when it is not. name is the property the change has already.
func argument(content, system string, c NewChange, name string) (string, string, error) {
	var arg map[string]any
	if err := json.Unmarshal(c.Arguments, &arg); err != nil || arg == nil {
		return "", "", errors.New("the arguments of the function have no schema")
	}
	delete(arg, "$schema")
	if c.When != "" {
		arg["description"] = c.When
	}
	if bytes.Contains(c.Arguments, []byte(`"$ref"`)) && arg["$id"] == nil {
		arg["$id"] = "urn:charter:" + system + ":" + c.Function // its references are to itself, not to the result
	}
	var doc struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return "", "", err
	}
	if name == "" {
		for _, n := range []string{c.Function, system + "_" + c.Function} {
			if _, taken := doc.Properties[n]; !taken {
				name = n
				break
			}
		}
		if name == "" {
			return "", "", fmt.Errorf("the result has a field %s of its own: %w", c.Function, ErrUnsupported)
		}
	}
	raw, err := json.Marshal(arg)
	if err != nil {
		return "", "", err
	}
	out, err := setProperty(content, name, raw)
	return out, name, err
}

// setProperty writes one property of a JSON Schema and leaves every other byte as it is.
func setProperty(content, name string, value json.RawMessage) (string, error) {
	var was, is map[string]any
	if err := json.Unmarshal([]byte(content), &was); err != nil {
		return "", err
	}
	start, end, ok := member(content, 0, "properties")
	if !ok || content[start] != '{' {
		return "", ErrUnsupported
	}
	line := content[strings.LastIndexByte(content[:start], '\n')+1 : start]
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))] + "  "
	key, _ := json.Marshal(name)
	var out string
	if from, to, there := member(content, start, name); there {
		out = content[:from] + string(value) + content[to:]
	} else {
		after := content[start+1 : end-1]
		switch {
		case strings.TrimSpace(after) == "":
			after = "\n" + strings.TrimSuffix(indent, "  ")
		case strings.HasPrefix(strings.TrimLeft(after, " \t"), "\n"), strings.HasPrefix(after, "\r\n"):
			after = "," + after
		default:
			after = ", " + strings.TrimLeft(after, " \t")
		}
		out = content[:start+1] + "\n" + indent + string(key) + ": " + string(value) + after + content[end-1:]
	}
	props, _ := was["properties"].(map[string]any)
	var v any
	if json.Unmarshal(value, &v) != nil || props == nil || json.Unmarshal([]byte(out), &is) != nil {
		return "", ErrUnsupported
	}
	if props[name] = v; !reflect.DeepEqual(was, is) {
		return "", ErrUnsupported
	}
	return out, nil
}

// member finds the value of a key of the object that starts at from: where it starts and where it ends.
func member(content string, from int, key string) (start, end int, ok bool) {
	d := json.NewDecoder(strings.NewReader(content[from:]))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return 0, 0, false
	}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return 0, 0, false
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return 0, 0, false
		}
		if k == key {
			end := from + int(d.InputOffset())
			return end - len(v), end, true
		}
	}
	return 0, 0, false
}

// at goes down the keys and the numbers of items; the key the last value belongs to is nil for an item. n is nil
// when the last key is not there, parent is the value it would be in.
func at(root *yaml.Node, keys []any) (parent, key, n *yaml.Node, err error) {
	n = root
	for i, k := range keys {
		if n.Kind == yaml.AliasNode || n.Anchor != "" {
			return nil, nil, nil, ErrUnsupported
		}
		parent, key = n, nil
		switch k := k.(type) {
		case int:
			if n.Kind != yaml.SequenceNode || k >= len(n.Content) {
				return nil, nil, nil, ErrUnsupported
			}
			n = n.Content[k]
		case string:
			if n.Kind != yaml.MappingNode {
				return nil, nil, nil, ErrUnsupported
			}
			if key, n = child(n, k); n == nil {
				if i < len(keys)-1 {
					return nil, nil, nil, ErrUnsupported
				}
				return parent, nil, nil, nil
			}
		}
	}
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return nil, nil, nil, ErrUnsupported
	}
	return parent, key, n, nil
}

// setValue writes a value of one line at the place of the keys, a key that is not there comes last in its block.
func setValue(content string, keys []any, value any) (string, error) {
	was, root, err := decode(content)
	if err != nil {
		return "", err
	}
	parent, _, n, err := at(root, keys)
	if err != nil {
		return "", err
	}
	lines := strings.SplitAfter(content, "\n")
	name, _ := keys[len(keys)-1].(string)
	var out string
	switch {
	case n != nil:
		if s, ok := value.(string); ok && n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
			out, err = replaceScalar(lines, n, s)
		} else {
			out, err = replaceSpan(lines, n, flow(value))
		}
		if err != nil {
			return "", err
		}
	case parent.Style&yaml.FlowStyle != 0:
		if out, err = intoFlow(lines, parent, name+": "+flow(value)); err != nil {
			return "", err
		}
	default:
		if len(parent.Content) == 0 {
			return "", ErrUnsupported
		}
		out = insert(lines, last(parent), strings.Repeat(" ", parent.Content[0].Column-1)+name+": "+flow(value))
	}
	return checked(out, was, keys, func(any) any { return value })
}

// addItem puts a value into a list, once; a list that is not there is begun.
func addItem(content string, keys []any, value any) (string, error) {
	was, root, err := decode(content)
	if err != nil {
		return "", err
	}
	_, key, n, err := at(root, keys)
	if err != nil {
		return "", err
	}
	if n == nil {
		return setValue(content, keys, []any{value})
	}
	lines := strings.SplitAfter(content, "\n")
	var out string
	switch {
	case n.Kind == yaml.ScalarNode && n.Tag == "!!null" && n.Value == "" && key != nil:
		out = insert(lines, key.Line, strings.Repeat(" ", key.Column+1)+"- "+flow(value))
	case n.Kind != yaml.SequenceNode:
		return "", ErrUnsupported
	default:
		for _, it := range n.Content {
			var have any
			if it.Decode(&have) == nil && reflect.DeepEqual(have, value) {
				return content, nil
			}
		}
		if n.Style&yaml.FlowStyle != 0 {
			if out, err = intoFlow(lines, n, flow(value)); err != nil {
				return "", err
			}
		} else {
			out = insert(lines, last(n), strings.Repeat(" ", n.Column-1)+"- "+flow(value))
		}
	}
	return checked(out, was, keys, func(v any) any { l, _ := v.([]any); return append(slices.Clone(l), value) })
}

// checked returns the new content when it reads as the old one with this place alone changed.
func checked(out string, was map[string]any, keys []any, change func(any) any) (string, error) {
	is, _, err := decode(out)
	if err != nil || !apply(was, keys, change) || !reflect.DeepEqual(was, is) {
		return "", ErrUnsupported
	}
	return out, nil
}

func apply(v any, keys []any, change func(any) any) bool {
	switch k := keys[0].(type) {
	case int:
		l, ok := v.([]any)
		return ok && k < len(l) && len(keys) > 1 && apply(l[k], keys[1:], change)
	case string:
		m, ok := v.(map[string]any)
		switch {
		case !ok:
			return false
		case len(keys) > 1:
			return apply(m[k], keys[1:], change)
		case change == nil:
			delete(m, k)
		default:
			m[k] = change(m[k])
		}
	}
	return true
}

// last is the last line a value takes.
func last(n *yaml.Node) int {
	l := n.Line
	if n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		l += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	for _, c := range n.Content {
		l = max(l, last(c))
	}
	return l
}

func insert(lines []string, after int, line string) string {
	head, end := strings.Join(lines[:after], ""), "\n"
	if strings.HasSuffix(lines[0], "\r\n") {
		end = "\r\n"
	}
	if !strings.HasSuffix(head, "\n") {
		head += end
	}
	return head + line + end + strings.Join(lines[after:], "")
}

// replaceSpan writes text in the place of a value of one line.
func replaceSpan(lines []string, n *yaml.Node, text string) (string, error) {
	from, to, ok := span(lines, n)
	if !ok {
		return "", ErrUnsupported
	}
	out, l := slices.Clone(lines), lines[n.Line-1]
	out[n.Line-1] = l[:from] + text + l[to:]
	return strings.Join(out, ""), nil
}

// intoFlow puts text last into a list or a block written in one line.
func intoFlow(lines []string, n *yaml.Node, text string) (string, error) {
	from, to, ok := span(lines, n)
	if !ok || to-from < 2 {
		return "", ErrUnsupported
	}
	out, l := slices.Clone(lines), lines[n.Line-1]
	inside := strings.TrimRight(l[from+1:to-1], " ,")
	if strings.TrimSpace(inside) != "" {
		text = inside + ", " + text
	}
	out[n.Line-1] = l[:from+1] + text + l[to-1:]
	return strings.Join(out, ""), nil
}

// span is where a value of one line starts and ends in its line.
func span(lines []string, n *yaml.Node) (from, to int, ok bool) {
	l := lines[n.Line-1]
	from = offset(l, n.Column)
	if n.Kind == yaml.ScalarNode {
		to = from + len(n.Value)
		return from, to, n.Style == 0 && n.Value != "" && strings.HasPrefix(l[from:], n.Value)
	}
	if n.Style&yaml.FlowStyle == 0 {
		return 0, 0, false
	}
	depth, quote := 0, byte(0)
	for i := from; i < len(l); i++ {
		switch b := l[i]; {
		case quote != 0:
			if b == '\\' && quote == '"' {
				i++
			} else if b == quote {
				quote = 0
			}
		case b == '"' || b == '\'':
			quote = b
		case b == '[' || b == '{':
			depth++
		case b == ']' || b == '}':
			if depth--; depth == 0 {
				return from, i + 1, true
			}
		}
	}
	return 0, 0, false
}

// rank puts the keys of what is written here in the order people read them in.
func rank(key string) int {
	order := []string{"ref", "id", "title", "function", "input", "confirm"}
	if i := slices.Index(order, key); i >= 0 {
		return i
	}
	return len(order)
}

// flow writes a value in one line; a tool starts with its name.
func flow(v any) string {
	switch v := v.(type) {
	case string:
		return plain(v)
	case []any:
		s := make([]string, 0, len(v))
		for _, it := range v {
			s = append(s, flow(it))
		}
		return "[" + strings.Join(s, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int {
			if d := rank(a) - rank(b); d != 0 {
				return d
			}
			return strings.Compare(a, b)
		})
		s := make([]string, 0, len(v))
		for _, k := range keys {
			s = append(s, plain(k)+": "+flow(v[k]))
		}
		return "{" + strings.Join(s, ", ") + "}"
	}
	return fmt.Sprint(v)
}
