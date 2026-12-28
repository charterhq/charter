package pkg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	yaml "go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/schema"
)

// Case is one case of a scenario evaluation set: eval/cases/<id>.yml.
//
//	id: refund
//	input: {...}                     the run input, or
//	input_file: packages/refund.json a JSON file next to cases/, relative to the eval directory
//	catalog_file: catalog.md         the catalog of the installation this case sees ({builtin: catalog});
//	                                 without it, eval/catalog.md if there is one: cases do not depend on what an installation published
//	params: {queues: [l1]}           scenario parameters for this case, over the defaults or the connection
//	expected: {category: billing}    output fields that must be equal; objects match as subsets
//	checks:
//	  - every finding cites evidence from the input    a criterion for the judge model
//	  - {path: queue, equals: billing}                 code checks on the output
//	  - {path: reason, matches: "(?i)refund"}
//	  - {path: labels, contains: urgent}
//	  - {path: draft, exists: false}
//	  - {action: false}                                whether the run would perform the action
//	  - {outcome: resolved}                            the result the model named; null – none
//	  - {changed: [persona.md]}                        the files the state_ops change in the package of base_dir, no more and no fewer
//	  - {starts: [critique]}                           the scenarios over the object the output starts, no more and no fewer
//	  - {called: charter.files}                        a tool the model called; not_called – one it must not call
//	  - {offers: [critique]}                           the ones the output offers by a button, as starts
//	base_dir: packages/mail-helper   a package next to cases/ that stands in for the published version the object is a
//	                                 draft of: @files reads it, state_ops change it and the result has to load
//	links: [{url: "https://...", state: read, title: "...", version: "3", text: "..."}]    what @links reads by an
//	                                 address of the case; an address that is not here nobody gave
//	attached: {file-1: attached/rules.md}    the texts of the files the input lists in message.files and history, by id:
//	                                 the model gets them, and a put with from takes its text from them
type Case struct {
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input,omitempty"`
	InputFile string          `json:"input_file,omitempty"`
	// CatalogFile is a text next to cases/ that stands in for the catalog of the installation.
	CatalogFile string `json:"catalog_file,omitempty"`
	Catalog     string `json:"-"`
	// Trial is what the built-in @trial answers in the case (internal/trial.Result): an evaluation has no
	// object and calls no system.
	Trial json.RawMessage `json:"trial,omitempty"`
	// Connect is what the built-in @connect answers in the case, as Trial.
	Connect json.RawMessage `json:"connect,omitempty"`
	// Links are what the addresses of the conversation give through the built-in @links, with no key and no network.
	Links []run.EvalLink `json:"links,omitempty"`
	// Gathered is what the core would have read before the model (spec.gather), by the id of the source: an evaluation
	// calls no system.
	Gathered map[string]gather.Given `json:"gathered,omitempty"`
	// BaseDir is a package that stands in for the version the object of the case is a draft of; Base its files.
	BaseDir string       `json:"base_dir,omitempty"`
	Base    []draft.File `json:"-"`
	// Attached are texts next to cases/ that stand in for the files of the conversation, by id; Files their texts.
	Attached map[string]string `json:"attached,omitempty"`
	Files    map[string]string `json:"-"`
	Params   map[string]any    `json:"params,omitempty"`
	Expected map[string]any    `json:"expected,omitempty"`
	Checks   []Check           `json:"checks,omitempty"`

	File string `json:"-"` // path in the package
}

// Check is one check of a case: a criterion for the judge model, or one code assertion on the output.
type Check struct {
	Judge    string `json:"judge,omitempty"`
	Path     string `json:"path,omitempty"`
	Equals   any    `json:"equals,omitempty"`
	Matches  string `json:"matches,omitempty"`
	Contains any    `json:"contains,omitempty"`
	Exists   *bool  `json:"exists,omitempty"`
	// Actions are the ids of the steps the run would go on to, in their order, [] for none.
	Actions []string `json:"actions,omitempty"`
	Outcome *string  `json:"outcome,omitempty"`
	// Changed are the paths the case changes in the package of base_dir.
	Changed []string `json:"changed,omitempty"`
	// Called is a tool the model called in the case, by its package name (charter.request_connection).
	Called string `json:"called,omitempty"`
	// NotCalled is a tool the model must not call in the case.
	NotCalled string `json:"not_called,omitempty"`
	// Starts are the scenarios over the object the answer starts (spec.starts), [] for none.
	Starts []string `json:"starts,omitempty"`
	// Offers are the ones it offers, [] for none.
	Offers []string `json:"offers,omitempty"`

	hasEquals, hasActions, hasOutcome, hasChanged, hasStarts, hasOffers bool
}

// UnmarshalJSON reads a plain string as a judge criterion.
func (c *Check) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*c = Check{Judge: s}
		return nil
	}
	type plain Check
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	*c = Check(p)
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(b, &keys)
	_, c.hasEquals = keys["equals"]
	_, c.hasOutcome = keys["outcome"]
	_, c.hasActions = keys["actions"]
	_, c.hasChanged = keys["changed"]
	_, c.hasStarts = keys["starts"]
	_, c.hasOffers = keys["offers"]
	return nil
}

// MarshalJSON writes a judge criterion back as a plain string.
func (c Check) MarshalJSON() ([]byte, error) {
	if c.Judge != "" {
		return json.Marshal(c.Judge)
	}
	type plain Check
	return json.Marshal(plain(c))
}

// String is a short label of the check for reports.
func (c Check) String() string {
	switch {
	case c.Judge != "":
		return c.Judge
	case c.hasActions:
		return fmt.Sprintf("actions %v", c.Actions)
	case c.hasOutcome:
		return "outcome " + describeOutcome(c.Outcome)
	case c.Called != "":
		return "called " + c.Called
	case c.NotCalled != "":
		return "not called " + c.NotCalled
	case c.hasChanged:
		return fmt.Sprintf("changed %v", c.Changed)
	case c.hasStarts:
		return fmt.Sprintf("starts %v", c.Starts)
	case c.hasOffers:
		return fmt.Sprintf("offers %v", c.Offers)
	case c.hasEquals:
		return fmt.Sprintf("%s equals %s", c.Path, compact(c.Equals))
	case c.Matches != "":
		return fmt.Sprintf("%s matches %s", c.Path, c.Matches)
	case c.Contains != nil:
		return fmt.Sprintf("%s contains %s", c.Path, compact(c.Contains))
	case c.Exists != nil:
		return fmt.Sprintf("%s exists %v", c.Path, *c.Exists)
	}
	return "?"
}

func (c Check) validate() error {
	n := 0
	for _, set := range []bool{c.Judge != "", c.hasEquals, c.Matches != "", c.Contains != nil, c.Exists != nil, c.hasActions, c.hasOutcome, c.hasChanged, c.hasStarts, c.hasOffers, c.Called != "", c.NotCalled != ""} {
		if set {
			n++
		}
	}
	switch {
	case n != 1:
		return fmt.Errorf("a check is a judge criterion or exactly one of equals, matches, contains, exists, actions, outcome, changed, starts, offers, called, not_called")
	case c.Judge == "" && !c.hasActions && !c.hasOutcome && !c.hasChanged && !c.hasStarts && !c.hasOffers && c.Called == "" && c.NotCalled == "" && c.Path == "":
		return fmt.Errorf("check %s needs a path", c)
	case (c.hasActions || c.hasOutcome || c.hasChanged || c.hasStarts || c.hasOffers || c.Called != "" || c.NotCalled != "") && c.Path != "":
		return fmt.Errorf("check %s takes no path", c)
	case c.Matches != "":
		if _, err := regexp.Compile(c.Matches); err != nil {
			return fmt.Errorf("matches: %v", err)
		}
	}
	return nil
}

// loadCases reads the cases of a scenario and checks each input against the input schema.
func loadCases(fsys fs.FS, evalDir string, inputSchema json.RawMessage, params map[string]json.RawMessage, sources []gather.Source, ps *Problems) []Case {
	files, _ := fs.Glob(fsys, path.Join(evalDir, "cases", "*.yml"))
	var out []Case
	seen := map[string]bool{}
	for _, file := range files {
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			ps.add(file, "cannot read: %v", err)
			continue
		}
		var raw any
		if err := yaml.Unmarshal(b, &raw); err != nil {
			ps.add(file, "not valid YAML: %v", err)
			continue
		}
		j, err := json.Marshal(raw)
		if err != nil {
			ps.add(file, "cannot convert to JSON: %v", err)
			continue
		}
		var c Case
		dec := json.NewDecoder(bytes.NewReader(j))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			ps.add(file, "case: %v", err)
			continue
		}
		c.File = file
		if c.ID == "" {
			ps.add(file, "case has no id")
		} else if seen[c.ID] {
			ps.add(file, "duplicate case id %q", c.ID)
		}
		seen[c.ID] = true
		switch {
		case len(c.Input) > 0 && c.InputFile != "":
			ps.add(file, "case has both input and input_file")
		case c.InputFile != "":
			f := path.Join(evalDir, c.InputFile)
			b, err := fs.ReadFile(fsys, f)
			if err != nil {
				ps.add(file, "input_file %s is missing", c.InputFile)
				continue
			}
			if !json.Valid(b) {
				ps.add(f, "not valid JSON")
				continue
			}
			c.Input = json.RawMessage(b)
		case len(c.Input) == 0:
			ps.add(file, "case has no input")
		}
		if len(c.Trial) > 0 && (!json.Valid(c.Trial) || c.Trial[0] != '{') {
			ps.add(file, "trial is the answer of @trial: an object")
		}
		if len(c.Connect) > 0 && (!json.Valid(c.Connect) || c.Connect[0] != '{') {
			ps.add(file, "connect is the answer of @connect: an object")
		}
		for i, l := range c.Links {
			if l.URL == "" || !slices.Contains(run.LinkStates, l.State) {
				ps.add(file, "links[%d]: an address and its state (%s)", i, strings.Join(run.LinkStates, ", "))
			} else if read := l.State == run.LinkRead || l.State == run.LinkPartial; read != (l.Text != "") {
				ps.add(file, "links[%d]: text goes with state read or partial", i)
			} else if list := l.State == run.LinkList; list != (len(l.Items) > 0) || list != strings.Contains(l.ItemURL, "{item}") {
				ps.add(file, "links[%d]: items and item_url with {item} go with state list", i)
			}
		}
		checkGathered(file, sources, c.Gathered, ps)
		if c.BaseDir != "" {
			if c.Base, err = baseFiles(fsys, path.Join(evalDir, c.BaseDir)); err != nil {
				ps.add(file, "base_dir %s: %v", c.BaseDir, err)
				continue
			}
		}
		for _, id := range slices.Sorted(maps.Keys(c.Attached)) {
			b, err := fs.ReadFile(fsys, path.Join(evalDir, c.Attached[id]))
			if err != nil {
				ps.add(file, "attached.%s: %s is missing", id, c.Attached[id])
				continue
			}
			if c.Files == nil {
				c.Files = map[string]string{}
			}
			c.Files[id] = string(b)
		}
		if c.CatalogFile != "" {
			b, err := fs.ReadFile(fsys, path.Join(evalDir, c.CatalogFile))
			if err != nil {
				ps.add(file, "catalog_file %s is missing", c.CatalogFile)
				continue
			}
			c.Catalog = string(b)
		}
		if len(c.Input) > 0 && len(inputSchema) > 0 {
			for _, p := range schema.Check(inputSchema, run.SchemaInput(inputSchema, c.Input)) {
				ps.add(file, "input does not match input_schema: %s", p)
			}
		}
		for _, pn := range sortedKeys(c.Params) {
			raw, ok := params[pn]
			if !ok {
				ps.add(file, "params.%s is not a parameter of the scenario", pn)
				continue
			}
			b, _ := json.Marshal(c.Params[pn])
			for _, msg := range schema.Check(raw, b) {
				ps.add(file, "params.%s does not match its schema: %s", pn, msg)
			}
		}
		for i, ch := range c.Checks {
			if err := ch.validate(); err != nil {
				ps.add(file, "checks[%d]: %v", i, err)
			} else if ch.hasChanged && c.BaseDir == "" {
				ps.add(file, "checks[%d]: changed needs the package of base_dir", i)
			}
		}
		out = append(out, c)
	}
	if b, err := fs.ReadFile(fsys, path.Join(evalDir, "catalog.md")); err == nil {
		for i := range out {
			if out[i].CatalogFile == "" {
				out[i].Catalog = string(b)
			}
		}
	}
	return out
}

// baseFiles are the files of a package that loads, for base_dir.
func baseFiles(fsys fs.FS, dir string) ([]draft.File, error) {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		return nil, err
	}
	files, err := SourceFiles(sub)
	if err != nil {
		return nil, err
	}
	out := make([]draft.File, 0, len(files))
	for _, f := range files {
		out = append(out, draft.File{Path: f.Path, Content: string(f.Content), Base: true})
	}
	// as a live draft has it: in the form of this core
	out, whole := draft.Upgrade(out), fstest.MapFS{}
	for _, f := range out {
		whole[f.Path] = &fstest.MapFile{Data: []byte(f.Content), Mode: 0o644}
	}
	if _, problems := Load(whole); problems != nil {
		return nil, problems
	}
	return out, nil
}

// CheckResult is the outcome of one check.
type CheckResult struct {
	Check  string `json:"check"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

// AssertOutcome checks a case whose run ends before the model: it has a result and no answer. A case that checks
// anything else and not the result would pass with nothing checked.
func (c Case) AssertOutcome(outcome *string) []CheckResult {
	only := Case{}
	for _, ch := range c.Checks {
		if ch.hasOutcome {
			only.Checks = append(only.Checks, ch)
		}
	}
	if len(only.Checks) == 0 && len(c.Checks)+len(c.Expected) > 0 {
		return []CheckResult{{Check: "outcome", Detail: "nothing was gathered, so the run ends with " + describeOutcome(outcome) + " and no answer: check the outcome"}}
	}
	return only.Assert(nil, nil, outcome)
}

// Assert runs the code checks and the expected fields of the case on an output.
// actions are the ids of the steps the run would go on to, outcome is the result the model
// named (nil for none). Judge criteria are left to the caller.
func (c Case) Assert(output json.RawMessage, actions []string, outcome *string) []CheckResult {
	var out any
	_ = json.Unmarshal(output, &out)
	var res []CheckResult
	for _, k := range sortedKeys(c.Expected) {
		got, ok := lookup(out, k)
		r := CheckResult{Check: fmt.Sprintf("expected %s = %s", k, compact(c.Expected[k]))}
		r.Pass = ok && subset(normalize(c.Expected[k]), got)
		if !r.Pass {
			r.Detail = "got " + describe(got, ok)
		}
		res = append(res, r)
	}
	for _, ch := range c.Checks {
		if ch.Judge != "" || ch.hasChanged || ch.hasStarts || ch.hasOffers || ch.Called != "" || ch.NotCalled != "" {
			continue
		}
		r := CheckResult{Check: ch.String()}
		got, ok := lookup(out, ch.Path)
		switch {
		case ch.hasActions:
			r.Pass = slices.Equal(actions, ch.Actions)
			r.Detail = fmt.Sprintf("would go on to %v", actions)
		case ch.hasOutcome:
			r.Pass = describeOutcome(ch.Outcome) == describeOutcome(outcome)
			r.Detail = "the model named " + describeOutcome(outcome)
		case ch.hasEquals:
			r.Pass = ok && reflect.DeepEqual(normalize(ch.Equals), got)
		case ch.Matches != "":
			s, isStr := got.(string)
			if !isStr {
				b, _ := json.Marshal(got) // the whole value: compact clips it for people to read
				s = string(b)
			}
			r.Pass = ok && regexp.MustCompile(ch.Matches).MatchString(s)
		case ch.Contains != nil:
			r.Pass = ok && contains(got, normalize(ch.Contains))
		case ch.Exists != nil:
			r.Pass = ok == *ch.Exists
		}
		if !r.Pass && r.Detail == "" {
			r.Detail = "got " + describe(got, ok)
		}
		res = append(res, r)
	}
	return res
}

// AssertChanged runs the checks of what the output changes in the package of base_dir.
func (c Case) AssertChanged(changed []string) []CheckResult {
	var res []CheckResult
	for _, ch := range c.Checks {
		if !ch.hasChanged {
			continue
		}
		want, got := slices.Sorted(slices.Values(ch.Changed)), slices.Sorted(slices.Values(changed))
		r := CheckResult{Check: ch.String(), Pass: slices.Equal(want, got)}
		if !r.Pass {
			r.Detail = fmt.Sprintf("changed %v", got)
		}
		res = append(res, r)
	}
	return res
}

// AssertStarts runs the checks of what the output starts over the object and what it offers.
func (c Case) AssertStarts(starts, offers []string) []CheckResult {
	var res []CheckResult
	for _, ch := range c.Checks {
		want, got, word := ch.Starts, starts, "starts"
		switch {
		case ch.hasOffers:
			want, got, word = ch.Offers, offers, "offers"
		case !ch.hasStarts:
			continue
		}
		want, got = slices.Sorted(slices.Values(want)), slices.Sorted(slices.Values(got))
		r := CheckResult{Check: ch.String(), Pass: slices.Equal(want, got)}
		if !r.Pass {
			r.Detail = fmt.Sprintf("%s %v", word, got)
		}
		res = append(res, r)
	}
	return res
}

// AssertCalled runs the checks of the tools the model called and of the ones it must not call.
func (c Case) AssertCalled(called []string) []CheckResult {
	var res []CheckResult
	for _, ch := range c.Checks {
		r := CheckResult{Check: ch.String()}
		switch {
		case ch.Called != "":
			r.Pass = slices.Contains(called, ch.Called)
		case ch.NotCalled != "":
			r.Pass = !slices.Contains(called, ch.NotCalled)
		default:
			continue
		}
		if !r.Pass {
			r.Detail = fmt.Sprintf("called %v", called)
		}
		res = append(res, r)
	}
	return res
}

// JudgeCriteria are the checks left to the judge model.
func (c Case) JudgeCriteria() []string {
	var out []string
	for _, ch := range c.Checks {
		if ch.Judge != "" {
			out = append(out, ch.Judge)
		}
	}
	return out
}

// lookup walks a dot path; numeric segments index arrays. An empty path is the whole value.
func lookup(v any, p string) (any, bool) {
	if p == "" {
		return v, true
	}
	for _, seg := range strings.Split(p, ".") {
		switch x := v.(type) {
		case map[string]any:
			n, ok := x[seg]
			if !ok {
				return nil, false
			}
			v = n
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// subset: objects match when every expected key matches, other values must be equal.
func subset(want, got any) bool {
	wm, ok := want.(map[string]any)
	if !ok {
		return reflect.DeepEqual(want, got)
	}
	gm, ok := got.(map[string]any)
	if !ok {
		return false
	}
	for k, w := range wm {
		g, ok := gm[k]
		if !ok || !subset(w, g) {
			return false
		}
	}
	return true
}

func contains(got, want any) bool {
	switch g := got.(type) {
	case string:
		w, ok := want.(string)
		return ok && strings.Contains(g, w)
	case []any:
		for _, e := range g {
			if subset(want, e) {
				return true
			}
		}
	}
	return false
}

// normalize turns a YAML-decoded value into the shape json.Unmarshal gives (float64 numbers).
func normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func compact(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

func describe(v any, ok bool) string {
	if !ok {
		return "nothing"
	}
	return compact(v)
}

// describeOutcome is a result the model named, null for none.
func describeOutcome(o *string) string {
	if o == nil {
		return "null"
	}
	return *o
}
