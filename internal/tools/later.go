package tools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/schema"
)

// checkLater checks the arguments of a change without the values that are still to come, and says of each whether it may
// come at all. problems are of the arguments, refused is why a value may not. from is "step.field" of the target.
func (g *Guard) checkLater(ctx context.Context, snap *integration.Snapshot, s driver.ToolScope, sys *integration.System, fn string, input, args json.RawMessage) (known json.RawMessage, problems []string, refused, from string) {
	if len(s.Later) == 0 {
		return args, schema.Check(input, args), "", ""
	}
	for _, v := range s.Later {
		ref, source := integration.SplitTool(v.Function)
		src := snap.SystemOf(keyOf(ctx, s), ref)
		if src == nil {
			return nil, nil, "the step " + v.Step + " does not go by a connection of the owner: its answer has no values to take", ""
		}
		if refused = integration.CheckLater(sys, fn, v.Arg, v.Whole, src, source, v.Field); refused != "" {
			return nil, nil, refused, ""
		}
		for _, t := range sys.Functions[fn].Target {
			if t == v.Arg {
				from = v.Step + "." + v.Field
			}
		}
	}
	var a, in map[string]json.RawMessage
	if json.Unmarshal(args, &a) != nil || a == nil {
		return args, schema.Check(input, args), "", from
	}
	later := func(name string) bool {
		for _, v := range s.Later {
			if v.Arg == name {
				return true
			}
		}
		return false
	}
	for name := range a {
		if later(name) {
			delete(a, name)
		}
	}
	known, _ = json.Marshal(a)
	if json.Unmarshal(input, &in) == nil && in["required"] != nil {
		var required, left []string
		_ = json.Unmarshal(in["required"], &required)
		for _, name := range required {
			if !later(name) {
				left = append(left, name)
			}
		}
		if delete(in, "required"); left != nil {
			in["required"], _ = json.Marshal(left)
		}
		input, _ = json.Marshal(in)
	}
	return known, schema.Check(input, known), "", from
}

// Known is a value that has come: where it goes and the whole answer it is in.
type Known struct {
	driver.LaterValue
	Answer json.RawMessage
}

// Fill puts the values that have come into the arguments of a change. lost is the first there is no fit value for: the
// change does not go then, for an empty or a broken one is worse than none.
func (g *Guard) Fill(ctx context.Context, s driver.ToolScope, tool string, args json.RawMessage, values []Known) (filled json.RawMessage, lost *driver.LaterValue, err error) {
	snap := g.snapshotOf(s)
	k := keyOf(ctx, s)
	ref, fn := integration.SplitTool(tool)
	sys := snap.SystemOf(k, ref)
	var a map[string]json.RawMessage
	if json.Unmarshal(args, &a) != nil || a == nil || sys == nil {
		return nil, &values[0].LaterValue, nil
	}
	var defs map[string]driver.ToolDef
	if c := snap.SystemConnectionOf(k, s.TrialObject, ref); c != nil {
		if defs, err = g.schemas(ctx, snap, c); err != nil {
			return nil, nil, err
		}
	}
	for _, v := range values {
		from, source := integration.SplitTool(v.Function)
		src := snap.SystemOf(k, from)
		if src == nil || integration.CheckLater(sys, fn, v.Arg, v.Whole, src, source, v.Field) != "" {
			return nil, &v.LaterValue, nil
		}
		value, text := src.Functions[source].LaterValue(v.Answer, v.Field)
		if text == "" {
			return nil, &v.LaterValue, nil
		}
		for _, t := range sys.Functions[fn].Target {
			if t == v.Arg && !integration.NamesThing(text) {
				return nil, &v.LaterValue, nil
			}
		}
		if v.Whole {
			a[v.Arg] = typed(defs[fn].InputSchema, v.Arg, value, text)
			continue
		}
		var in string
		if json.Unmarshal(a[v.Arg], &in) != nil || !strings.Contains(in, v.Mark) {
			return nil, &v.LaterValue, nil
		}
		// an argument may be a document in a text of its own: a quote in the value would write into it
		if t := strings.TrimSpace(in); t != "" && (t[0] == '{' || t[0] == '[') && json.Valid([]byte(t)) && strings.ContainsAny(text, `"\`) {
			return nil, &v.LaterValue, nil
		}
		a[v.Arg], _ = json.Marshal(strings.ReplaceAll(in, v.Mark, text))
	}
	filled, err = json.Marshal(a)
	return filled, nil, err
}

// typed is a value as the schema of the function wants its argument: one system writes an id as a number and takes it as text.
func typed(input json.RawMessage, arg string, value any, text string) json.RawMessage {
	var sc struct {
		Properties map[string]struct {
			Type  json.RawMessage `json:"type"`
			AnyOf []struct {
				Type string `json:"type"`
			} `json:"anyOf"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(input, &sc)
	p := sc.Properties[arg]
	types := string(p.Type)
	for _, t := range p.AnyOf {
		types += ` "` + t.Type + `"`
	}
	_, number := value.(float64)
	str, num := strings.Contains(types, `"string"`), strings.Contains(types, `"integer"`) || strings.Contains(types, `"number"`)
	switch {
	case number && str && !num:
		number = false
	case !number && num && !str:
		n, err := strconv.ParseInt(text, 10, 64)
		number = err == nil && strconv.FormatInt(n, 10) == text
	}
	if number {
		return json.RawMessage(text)
	}
	b, _ := json.Marshal(text)
	return b
}

// AnswerValues are the plain values of the answer of a change, by the names a template takes them by.
func (g *Guard) AnswerValues(ctx context.Context, s driver.ToolScope, tool string, answer json.RawMessage) map[string]any {
	ref, fn := integration.SplitTool(tool)
	sys := g.snapshotOf(s).SystemOf(keyOf(ctx, s), ref)
	if sys == nil {
		return nil
	}
	out := map[string]any{}
	for name := range sys.Functions[fn].Answer {
		if _, text := sys.Functions[fn].LaterValue(answer, name); text != "" {
			out[name] = text
		}
	}
	return out
}
