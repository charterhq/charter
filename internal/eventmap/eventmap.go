// Package eventmap turns the body a system sends to a webhook into the input of a run: which events
// the agent wants, which value goes to which field, what the event is about and what tells a repeated
// delivery. A map is data of a package, no code: paths of RFC 9535 and three conditions. The package
// knows no system: the shape of a body is known to whoever wrote the map.
package eventmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/theory/jsonpath"
)

// Bounds of a map. Together with the rules of paths they keep the work linear in the size of a body.
const (
	maxPath       = 256
	maxGroups     = 16
	maxConditions = 16
	maxValues     = 64
	maxInputs     = 64
	maxParts      = 8
	// maxKey bounds an object key and a delivery ID made of an event.
	maxKey = 512
)

// Spec is a map as a package writes it.
type Spec struct {
	// When lists groups of conditions: the event is wanted when every condition of any group holds.
	// Empty means every event is.
	When []Group `json:"when,omitempty"`
	// Input is the input of the run, by field.
	Input map[string]Field `json:"input"`
	// ObjectKey names what the event is about, its parts joined with a slash.
	ObjectKey []Part `json:"object_key,omitempty"`
	// DeliveryID is the same for an event delivered again, its parts joined with a slash.
	DeliveryID []Part `json:"delivery_id,omitempty"`
}

// Group holds when all its conditions do.
type Group struct {
	All []Condition `json:"all"`
}

// Condition asks one thing about the values of a path: exactly one of In, NotIn and Exists.
type Condition struct {
	Path   string `json:"path"`
	In     []any  `json:"in,omitempty"`
	NotIn  []any  `json:"not_in,omitempty"`
	Exists *bool  `json:"exists,omitempty"`
}

// Field is where the value of an input field comes from.
type Field struct {
	Path string `json:"path"`
	// Optional leaves the field out when the event has no value for it.
	Optional bool `json:"optional,omitempty"`
	// List takes every value of the path as an array; without it the path gives one value.
	List bool `json:"list,omitempty"`
}

// Part is a piece of a key: a value of the body or a header of the request.
type Part struct {
	Path   string `json:"path,omitempty"`
	Header string `json:"header,omitempty"`
}

// KeySource says where the key of the object comes from: the paths of its parts, "" when the map names none or a
// part is a header, which whoever sends the event writes as they like.
func (s Spec) KeySource() string {
	var paths []string
	for _, p := range s.ObjectKey {
		if p.Path == "" {
			return ""
		}
		paths = append(paths, p.Path)
	}
	return strings.Join(paths, " ")
}

// Event is what a map makes of a body.
type Event struct {
	// Wanted is false when no group of conditions holds; nothing else is set then.
	Wanted bool
	Input  json.RawMessage
	// ObjectKey is empty when the map names none.
	ObjectKey string
	// DeliveryID is empty when the map names none or the event carries none: the event is a new one.
	DeliveryID string
}

// ErrNotJSON means the body is not one JSON value.
var ErrNotJSON = errors.New("body is not JSON")

// MissingError means the event has no usable value where the map needs one. It never carries a value
// of the event: what a body holds may be personal.
type MissingError struct {
	// Field is the input field, or object_key.
	Field  string
	Source string
	Why    string
}

func (e *MissingError) Error() string { return fmt.Sprintf("%s: %s %s", e.Field, e.Source, e.Why) }

// Map is a checked Spec, ready to apply. It is safe for concurrent use.
type Map struct {
	when     [][]condition
	input    []field
	object   []part
	delivery []part
}

type condition struct {
	path   *jsonpath.Path
	in     []any
	notIn  []any
	exists *bool
}

type field struct {
	name string
	Field
	path *jsonpath.Path
}

type part struct {
	Part
	path *jsonpath.Path
}

// Compile checks a spec. The error names every problem of it, one per line.
func Compile(s Spec) (*Map, error) {
	var errs []error
	bad := func(at, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", at, fmt.Sprintf(format, args...)))
	}
	path := func(at, p string) *jsonpath.Path {
		out, err := parse(p)
		if err != nil {
			bad(at, "%v", err)
		}
		return out
	}
	m := &Map{}
	if len(s.When) > maxGroups {
		bad("when", "more than %d groups", maxGroups)
	}
	for i, g := range s.When {
		at := fmt.Sprintf("when[%d]", i)
		if len(g.All) == 0 || len(g.All) > maxConditions {
			bad(at, "all takes 1 to %d conditions", maxConditions)
		}
		var cs []condition
		for j, c := range g.All {
			at := fmt.Sprintf("%s.all[%d]", at, j)
			ops := 0
			for _, set := range []bool{c.In != nil, c.NotIn != nil, c.Exists != nil} {
				if set {
					ops++
				}
			}
			if ops != 1 {
				bad(at, "exactly one of in, not_in and exists is needed")
			}
			out := condition{path: path(at, c.Path), exists: c.Exists}
			var err error
			if out.in, err = values(c.In); err != nil {
				bad(at+".in", "%v", err)
			}
			if out.notIn, err = values(c.NotIn); err != nil {
				bad(at+".not_in", "%v", err)
			}
			cs = append(cs, out)
		}
		m.when = append(m.when, cs)
	}
	if len(s.Input) == 0 || len(s.Input) > maxInputs {
		bad("input", "takes 1 to %d fields", maxInputs)
	}
	names := make([]string, 0, len(s.Input))
	for name := range s.Input {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		f := s.Input[name]
		m.input = append(m.input, field{name: name, Field: f, path: path("input."+name, f.Path)})
	}
	parts := func(at string, ps []Part) []part {
		if len(ps) > maxParts {
			bad(at, "more than %d parts", maxParts)
		}
		var out []part
		for i, p := range ps {
			at := fmt.Sprintf("%s[%d]", at, i)
			switch {
			case (p.Path == "") == (p.Header == ""):
				bad(at, "exactly one of path and header is needed")
			case p.Path != "":
				out = append(out, part{Part: p, path: path(at, p.Path)})
			default:
				out = append(out, part{Part: p})
			}
		}
		return out
	}
	m.object, m.delivery = parts("object_key", s.ObjectKey), parts("delivery_id", s.DeliveryID)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return m, nil
}

// Apply makes the event of a body. The conditions come first: an event nobody wants is no error,
// whatever it lacks. The error is ErrNotJSON or a *MissingError.
func (m *Map) Apply(body []byte, h http.Header) (Event, error) {
	doc, err := decode(body)
	if err != nil {
		return Event{}, err
	}
	if !m.wanted(doc) {
		return Event{}, nil
	}
	input := make(map[string]any, len(m.input))
	for _, f := range m.input {
		v, why := f.value(doc)
		switch {
		case why == "":
			input[f.name] = v
		case why == absent && f.Optional:
		default:
			return Event{}, &MissingError{Field: f.name, Source: f.Path, Why: why}
		}
	}
	out := Event{Wanted: true}
	if out.Input, err = json.Marshal(input); err != nil {
		return Event{}, err
	}
	key, missing := join(m.object, doc, h)
	if missing != nil {
		missing.Field = "object_key"
		return Event{}, missing
	}
	out.ObjectKey = key
	// a delivery without its ID is a new event, not a broken one
	if id, missing := join(m.delivery, doc, h); missing == nil {
		out.DeliveryID = id
	}
	return out, nil
}

func (m *Map) wanted(doc any) bool {
	if len(m.when) == 0 {
		return true
	}
	return slices.ContainsFunc(m.when, func(all []condition) bool {
		return !slices.ContainsFunc(all, func(c condition) bool { return !c.holds(doc) })
	})
}

func (c condition) holds(doc any) bool {
	nodes := present(c.path.Select(doc))
	any := func(vs []any) bool {
		return slices.ContainsFunc(nodes, func(n any) bool {
			return slices.ContainsFunc(vs, func(v any) bool { return equal(n, v) })
		})
	}
	switch {
	case c.exists != nil:
		return *c.exists == (len(nodes) > 0)
	case c.in != nil:
		return any(c.in)
	}
	return !any(c.notIn)
}

// Why there is no value.
const (
	absent  = "has no value"
	several = "gives several values, one is needed"
	notText = "is not a string, a number or a boolean"
	tooLong = "is too long for a key"
)

func (f field) value(doc any) (any, string) {
	if f.List {
		located := f.path.SelectLocated(doc)
		located.Sort() // members of an object have no order of their own
		out := []any{}
		for _, n := range located {
			out = append(out, n.Node)
		}
		if out = present(out); len(out) == 0 {
			return nil, absent
		}
		return out, ""
	}
	return one(f.path, doc)
}

func one(p *jsonpath.Path, doc any) (any, string) {
	switch nodes := present(p.Select(doc)); len(nodes) {
	case 0:
		return nil, absent
	case 1:
		return nodes[0], ""
	}
	return nil, several
}

func join(ps []part, doc any, h http.Header) (string, *MissingError) {
	out := make([]string, 0, len(ps))
	size := 0
	for _, p := range ps {
		source, text, why := p.Path, "", ""
		if p.Header != "" {
			source = "header " + p.Header
			if text = h.Get(p.Header); text == "" {
				why = absent
			}
		} else {
			var v any
			if v, why = one(p.path, doc); why == "" {
				switch v.(type) {
				case string, bool, json.Number:
					text = fmt.Sprint(v)
				default:
					why = notText
				}
			}
		}
		if size += len(text) + 1; why == "" && size > maxKey {
			why = tooLong
		}
		if why != "" {
			return "", &MissingError{Source: source, Why: why}
		}
		out = append(out, text)
	}
	return strings.Join(out, "/"), nil
}

// present drops null and the empty string: systems send them for a value that is not there.
func present(nodes []any) []any {
	return slices.DeleteFunc(slices.Clone(nodes), func(n any) bool { return n == nil || n == "" })
}

// decode reads one JSON value; numbers stay as they are written, a large ID loses no digit.
func decode(body []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, ErrNotJSON
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrNotJSON
	}
	return v, nil
}

// values are the values of a condition as decode reads them.
func values(vs []any) ([]any, error) {
	if vs == nil {
		return nil, nil
	}
	if len(vs) == 0 || len(vs) > maxValues {
		return nil, fmt.Errorf("takes 1 to %d values", maxValues)
	}
	raw, err := json.Marshal(vs)
	if err != nil {
		return nil, err
	}
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	out := v.([]any)
	for _, v := range out {
		switch v.(type) {
		case string, bool, json.Number:
		default:
			return nil, errors.New("takes strings, numbers and booleans")
		}
	}
	return out, nil
}

// equal compares scalars of one type: "5" is not 5, 5.0 is.
func equal(a, b any) bool {
	x, ok := a.(json.Number)
	y, ok2 := b.(json.Number)
	if !ok || !ok2 {
		switch a.(type) {
		case string, bool:
			return a == b
		}
		return false
	}
	if x == y {
		return true
	}
	_, errX := x.Int64()
	_, errY := y.Int64()
	if errX == nil && errY == nil {
		return false // two integers written differently: floats would round large ones together
	}
	fx, errX := x.Float64()
	fy, errY := y.Float64()
	return errX == nil && errY == nil && fx == fy
}
