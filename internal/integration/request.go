package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/schema"
)

// SystemRequest is the request of a function the core sends by itself. {name} stands for an argument: a piece of
// the path, a whole value of the query or a whole value of the body with its own type – JSON is never glued of texts.
type SystemRequest struct {
	Method string            `json:"method" yaml:"method"`
	Path   string            `json:"path" yaml:"path"`
	Query  map[string]string `json:"query,omitempty" yaml:"query"`
	Body   any               `json:"body,omitempty" yaml:"body"`
}

// AnswerField is where a field of the answer is in what the system sent.
type AnswerField struct {
	Path string `json:"path" yaml:"path"`
	List bool   `json:"list,omitempty" yaml:"list"`
}

var argRe = regexp.MustCompile(`\{[a-z][a-zA-Z0-9_]*\}`)

// wholeArg is the argument a value stands for as a whole.
func wholeArg(s string) (string, bool) {
	if m := argRe.FindString(s); m != "" && m == s {
		return s[1 : len(s)-1], true
	}
	return "", false
}

// check says what is wrong with a request: with an argument the schema does not name, a path that needs one that
// may be absent, or a value glued of pieces.
func (r *SystemRequest) check(effect string, input json.RawMessage) []string {
	var out []string
	bad := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	var sc struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if len(input) == 0 || json.Unmarshal(input, &sc) != nil || sc.Properties == nil {
		bad("input_schema: an object schema with properties is needed")
	} else if _, err := schema.Compile(input); err != nil {
		bad("input_schema: %v", err)
	}
	known := func(at, n string) {
		if _, ok := sc.Properties[n]; !ok {
			bad("request.%s: no argument %q in input_schema", at, n)
		}
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if effect == EffectChange {
			bad("request.method: a change goes by POST, PUT, PATCH or DELETE")
		}
		if r.Body != nil {
			bad("request.body: %s has none", r.Method)
		}
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		bad("request.method: GET, POST, PUT, PATCH or DELETE")
	}
	u, err := url.Parse(argRe.ReplaceAllString(r.Path, "x"))
	if err != nil || !strings.HasPrefix(r.Path, "/") || strings.HasPrefix(r.Path, "//") || strings.ContainsAny(r.Path, "?#\\") || u.Path != argRe.ReplaceAllString(r.Path, "x") ||
		slices.ContainsFunc(strings.Split(u.Path, "/"), func(s string) bool { return s == "." || s == ".." }) {
		bad("request.path: a path from the root of the system, without a query, dots and escapes")
	}
	for _, m := range argRe.FindAllString(r.Path, -1) {
		n := m[1 : len(m)-1]
		known("path", n)
		if !slices.Contains(sc.Required, n) {
			bad("request.path: %s has to be required in input_schema", n)
		}
	}
	for k, v := range r.Query {
		if n, ok := wholeArg(v); ok {
			known("query."+k, n)
		} else if argRe.MatchString(v) {
			bad("request.query.%s: an argument stands alone, not inside of a text", k)
		}
	}
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, el := range x {
				walk(at+"."+k, el)
			}
		case []any:
			for i, el := range x {
				walk(fmt.Sprintf("%s[%d]", at, i), el)
			}
		case string:
			if n, ok := wholeArg(x); ok {
				known(at, n)
			} else if argRe.MatchString(x) {
				bad("request.%s: an argument stands alone, not inside of a text", at)
			}
		case nil, bool, int, int64, uint64, float64, json.Number:
		default:
			bad("request.%s: not a value of JSON", at)
		}
	}
	walk("body", r.Body)
	slices.Sort(out)
	return out
}

// ErrArgument is an argument a request cannot be made of.
var ErrArgument = errors.New("an argument makes no request")

// Make is the request for the arguments: the path with its query, and the body, nil without one. An argument that is
// not given takes away what stands for it, with the objects and lists left empty by that.
func (r *SystemRequest) Make(args json.RawMessage) (target string, body []byte, err error) {
	in := map[string]any{}
	if len(args) > 0 && string(args) != "null" {
		dec := json.NewDecoder(bytes.NewReader(args))
		dec.UseNumber() // a long id keeps its digits
		if err := dec.Decode(&in); err != nil {
			return "", nil, fmt.Errorf("%w: not a JSON object", ErrArgument)
		}
	}
	text := func(n string) (string, bool, error) {
		switch v := in[n].(type) {
		case nil:
			return "", false, nil
		case string:
			return v, true, nil
		case json.Number:
			return v.String(), true, nil
		case bool:
			return fmt.Sprint(v), true, nil
		case []any:
			var l []string
			for _, el := range v {
				s, ok := el.(string)
				if !ok {
					return "", false, fmt.Errorf("%w: %s is not a list of texts", ErrArgument, n)
				}
				l = append(l, s)
			}
			return strings.Join(l, ","), len(l) > 0, nil
		}
		return "", false, fmt.Errorf("%w: %s is no plain value", ErrArgument, n)
	}
	target = argRe.ReplaceAllStringFunc(r.Path, func(m string) string {
		v, ok, terr := text(m[1 : len(m)-1])
		// a dot segment climbs out of the path however it is written
		if terr != nil || !ok || v == "" || v == "." || v == ".." || strings.ContainsFunc(v, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
			err = fmt.Errorf("%w: %s", ErrArgument, m[1:len(m)-1])
			return "x"
		}
		return url.PathEscape(v)
	})
	if err != nil {
		return "", nil, err
	}
	q := url.Values{}
	for k, v := range r.Query {
		if n, ok := wholeArg(v); ok {
			s, given, err := text(n)
			if err != nil {
				return "", nil, err
			}
			if given {
				q.Set(k, s)
			}
			continue
		}
		q.Set(k, v)
	}
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	if r.Body == nil {
		return target, nil, nil
	}
	v, ok := fill(r.Body, in)
	if !ok {
		v = map[string]any{}
	}
	body, err = json.Marshal(v)
	return target, body, err
}

// fill puts the arguments into a value; false – nothing of it is left.
func fill(v any, in map[string]any) (any, bool) {
	switch x := v.(type) {
	case string:
		if n, ok := wholeArg(x); ok {
			a, given := in[n]
			return a, given && a != nil
		}
	case map[string]any:
		out := map[string]any{}
		for k, el := range x {
			if f, ok := fill(el, in); ok {
				out[k] = f
			}
		}
		return out, len(out) > 0 || len(x) == 0
	case []any:
		out := []any{}
		for _, el := range x {
			if f, ok := fill(el, in); ok {
				out = append(out, f)
			}
		}
		return out, len(out) > 0 || len(x) == 0
	}
	return v, true
}

// PickAnswer is the answer of a function by its fields; the whole document without them.
func PickAnswer(fields map[string]AnswerField, doc any) any {
	if len(fields) == 0 {
		return doc
	}
	out := map[string]any{}
	for n, f := range fields {
		all := eventmap.SelectAll(doc, f.Path)
		switch {
		case f.List:
			out[n] = append([]any{}, all...)
		case len(all) == 1 && all[0] != nil:
			out[n] = all[0]
		}
	}
	return out
}

// functionDigest is the digest of a function of a system: of one the core sends the request of, that request too.
func functionDigest(name string, f SystemFunction, input json.RawMessage) string {
	if f.Request == nil {
		return FunctionDigest(name, f.Effect, input)
	}
	r, _ := json.Marshal(f.Request)
	return FunctionDigest(name+" "+string(r), f.Effect, input)
}

// Shown is the digest of a function as it is now: of one the core sends the request of, by its description; of one of a
// server, what the server showed last. ok is false when nobody has seen it.
func (s *System) Shown(name string, seen map[string]string) (digest string, ok bool) {
	if f := s.Functions[name]; f.Request != nil {
		return functionDigest(name, f, f.Schema), true
	}
	digest, ok = seen[name]
	return digest, ok
}

// DigestOf is the digest of a function of the system by the schema its server shows.
func (s *System) DigestOf(name string, input json.RawMessage) string {
	return functionDigest(name, s.Functions[name], input)
}
