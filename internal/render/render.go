// Package render turns a run output into a message with the agent's response template.
//
// Templates are Go text/template files shipped in the agent package. The template gets:
//
//	.output   the validated model output (decoded JSON)
//	.input    the run input (decoded JSON)
//	.run      id, short_id, agent, version, scenario, connection, autonomy, status, error, seconds
//	.action   for a scenario with one action after it: input, result, state (done, rejected), by
//	.steps    after the changes of a run, by id: title, state, reason, input, result, answer
//	.changes  how many of them count and how many are done: total, done
//
// A template may define a block named "failed": it renders the message for a run that
// did not produce a valid answer (status failed or invalid). With an approval, the main template is
// shown with the buttons; block "done" renders the outcome after the action, block "rejected" after
// a rejection or an expired approval.
//
// {{thread}} cuts the answer into messages: the text before its first call is the main message, each
// next piece is a part posted in the thread of the main one (Parts). Everywhere else the pieces are
// joined with an empty line.
package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"text/template"
	"text/template/parse"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/quote"
)

// Template blocks.
const (
	FailedBlock   = "failed"   // a run without a valid answer
	DoneBlock     = "done"     // after an approved action ran
	RejectedBlock = "rejected" // after a rejection or an expired approval
)

// Run is the run metadata a template sees as .run.
type Run struct {
	ID         string  `json:"id"`
	ShortID    string  `json:"short_id"`
	Agent      string  `json:"agent"`
	Version    string  `json:"version"`
	Scenario   string  `json:"scenario"`
	Connection string  `json:"connection"`
	Autonomy   string  `json:"autonomy"`
	Status     string  `json:"status"`
	Error      string  `json:"error"`
	Seconds    float64 `json:"seconds"`
	// CancelledBy and CancelReason are who stopped the run and why, for the failed block of a stop.
	CancelledBy  string `json:"cancelled_by,omitempty"`
	CancelReason string `json:"cancel_reason,omitempty"`
	// Params are the scenario parameters of the run, seen as .params.
	Params map[string]any `json:"-"`
	// Steps are the changes of the run by id, Changes how many of them are done: .steps.<id> and .changes.
	Steps   map[string]any `json:"-"`
	Changes map[string]any `json:"-"`
}

// threadMark is what {{thread}} writes: no template text holds a NUL, so the cut is exact. It never
// leaves the package: every exported function but Parts joins the pieces.
const threadMark = "\x00thread\x00"

// split cuts a rendered text at the marks of {{thread}}: pieces are trimmed, blank ones dropped; an
// empty main message with parts makes the first part the main one.
func split(raw string) []string {
	var out []string
	for i, p := range strings.Split(raw, threadMark) {
		p = strings.TrimSpace(p)
		if p == "" && i > 0 {
			continue
		}
		out = append(out, p)
	}
	if len(out) > 1 && out[0] == "" {
		out = out[1:]
	}
	return out
}

// joined is the text of all pieces in one message, separated by an empty line.
func joined(raw string) string { return strings.Join(split(raw), "\n\n") }

// Parts renders the response template, or its block when block is set, as the main message and the
// parts of its thread. ok is false when the template has no such block. Without {{thread}} there is
// one piece, the text Output gives.
func Parts(text, block string, run Run, input, output, action json.RawMessage) (parts []string, ok bool, err error) {
	t, err := Parse("response", text)
	if err != nil {
		return nil, false, err
	}
	if block != "" && t.Lookup(block) == nil {
		return nil, false, nil
	}
	raw, err := execRaw(t, block, run, input, output, action)
	if err != nil {
		return nil, false, err
	}
	return split(raw), true, nil
}

// Parse compiles a template and checks it, so a broken template fails at package load.
func Parse(name, text string) (*template.Template, error) {
	return template.New(name).Funcs(funcs).Option("missingkey=zero").Parse(text)
}

// StepValue is a value a template of a change takes from the answer of a change before it: {{ .steps.<step>.answer.<field> }}.
type StepValue struct{ Step, Field string }

// StepValues are those values of a template. They are not there yet when it is drawn, so each stands alone: a condition or a
// function over one would decide by its mark.
func StepValues(text string) ([]StepValue, error) {
	t, err := Parse("render", text)
	if err != nil {
		return nil, err
	}
	var out []StepValue
	moved := 0 // how many blocks around have a dot of their own: .steps there is a field of it
	path := func(n parse.Node) ([]string, bool) {
		switch x := n.(type) {
		case *parse.FieldNode:
			return x.Ident, moved == 0 && len(x.Ident) > 0 && x.Ident[0] == "steps"
		case *parse.VariableNode:
			return x.Ident[1:], len(x.Ident) > 1 && x.Ident[0] == "$" && x.Ident[1] == "steps"
		}
		return nil, false
	}
	var walk func(n parse.Node) error
	pipe := func(p *parse.PipeNode) error {
		if p == nil {
			return nil
		}
		for _, c := range p.Cmds {
			for _, a := range c.Args {
				if err := walk(a); err != nil {
					return err
				}
			}
		}
		return nil
	}
	branch := func(b *parse.BranchNode, dot int) error {
		if err := pipe(b.Pipe); err != nil {
			return err
		}
		moved += dot
		err := walk(b.List)
		moved -= dot
		if err != nil || b.ElseList == nil {
			return err
		}
		return walk(b.ElseList)
	}
	walk = func(n parse.Node) error {
		switch x := n.(type) {
		case *parse.ListNode:
			if x == nil {
				return nil
			}
			for _, c := range x.Nodes {
				if err := walk(c); err != nil {
					return err
				}
			}
		case *parse.ActionNode:
			if len(x.Pipe.Decl) == 0 && len(x.Pipe.Cmds) == 1 && len(x.Pipe.Cmds[0].Args) == 1 {
				if at, ok := path(x.Pipe.Cmds[0].Args[0]); ok {
					if len(at) != 4 || at[2] != "answer" {
						return fmt.Errorf(".%s: a step has only .steps.<id>.answer.<field> of the steps before it", strings.Join(at, "."))
					}
					if v := (StepValue{at[1], at[3]}); !slices.Contains(out, v) {
						out = append(out, v)
					}
					return nil
				}
			}
			return pipe(x.Pipe)
		case *parse.IfNode:
			return branch(&x.BranchNode, 0)
		case *parse.RangeNode:
			return branch(&x.BranchNode, 1)
		case *parse.WithNode:
			return branch(&x.BranchNode, 1)
		case *parse.TemplateNode:
			return pipe(x.Pipe)
		case *parse.PipeNode:
			return pipe(x)
		case *parse.ChainNode:
			return walk(x.Node)
		default:
			if at, ok := path(n); ok {
				return fmt.Errorf(".%s is not known yet when the template is drawn: put it in alone, {{ .steps.<id>.answer.<field> }}, without a condition or a function", strings.Join(at, "."))
			}
		}
		return nil
	}
	for _, d := range t.Templates() {
		if d.Tree != nil {
			if err := walk(d.Root); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Output renders the answer of a successful run.
func Output(text string, run Run, input, output json.RawMessage) (string, error) {
	t, err := Parse("response", text)
	if err != nil {
		return "", err
	}
	return exec(t, "", run, input, output, nil)
}

// OutputWith renders the answer with .action set (an act scenario without approval).
func OutputWith(text string, run Run, input, output, action json.RawMessage) (string, error) {
	t, err := Parse("response", text)
	if err != nil {
		return "", err
	}
	return exec(t, "", run, input, output, action)
}

// Block renders a named block with .action. ok is false when the template has no such block.
func Block(text, block string, run Run, input, output, action json.RawMessage) (msg string, ok bool, err error) {
	t, err := Parse("response", text)
	if err != nil {
		return "", false, err
	}
	if t.Lookup(block) == nil {
		return "", false, nil
	}
	msg, err = exec(t, block, run, input, output, action)
	return msg, err == nil, err
}

// Failed renders the failure message. ok is false when the template has no "failed" block.
func Failed(text string, run Run, input json.RawMessage) (msg string, ok bool, err error) {
	t, err := Parse("response", text)
	if err != nil {
		return "", false, err
	}
	if t.Lookup(FailedBlock) == nil {
		return "", false, nil
	}
	msg, err = exec(t, FailedBlock, run, input, nil, nil)
	return msg, err == nil, err
}

func exec(t *template.Template, block string, run Run, input, output, action json.RawMessage) (string, error) {
	raw, err := execRaw(t, block, run, input, output, action)
	if err != nil {
		return "", err
	}
	return joined(raw), nil
}

// execRaw runs the template and returns its text untrimmed, with the marks of {{thread}}.
func execRaw(t *template.Template, block string, run Run, input, output, action json.RawMessage) (string, error) {
	data := map[string]any{"run": toMap(run), "input": decode(input), "output": decode(output), "action": decode(action),
		"params": run.Params, "steps": run.Steps, "changes": run.Changes}
	var buf bytes.Buffer
	var err error
	if block == "" {
		err = t.Execute(&buf, data)
	} else {
		err = t.ExecuteTemplate(&buf, block, data)
	}
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

func decode(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil
	}
	return v
}

func toMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

var funcs = template.FuncMap{
	"clip":     clip,
	"oneline":  oneline,
	"take":     take,
	"sortBy":   sortBy,
	"limitPer": limitPer,
	"byID":     byID,
	"dict":     dict,
	"list":     func(v ...any) []any { return v },
	"get":      get,
	"default": func(def, v any) any {
		if empty(v) {
			return def
		}
		return v
	},
	"join":  join,
	"where": where,
	// quote and source work in the checks of a result (Checks); elsewhere every quote is unverifiable
	"quote":   func(string, ...any) string { return quote.Unverifiable },
	"source":  source,
	"replace": func(old, repl, s string) string { return strings.ReplaceAll(s, old, repl) },
	"printf":  fmt.Sprintf,
	"short": func(s string, n int) string {
		if len(s) > n {
			return s[:n]
		}
		return s
	},
	"add":   func(a, b int) int { return a + b },
	"len":   length,
	"round": func(f float64) string { return fmt.Sprintf("%.0f", f) },
	// thread starts the next message of the answer, in the thread of the main one (Parts)
	"thread": func() string { return threadMark },
}

// oneline collapses whitespace into single spaces.
func oneline(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip shortens text to n characters on a word boundary and adds an ellipsis.
func clip(n int, v any) string {
	s := oneline(fmt.Sprint(nz(v)))
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	cut := string(r)
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, ",;:·–- ") + "…"
}

func nz(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func asList(v any) []any {
	switch l := v.(type) {
	case []any:
		return l
	case nil:
		return nil
	}
	return nil
}

// take returns the first n items of a list.
func take(n int, v any) []any {
	l := asList(v)
	if len(l) > n {
		return l[:n]
	}
	return l
}

// sortBy orders objects by a field, following the order of values given; unknown values go last.
// Stable: equal items keep their order.
func sortBy(field string, order []any, v any) []any {
	rank := map[string]int{}
	for i, o := range order {
		rank[fmt.Sprint(o)] = i
	}
	l := append([]any(nil), asList(v)...)
	pos := func(x any) int {
		if r, ok := rank[fmt.Sprint(get(x, field))]; ok {
			return r
		}
		return len(order)
	}
	sort.SliceStable(l, func(i, j int) bool { return pos(l[i]) < pos(l[j]) })
	return l
}

// limitPer keeps at most limits[value] items per value of a field; values without a limit are kept.
func limitPer(field string, limits map[string]any, v any) []any {
	seen := map[string]int{}
	var out []any
	for _, x := range asList(v) {
		k := fmt.Sprint(get(x, field))
		seen[k]++
		if lim, ok := limits[k]; ok {
			if n, ok := toInt(lim); ok && seen[k] > n {
				continue
			}
		}
		out = append(out, x)
	}
	return out
}

// byID indexes a list of objects by their "id" field.
func byID(v any) map[string]any {
	m := map[string]any{}
	for _, x := range asList(v) {
		if id := get(x, "id"); id != nil {
			m[fmt.Sprint(id)] = x
		}
	}
	return m
}

func dict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, errors.New("dict: odd number of arguments")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		m[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return m, nil
}

// get reads a key of a map, nil when absent.
func get(v any, key string) any {
	switch m := v.(type) {
	case map[string]any:
		return m[key]
	}
	return nil
}

func join(sep string, v any) string {
	var parts []string
	for _, x := range asList(v) {
		parts = append(parts, fmt.Sprint(x))
	}
	return strings.Join(parts, sep)
}

func length(v any) int {
	switch x := v.(type) {
	case []any:
		return len(x)
	case map[string]any:
		return len(x)
	case string:
		return utf8.RuneCountInString(x)
	}
	return 0
}

func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	case bool:
		return !x
	}
	return false
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		return int(n), true
	}
	return 0, false
}

// where keeps the items of a list whose field equals the value: where "severity" "critical" .output.findings.
func where(field string, value any, v any) []any {
	var out []any
	for _, it := range asList(v) {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if fmt.Sprint(m[field]) == fmt.Sprint(value) {
			out = append(out, it)
		}
	}
	return out
}

// WarningPrefix starts a line of the checks template that is a warning, not a problem.
const WarningPrefix = "warning: "

// CheckResult is what the checks template of a scenario found in a result.
type CheckResult struct {
	Problems []string
	Warnings []string
	// Quotes counts the calls of quote by their outcome; QuotesChecked is their number.
	QuotesChecked int
	Quotes        map[string]int
}

// Checks runs the checks template of a scenario over a result: every non-empty line of its output is
// a problem, a line that starts with WarningPrefix is a warning. Whole numbers of the JSON are ints
// here, so that gt and eq compare them with numbers written in the template. quote searches a text in
// sources: what the model got in the run.
func Checks(text string, run Run, input, output json.RawMessage, sources []quote.Source) (CheckResult, error) {
	var res CheckResult
	t, err := Parse("checks", text)
	if err != nil {
		return res, err
	}
	res.Quotes = map[string]int{quote.Found: 0, quote.OtherSource: 0, quote.NotFound: 0, quote.Unverifiable: 0}
	t.Funcs(template.FuncMap{"thread": func() string { return "" }, "quote": func(q string, src ...any) (string, error) {
		allowed, err := filter(src)
		if err != nil {
			return "", err
		}
		out := quote.Find(q, sources, allowed)
		res.QuotesChecked++
		res.Quotes[out]++
		return out, nil
	}})
	data := map[string]any{"run": toMap(run), "input": decodeInts(input), "output": decodeInts(output), "params": run.Params}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return res, err
	}
	for _, l := range strings.Split(buf.String(), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case strings.HasPrefix(l, WarningPrefix):
			if w := strings.TrimSpace(strings.TrimPrefix(l, WarningPrefix)); w != "" {
				res.Warnings = append(res.Warnings, w)
			}
		default:
			res.Problems = append(res.Problems, l)
		}
	}
	return res, nil
}

// source is a source of a quote: the calls of a function whose argument is one of the values.
func source(tool, arg string, values any) quote.Allow {
	a := quote.Allow{Tool: tool, Arg: arg}
	for _, v := range asList(values) {
		a.Values = append(a.Values, fmt.Sprint(v))
	}
	if s, ok := values.(string); ok {
		a.Values = []string{s}
	}
	return a
}

// filter reads the sources a quote may come from: "input", "knowledge", a function, or source.
func filter(src []any) (quote.Filter, error) {
	var f quote.Filter
	for _, s := range src {
		switch x := s.(type) {
		case quote.Allow:
			f = append(f, x)
		case string:
			switch x {
			case "input", "knowledge":
				f = append(f, quote.Allow{Kind: x})
			default:
				f = append(f, quote.Allow{Tool: x})
			}
		default:
			return nil, fmt.Errorf("quote: a source is \"input\", \"knowledge\", a function or source, got %T", s)
		}
	}
	return f, nil
}

// decodeInts decodes JSON with whole numbers as ints and the rest as float64.
func decodeInts(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return ints(v)
}

func ints(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, e := range x {
			x[k] = ints(e)
		}
	case []any:
		for i, e := range x {
			x[i] = ints(e)
		}
	}
	return v
}

// UsesThread says whether a template calls {{thread}} anywhere, its defined blocks included.
func UsesThread(text string) bool {
	t, err := Parse("t", text)
	if err != nil {
		return false
	}
	var walk func(n parse.Node) bool
	walk = func(n parse.Node) bool {
		switch x := n.(type) {
		case *parse.ListNode:
			if x == nil {
				return false
			}
			for _, c := range x.Nodes {
				if walk(c) {
					return true
				}
			}
		case *parse.ActionNode:
			return walk(x.Pipe)
		case *parse.PipeNode:
			if x == nil {
				return false
			}
			for _, c := range x.Cmds {
				if walk(c) {
					return true
				}
			}
		case *parse.IfNode:
			return walk(x.Pipe) || walk(x.List) || walk(x.ElseList)
		case *parse.RangeNode:
			return walk(x.Pipe) || walk(x.List) || walk(x.ElseList)
		case *parse.WithNode:
			return walk(x.Pipe) || walk(x.List) || walk(x.ElseList)
		case *parse.TemplateNode:
			return walk(x.Pipe)
		case *parse.CommandNode:
			for _, a := range x.Args {
				if id, ok := a.(*parse.IdentifierNode); ok && id.Ident == "thread" {
					return true
				}
				if walk(a) {
					return true
				}
			}
		}
		return false
	}
	for _, tt := range t.Templates() {
		if tt.Tree != nil && walk(tt.Tree.Root) {
			return true
		}
	}
	return false
}
