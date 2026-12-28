package gather

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"

	"github.com/charterhq/charter/internal/eventmap"
)

// Pages is how a function gives the next page, one of three ways. The core guesses no name of an argument.
type Pages struct {
	// Offset: the argument is how many records to pass over.
	Offset *PageArg `json:"offset,omitempty"`
	// Number: the argument is the number of the page.
	Number *PageArg `json:"number,omitempty"`
	// Next: the argument is what the page before said at From; nothing there – it was the last one.
	Next *PageNext `json:"next,omitempty"`
}

// PageArg counts from the constant Args has under the name, else from the first record or page 1.
type PageArg struct {
	Arg string `json:"arg"`
}

// PageNext is an argument an answer gives for the next call.
type PageNext struct {
	Arg  string `json:"arg"`
	From string `json:"from"`
}

func (p *Pages) check(args map[string]any) []string {
	if p == nil {
		return nil
	}
	var out []string
	n := 0
	for name, a := range map[string]*PageArg{"offset": p.Offset, "number": p.Number} {
		if a == nil {
			continue
		}
		n++
		if v, ok := args[a.Arg]; ok {
			if _, ok := whole(v); !ok {
				out = append(out, fmt.Sprintf("pages.%s: args.%s is where to begin, a whole number", name, a.Arg))
			}
		}
	}
	if p.Next != nil {
		n++
		if err := eventmap.CheckPath(p.Next.From); err != nil {
			out = append(out, "pages.next.from: "+err.Error())
		}
	}
	if n != 1 {
		out = append(out, "pages is one of offset, number and next")
	}
	return out
}

func whole(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case float64:
		return int(x), x == float64(int(x))
	case json.Number:
		n, err := strconv.Atoi(x.String())
		return n, err == nil
	}
	return 0, false
}

// Reading is a source being read, page after page.
type Reading struct {
	s     Source
	args  map[string]any
	items []any
	seen  map[string]bool
	came  int // records of all the pages, the ones that came twice too
	pages int
	last  []any
	total *int
	ended bool // there are no more pages
	more  bool // the last page named the next one
	byID  bool // the records came as an object by their ids
}

// Read begins a source.
func (s Source) Read() *Reading {
	return &Reading{s: s, args: maps.Clone(s.Args), seen: map[string]bool{}}
}

// Args are the arguments of the next call.
func (r *Reading) Args() json.RawMessage { return Source{Args: r.args}.ArgsJSON() }

// Page takes an answer in; true – the next page is to be read, by the new Args.
func (r *Reading) Page(answer json.RawMessage) (bool, error) {
	doc, err := Document(answer)
	if err != nil {
		return false, err
	}
	list, byID, err := r.s.list(doc)
	if err != nil {
		return false, err
	}
	r.byID = r.byID || byID
	// a function that does not know the argument gives the first page for ever
	if r.pages > 0 && len(list) > 0 && reflect.DeepEqual(list, r.last) {
		return false, errors.New("the next page is the same as the one before: the function does not turn pages this way")
	}
	r.pages, r.last, r.came = r.pages+1, list, r.came+len(list)
	r.total = r.s.total(doc)
	for _, it := range list {
		if k, ok := r.s.key(it); ok {
			if r.seen[k] {
				continue
			}
			r.seen[k] = true
		}
		r.items = append(r.items, it)
	}
	p := r.s.Pages
	if p == nil {
		return false, nil
	}
	if r.args == nil {
		r.args = map[string]any{}
	}
	switch {
	case p.Next != nil:
		at := eventmap.SelectAll(doc, p.Next.From)
		if r.more = len(at) == 1 && at[0] != nil && at[0] != "" && at[0] != false; r.more {
			if reflect.DeepEqual(at[0], r.args[p.Next.Arg]) {
				return false, errors.New("the next page is the same as the one before: the answer names it again")
			}
			r.args[p.Next.Arg] = at[0]
		}
		r.ended = !r.more
	case len(list) == 0:
		r.ended = true // a short page is not the end: a system may give fewer than it is asked for
	case p.Offset != nil:
		from, _ := whole(r.s.Args[p.Offset.Arg])
		r.args[p.Offset.Arg] = from + r.came
	case p.Number != nil:
		from, ok := whole(r.s.Args[p.Number.Arg])
		if !ok {
			from = 1
		}
		r.args[p.Number.Arg] = from + r.pages
	}
	all := r.total != nil && len(r.items) >= *r.total
	return !r.ended && !all && len(r.items) < r.s.Max, nil
}

// Result is what the pages came to.
func (r *Reading) Result() (Result, error) {
	many := len(r.items)
	items, absent, err := r.s.pick(r.items)
	if err != nil {
		return Result{}, err
	}
	// an object that is no list of records may look like one: then nothing of what was asked for is in them
	if r.byID && len(items) > 0 && len(absent) > 0 && len(absent) == len(r.s.Items.Fields) {
		return Result{}, r.s.noList()
	}
	out, err := r.s.finish(Result{Items: items, Absent: absent}, r.total, r.ended)
	if err != nil {
		return out, err
	}
	if r.total == nil && r.more { // nobody says how many, but there is another page
		if out.Complete, out.Why = false, WhyPage; many >= r.s.Max {
			out.Why = WhyLimit
		}
	}
	return out, nil
}

// key is which record it is; false – it does not say.
func (s Source) key(record any) (string, bool) {
	if s.Items.Key == "" {
		return "", false
	}
	at := eventmap.SelectAll(record, s.Items.Key)
	if len(at) != 1 || at[0] == nil {
		return "", false
	}
	b, err := json.Marshal(at[0])
	return string(b), err == nil
}
