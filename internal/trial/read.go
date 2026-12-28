package trial

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/gather"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tools"
)

// maxLists bounds the lists a read names, maxShown the arguments of a function it repeats.
const (
	maxLists = 10
	maxShown = 16 << 10
)

// Read is what the model learns of one read: what the function takes, where the lists of its answer are and what the
// answer looks like. No value of the answer and no words of the system are in it.
type Read struct {
	Function string `json:"function"`
	// Outcome: ok; or why there is no answer: unavailable, denied, spent, bad_answer. Why says it for people.
	Outcome string `json:"outcome"`
	Why     string `json:"why,omitempty"`
	// Arguments is the JSON Schema of what the function takes.
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// Lists are the lists of the answer, by the path a scenario gathers them with.
	Lists []List          `json:"lists,omitempty"`
	Shape json.RawMessage `json:"shape,omitempty"`
}

// List is a list of an answer and how many records of it came.
type List struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

// Read reads once by a function of a system the draft of the object is connected to. Whether the person may is asked
// before: the key is of the owner of the draft.
func (r *Runner) Read(ctx context.Context, objectID string, owner uuid.UUID, function string, args json.RawMessage) (json.RawMessage, error) {
	if r.Systems == nil {
		return nil, &driver.ToolError{Text: "this installation reads no systems"}
	}
	t := tools.SystemTry{Object: objectID, Owner: owner}
	// a draft without a package yet has its own connections alone
	if d, err := r.Drafts.DraftPackage(ctx, objectID); err == nil && len(d.Files) > 0 {
		if l, err := r.load(ctx, d.Files); err == nil {
			t.Agent, t.Own = l.Package.Agent.Metadata.Name, l.Package.Systems
		}
	} else if errors.Is(err, run.ErrNoPublish) {
		return nil, &driver.ToolError{Text: "the object publishes no package: nothing to try"}
	}
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	answer, shown, err := r.Systems.TryRead(ctx, t, function, args)
	out := Read{Function: function, Outcome: "ok"}
	if len(shown) <= maxShown {
		out.Arguments = shown
	}
	var ge *driver.GatherError
	switch {
	case errors.As(err, &ge):
		out.Outcome, out.Why = ge.Kind, reason(ge)
		return json.Marshal(out)
	case err != nil:
		return nil, err
	}
	doc, err := gather.Document(answer)
	if err != nil {
		out.Outcome, out.Why = driver.GatherBadAnswer, err.Error()
		return json.Marshal(out)
	}
	doc = byID(doc, 0)
	out.Lists = lists(doc, "$", 0)
	b, _ := json.Marshal(doc)
	out.Shape, _ = Shape(b)
	return json.Marshal(out)
}

// reason is why a read gave nothing. What a system said of an error may repeat its data: of that only the kind is told.
func reason(e *driver.GatherError) string {
	if e.Kind == driver.GatherBadAnswer {
		return "the system answered with an error: look at the arguments"
	}
	return e.Text
}

// byID turns the objects that keep records by their ids into lists of them, as gather reads them: the path of the records is
// told, and not a path into one of them, and no id gets to the model.
func byID(v any, depth int) any {
	x, ok := v.(map[string]any)
	if !ok || depth >= maxDepth {
		return v
	}
	if list, ok := gather.Records(x); ok && len(x) > 0 && ids(x) {
		return list
	}
	out := make(map[string]any, len(x))
	for k, e := range x {
		out[k] = byID(e, depth+1)
	}
	return out
}

// ids says whether the names of an object are ids of its records and not names of fields: a record repeats its own, or there
// are several and each has a digit.
func ids(x map[string]any) bool {
	repeated, digits := true, len(x) > 1
	for k, e := range x {
		digits = digits && strings.ContainsAny(k, "0123456789")
		own := false
		for _, f := range e.(map[string]any) {
			switch f := f.(type) {
			case string:
				own = own || f == k
			case json.Number:
				own = own || f.String() == k
			}
		}
		repeated = repeated && own
	}
	return repeated || digits
}

// plain is a name a path takes without quotes.
var plain = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// lists are the lists of a value outside of other lists, the longest first.
func lists(v any, at string, depth int) []List {
	var out []List
	switch x := v.(type) {
	case []any:
		out = append(out, List{Path: at + "[*]", Count: len(x)})
	case map[string]any:
		if depth >= maxDepth {
			return nil
		}
		for k, e := range x {
			if utf8.RuneCountInString(k) > maxKey || strings.ContainsAny(k, `"\`) {
				continue
			}
			step := "." + k
			if !plain.MatchString(k) {
				step = `["` + k + `"]`
			}
			out = append(out, lists(e, at+step, depth+1)...)
		}
	}
	slices.SortFunc(out, func(a, b List) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out[:min(len(out), maxLists)]
}
