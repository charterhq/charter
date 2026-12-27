// Package object holds the rules of a business object state (spec.memory: object): the fields of
// its schema, the two checks of the schema, the operations a model may apply and the schema
// evolution allowed between package versions. The package knows no database and no agent.
//
// The state schema is a JSON Schema of an object. Its top-level properties are the fields people
// see: title is the label, description is the question an empty field asks, required and minItems
// say when the state is complete. Three extensions:
//
//	x-charter-readonly: model    the model may not change the field
//	x-charter-collection: true   an array of objects with an id, changed one item at a time
//	x-charter-node: <place>      where the field sits when a window draws the state as a flow:
//	                             input, subject, limits, output, check, note or none (see Nodes)
//	x-charter-short: <label>     the label of the field where its title does not fit
//	x-charter-check: package     a collection of {path, content} that must load as an agent package
//	x-charter-check: systems     a collection of {path, content} whose files systems/<name>.yml must each read as
//	                             a system a package describes
//	x-charter-files: changes     a collection of {path, content, deleted}: the files a draft changes over
//	                             the version it was opened from; read whole by the core, edited by place
//	x-charter-clone: skip        a new object made from this one does not take the field;
//	x-charter-clone: {set: <v>}  it takes <v> instead
package object

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/schema"
)

// Field is a top-level property of the state schema.
type Field struct {
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Question string `json:"question,omitempty"`
	Type     string `json:"type,omitempty"`
	Required bool   `json:"required,omitempty"`
	// Collection: an array of objects with an id; items are changed one at a time.
	Collection bool `json:"collection,omitempty"`
	MinItems   int  `json:"min_items,omitempty"`
	// ReadonlyModel: the model may not change the field.
	ReadonlyModel bool `json:"readonly_model,omitempty"`
	// Node: where a window drawing the state as a flow places the field; empty – in a plain list.
	Node string `json:"node,omitempty"`
	// Short is the label of the field where its title does not fit, a node of a flow say.
	Short string `json:"short,omitempty"`
	// Check names a check of the value beyond the schema: "package" – the files load as an agent package.
	Check string `json:"check,omitempty"`
	// Files: a collection of the files a draft changes over its base; an item is named by its path.
	Files bool `json:"files,omitempty"`
	// Clone says what a new object made from this one takes: "skip" – nothing, "set" – CloneSet; empty – the value.
	Clone    string          `json:"clone,omitempty"`
	CloneSet json.RawMessage `json:"clone_set,omitempty"`
}

// Nodes are the places a field may take in a flow: what comes in, the subject of the object in the
// middle with its limits over it, what goes out, the check below, and a note beside. The core only
// passes them to windows; nothing in the core acts on them.
// A field with "none" is not drawn in the flow at all: a view of the object leads to it.
// CheckPackage is the check of a collection of {path, content} that must load as an agent package.
const CheckPackage = "package"

// CheckSystems is the check of files a package will get: each systems/<name>.yml has to read as a system.
const CheckSystems = "systems"

var Nodes = map[string]bool{"input": true, "subject": true, "limits": true, "output": true, "check": true, "note": true, "none": true}

type propDoc struct {
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Type        any             `json:"type"`
	MinItems    int             `json:"minItems"`
	Readonly    string          `json:"x-charter-readonly"`
	Collection  bool            `json:"x-charter-collection"`
	Node        string          `json:"x-charter-node"`
	Short       string          `json:"x-charter-short"`
	Check       string          `json:"x-charter-check"`
	Files       string          `json:"x-charter-files"`
	Clone       json.RawMessage `json:"x-charter-clone"`
	Items       json.RawMessage `json:"items"`
}

// Fields lists the top-level properties of the schema in the order they are written.
func Fields(schemaJSON json.RawMessage) ([]Field, error) {
	var doc struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	if err := json.Unmarshal(schemaJSON, &doc); err != nil {
		return nil, fmt.Errorf("state schema: %w", err)
	}
	names, err := orderedKeys(doc.Properties)
	if err != nil {
		return nil, fmt.Errorf("state schema properties: %w", err)
	}
	var props map[string]propDoc
	if len(doc.Properties) > 0 {
		if err := json.Unmarshal(doc.Properties, &props); err != nil {
			return nil, fmt.Errorf("state schema properties: %w", err)
		}
	}
	required := map[string]bool{}
	for _, r := range doc.Required {
		required[r] = true
	}
	out := make([]Field, 0, len(names))
	for _, n := range names {
		p := props[n]
		t, _ := p.Type.(string)
		out = append(out, Field{Name: n, Title: p.Title, Question: p.Description, Type: t, Required: required[n],
			Collection: p.Collection, MinItems: p.MinItems, ReadonlyModel: p.Readonly == "model", Node: p.Node, Short: p.Short, Check: p.Check, Files: p.Files != ""})
		out[len(out)-1].Clone, out[len(out)-1].CloneSet, _ = parseClone(p.Clone)
	}
	return out, nil
}

// orderedKeys returns the keys of a JSON object in document order.
func orderedKeys(obj json.RawMessage) ([]string, error) {
	if len(bytes.TrimSpace(obj)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(obj))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		keys = append(keys, t.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// CheckSchema reports what makes a JSON Schema unfit as a state schema.
func CheckSchema(schemaJSON json.RawMessage) []string {
	if _, err := schema.Compile(schemaJSON); err != nil {
		return []string{"not a valid JSON Schema: " + err.Error()}
	}
	var doc struct {
		Type     string   `json:"type"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schemaJSON, &doc); err != nil {
		return []string{err.Error()}
	}
	var ps []string
	if doc.Type != "object" {
		ps = append(ps, "the state schema must be of type object")
	}
	fields, err := Fields(schemaJSON)
	if err != nil {
		return append(ps, err.Error())
	}
	if len(fields) == 0 {
		ps = append(ps, "the state schema has no properties")
	}
	known := map[string]bool{}
	for _, f := range fields {
		known[f.Name] = true
	}
	for _, r := range doc.Required {
		if !known[r] {
			ps = append(ps, fmt.Sprintf("required field %q is not a property", r))
		}
	}
	var props map[string]propDoc
	_ = json.Unmarshal(mustProps(schemaJSON), &props)
	single := map[string]bool{}
	for _, f := range fields {
		p := props[f.Name]
		if p.Readonly != "" && p.Readonly != "model" {
			ps = append(ps, fmt.Sprintf("field %s: x-charter-readonly must be model", f.Name))
		}
		if p.Node != "" && !Nodes[p.Node] {
			ps = append(ps, fmt.Sprintf("field %s: x-charter-node must be one of input, subject, limits, output, check, note, none", f.Name))
		}
		if p.Check != "" && (p.Check != CheckPackage && p.Check != CheckSystems || !f.Collection) {
			ps = append(ps, fmt.Sprintf("field %s: x-charter-check must be package or systems, on a collection", f.Name))
		}
		if p.Files != "" && (p.Files != "changes" || !f.Collection) {
			ps = append(ps, fmt.Sprintf("field %s: x-charter-files must be changes, on a collection", f.Name))
		}
		if _, _, err := parseClone(p.Clone); err != nil {
			ps = append(ps, fmt.Sprintf("field %s: %v", f.Name, err))
		}
		if p.Node == "subject" || p.Node == "limits" {
			if single[p.Node] {
				ps = append(ps, fmt.Sprintf("field %s: only one field may be x-charter-node %s", f.Name, p.Node))
			}
			single[p.Node] = true
		}
		if !f.Collection {
			continue
		}
		var items struct {
			Type       string                     `json:"type"`
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		_ = json.Unmarshal(p.Items, &items)
		if f.Type != "array" || items.Type != "object" {
			ps = append(ps, fmt.Sprintf("field %s: a collection is an array of objects", f.Name))
			continue
		}
		if _, ok := items.Properties["id"]; !ok {
			ps = append(ps, fmt.Sprintf("field %s: collection items need an id property", f.Name))
		}
		if p.Files != "" {
			for _, name := range []string{"path", "content", "deleted"} {
				if _, ok := items.Properties[name]; !ok {
					ps = append(ps, fmt.Sprintf("field %s: items of x-charter-files need a property %s", f.Name, name))
				}
			}
		}
	}
	return ps
}

func mustProps(schemaJSON json.RawMessage) json.RawMessage {
	var doc struct {
		Properties json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(schemaJSON, &doc)
	return doc.Properties
}

// completeness keywords: the form check leaves them out, the completeness check reads them.
var completeness = map[string]bool{"required": true, "minItems": true, "minLength": true, "minProperties": true}

// Form returns the schema without completeness keywords: a partial state passes it, a state of the
// wrong shape does not.
func Form(schemaJSON json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(schemaJSON, &v); err != nil {
		return nil, err
	}
	return json.Marshal(stripCompleteness(v, ""))
}

func stripCompleteness(v any, parent string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			// under properties keys are field names, not keywords
			if parent != "properties" && completeness[k] {
				continue
			}
			out[k] = stripCompleteness(val, k)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = stripCompleteness(val, "")
		}
		return out
	}
	return v
}

// CheckForm validates the shape of a state; nil means it fits.
func CheckForm(schemaJSON, state json.RawMessage) []string {
	form, err := Form(schemaJSON)
	if err != nil {
		return []string{"state schema: " + err.Error()}
	}
	return schema.Check(form, state)
}

// Missing lists the fields that keep the state from being complete, in schema order: a required
// field that is empty, a collection shorter than its minItems.
func Missing(fields []Field, state map[string]any) []string {
	out := []string{}
	for _, f := range fields {
		v, ok := state[f.Name]
		switch {
		case f.MinItems > 0:
			items, _ := v.([]any)
			if len(nonEmpty(items)) < f.MinItems {
				out = append(out, f.Name)
			}
		case f.Required && (!ok || Empty(v)):
			out = append(out, f.Name)
		}
	}
	return out
}

func nonEmpty(items []any) []any {
	var out []any
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			rest := make(map[string]any, len(m))
			for k, v := range m {
				if k != "id" {
					rest[k] = v
				}
			}
			if Empty(rest) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// Empty says whether a value carries nothing: null, a blank string, an empty list, an object whose
// values are all empty.
func Empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		for _, val := range t {
			if !Empty(val) {
				return false
			}
		}
		return true
	}
	return false
}

// Op is one change of the state the model asks for.
type Op struct {
	Op    string          `json:"op"` // set, clear, put, remove, edit
	Field string          `json:"field"`
	ID    string          `json:"id,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
	// Old and New are of edit: the one place of the file ID names, and what takes it.
	Old string `json:"old,omitempty"`
	New string `json:"new,omitempty"`
	// From is of a put of a file of a draft: the file of the conversation its text comes from. The caller of
	// Apply puts the text into Value.
	From *From `json:"from,omitempty"`
}

// From names a text to copy: a file of the conversation, whole or from its line First to its line Last.
type From struct {
	File  string `json:"file"`
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
}

// Path is where an operation lands: the field, or the item of a collection.
func (o Op) Path() string {
	if o.ID != "" {
		return o.Field + "/" + o.ID
	}
	return o.Field
}

// Result is a state after operations.
type Result struct {
	State map[string]any
	// Changed are the paths the operations changed, Skipped the paths left alone because people
	// changed them after the model read the state.
	Changed, Skipped []string
}

// Apply applies the model's operations to a copy of the state. A problem means the output is
// invalid: the model asked for something the schema does not allow. held says whether a path was
// changed by people after the model read the state; such operations are skipped, people win. An edit is
// made in the text as it is now, so it is never skipped: it lands or it is a problem. base gives the text
// of a file of the version a draft was opened from, for an edit of a file not changed yet; nil – no base.
func Apply(fields []Field, state map[string]any, ops []Op, held func(path string) bool, base func(path string) (string, bool)) (Result, []string) {
	byName := map[string]Field{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	res := Result{State: clone(state)}
	var problems []string
	seen := map[string]bool{}
	for i, op := range ops {
		f, ok := byName[op.Field]
		where := fmt.Sprintf("state_ops[%d]", i)
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s: %q is not a field of the state", where, op.Field))
			continue
		case f.ReadonlyModel:
			problems = append(problems, fmt.Sprintf("%s: field %s is not changed by the model", where, op.Field))
			continue
		}
		if op.From != nil {
			problems = append(problems, fmt.Sprintf("%s: from is not for this operation", where))
			continue
		}
		var value any
		if op.Op == "set" || op.Op == "put" {
			if len(op.Value) == 0 {
				problems = append(problems, fmt.Sprintf("%s: %s needs a value", where, op.Op))
				continue
			}
			if err := decode(op.Value, &value); err != nil {
				problems = append(problems, fmt.Sprintf("%s: value: %v", where, err))
				continue
			}
		}
		switch op.Op {
		case "set":
			if f.Collection {
				problems = append(problems, fmt.Sprintf("%s: %s is a collection, change it with put and remove", where, op.Field))
				continue
			}
			if value == nil {
				problems = append(problems, fmt.Sprintf("%s: null does not clear a field, use clear", where))
				continue
			}
		case "clear":
		case "put", "remove":
			if !f.Collection {
				problems = append(problems, fmt.Sprintf("%s: %s is not a collection, use set and clear", where, op.Field))
				continue
			}
			if op.ID == "" {
				problems = append(problems, fmt.Sprintf("%s: %s needs the item id", where, op.Op))
				continue
			}
			if m, ok := value.(map[string]any); op.Op == "put" && !ok {
				problems = append(problems, fmt.Sprintf("%s: a collection item is an object", where))
				continue
			} else if ok {
				m["id"] = op.ID
			}
		case "edit":
			if !f.Files {
				problems = append(problems, fmt.Sprintf("%s: edit is for the files of a draft, %s is not one", where, op.Field))
				continue
			}
			item, err := editFile(res.State[op.Field], op, base)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %s: %v", where, op.ID, err))
				continue
			}
			value, op.ID = item, fmt.Sprint(item["id"])
		default:
			problems = append(problems, fmt.Sprintf("%s: unknown op %q (set, clear, put, remove, edit)", where, op.Op))
			continue
		}
		path := op.Path()
		if op.Op != "edit" && held != nil && (held(path) || op.ID != "" && held(op.Field)) {
			res.Skipped = append(res.Skipped, path)
			continue
		}
		switch op.Op {
		case "set":
			res.State[op.Field] = value
		case "clear":
			delete(res.State, op.Field)
		case "put", "edit":
			res.State[op.Field] = putItem(res.State[op.Field], op.ID, value)
		case "remove":
			res.State[op.Field] = removeItem(res.State[op.Field], op.ID)
		}
		if !seen[path] {
			seen[path] = true
			res.Changed = append(res.Changed, path)
		}
	}
	return res, problems
}

// editFile is the item of a changed file after an edit: of the change the draft has already, else of the
// file of the base.
func editFile(list any, op Op, base func(path string) (string, bool)) (map[string]any, error) {
	if op.ID == "" {
		return nil, errors.New("edit needs the path of the file as id")
	}
	items, _ := list.([]any)
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok || fmt.Sprint(m["id"]) != op.ID && fmt.Sprint(m["path"]) != op.ID {
			continue
		}
		if gone, _ := m["deleted"].(bool); gone {
			return nil, errors.New("the draft deletes the file")
		}
		text, _ := m["content"].(string)
		text, err := draft.Edit(text, op.Old, op.New)
		if err != nil {
			return nil, err
		}
		out := map[string]any{}
		for k, v := range m {
			out[k] = v
		}
		out["content"] = text
		return out, nil
	}
	if base == nil {
		return nil, errors.New("no such file")
	}
	text, ok := base(op.ID)
	if !ok {
		return nil, errors.New("no such file, or it is not a text")
	}
	text, err := draft.Edit(text, op.Old, op.New)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": op.ID, "path": op.ID, "content": text}, nil
}

func putItem(list any, id string, item any) []any {
	items, _ := list.([]any)
	out := make([]any, 0, len(items)+1)
	replaced := false
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && fmt.Sprint(m["id"]) == id {
			out = append(out, item)
			replaced = true
			continue
		}
		out = append(out, it)
	}
	if !replaced {
		out = append(out, item)
	}
	return out
}

func removeItem(list any, id string) []any {
	items, _ := list.([]any)
	out := make([]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && fmt.Sprint(m["id"]) == id {
			continue
		}
		out = append(out, it)
	}
	return out
}

func clone(state map[string]any) map[string]any {
	b, _ := json.Marshal(state)
	out := map[string]any{}
	_ = decode(b, &out)
	return out
}

func decode(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}

// Decode reads a stored state.
func Decode(b []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(b) == 0 {
		return out, nil
	}
	err := decode(b, &out)
	return out, err
}

// Compatible reports changes from the old state schema to the new one that would break objects
// created with the old one: a field removed, its type changed, a collection that stopped being one.
// Adding fields and changing titles and questions is allowed.
func Compatible(oldSchema, newSchema json.RawMessage) []string {
	if len(oldSchema) == 0 {
		return nil
	}
	oldF, err := Fields(oldSchema)
	if err != nil {
		return nil // an unreadable old schema has nothing to keep
	}
	newF, err := Fields(newSchema)
	if err != nil {
		return []string{err.Error()}
	}
	byName := map[string]Field{}
	for _, f := range newF {
		byName[f.Name] = f
	}
	var ps []string
	for _, o := range oldF {
		n, ok := byName[o.Name]
		switch {
		case !ok:
			ps = append(ps, fmt.Sprintf("field %s is removed: objects keep their state, add fields instead", o.Name))
		case n.Type != o.Type:
			ps = append(ps, fmt.Sprintf("field %s changes type from %q to %q", o.Name, o.Type, n.Type))
		case n.Collection != o.Collection:
			ps = append(ps, fmt.Sprintf("field %s changes whether it is a collection", o.Name))
		}
	}
	sort.Strings(ps)
	return ps
}

// parseClone reads x-charter-clone: "skip" or {"set": <value>}.
func parseClone(raw json.RawMessage) (string, json.RawMessage, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "skip" {
			return "skip", nil, nil
		}
		return "", nil, fmt.Errorf("x-charter-clone must be skip or {set: <value>}, not %q", s)
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw, &o); err != nil || len(o) != 1 || o["set"] == nil {
		return "", nil, errors.New("x-charter-clone must be skip or {set: <value>}")
	}
	return "set", o["set"], nil
}

// CloneState is the state a new object made from another one starts with: every field as it is,
// except the fields the schema marks with x-charter-clone.
func CloneState(fields []Field, state map[string]any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, f := range fields {
		switch f.Clone {
		case "skip":
			continue
		case "set":
			out[f.Name] = f.CloneSet
		default:
			if v, ok := state[f.Name]; ok && v != nil {
				b, _ := json.Marshal(v)
				out[f.Name] = b
			}
		}
	}
	return out
}
