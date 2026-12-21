package driver_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

type keep struct {
	text  string
	shown int
	whole bool
}

type fakeReads struct {
	kept []keep
	full bool // the bound of the run is spent
}

func (f *fakeReads) Keep(_ context.Context, _ driver.ReadCall, text []byte, shown int, whole bool) (driver.Kept, error) {
	f.kept = append(f.kept, keep{string(text), shown, whole})
	k := driver.Kept{N: len(f.kept), Size: len(text), Shown: shown}
	if whole && !f.full {
		s := sha256.Sum256(text)
		k.SHA256 = s[:]
	}
	return k, nil
}

func (f *fakeReads) Find(context.Context, int) (driver.Kept, []byte, error) {
	return driver.Kept{}, nil, driver.ErrNoRef
}

// Without references the model gets what it got before them and that is what is kept; with them the
// whole answer is kept and the model gets it with its number.
func TestAnswer(t *testing.T) {
	ctx := context.Background()
	call := driver.ReadCall{Tool: "crm.list"}
	small, big := json.RawMessage(`{"a":1}`), json.RawMessage(`"`+strings.Repeat("я", 40)+`"`)

	r := &fakeReads{}
	plain := driver.ToolScope{Reads: r}
	if out := driver.Answer(ctx, plain, call, small, 64); string(out) != string(small) {
		t.Fatalf("a small answer without references: %s", out)
	}
	out := driver.Answer(ctx, plain, call, big, 21)
	var s string
	if json.Unmarshal(out, &s) != nil || !strings.HasSuffix(s, "\n[cut: 21 of 82 bytes]") {
		t.Fatalf("a cut answer without references: %s", out)
	}
	if r.kept[1].text != string(out) || r.kept[1].whole {
		t.Fatalf("kept as the model got it: %+v", r.kept[1])
	}
	if out := driver.Answer(ctx, driver.ToolScope{}, call, big, 21); string(out) != string(driver.Answer(ctx, plain, call, big, 21)) {
		t.Fatalf("no reads, the same answer: %s", out)
	}

	r = &fakeReads{}
	refs := driver.ToolScope{Reads: r, Refs: true}
	if out := driver.Answer(ctx, refs, call, small, 64); string(out) != `{"answer":{"a":1},"ref":"s1"}` {
		t.Fatalf("a whole answer with references: %s", out)
	}
	out = driver.Answer(ctx, refs, call, big, 21)
	if json.Unmarshal(out, &s) != nil || !strings.HasSuffix(s, "\n[cut: 21 of 82 bytes; full: s2]") {
		t.Fatalf("a cut answer with references: %s", out)
	}
	if k := r.kept[1]; k.text != string(big) || k.shown != 21 || !k.whole {
		t.Fatalf("kept whole: %+v", k)
	}
	r.full = true
	if out := driver.Answer(ctx, refs, call, small, 64); string(out) != `{"answer":{"a":1},"ref":"not kept"}` {
		t.Fatalf("an answer over the bound of the run: %s", out)
	}
}
