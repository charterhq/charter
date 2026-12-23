package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// The answers of functions a run read (spec 017): the core keeps each with its number in the run, so a
// check of the result finds a quote in it, a new attempt gets it as already read, and in a run with a
// reference argument the model hands an answer to a function script by its number (s<n>) instead of
// writing it out.

// ReadCall names an answer: the function and its masked arguments.
type ReadCall struct {
	Tool string
	Args json.RawMessage
}

// Kept is an answer as the run keeps it.
type Kept struct {
	// N is the number of the answer in the run: s<N> to the model.
	N int
	// Size is the bytes of the answer after the mask; Shown the bytes of it the model got.
	Size, Shown int
	// SHA256 is the hash of the whole answer kept; nil – not kept whole, no reference to it.
	SHA256 []byte
}

// Reads keeps what the model of a run or a case read.
type Reads interface {
	// Keep keeps an answer. whole: text is the answer and shown the bytes the model sees of it; else text
	// is what the model got and is kept as such.
	Keep(ctx context.Context, call ReadCall, text []byte, shown int, whole bool) (Kept, error)
	// Find is the answer of the run by its number: ErrNoRef when there is none, ErrNotWhole when it
	// was not kept whole.
	Find(ctx context.Context, n int) (Kept, []byte, error)
}

var (
	ErrNoRef    = errors.New("no such reference")
	ErrNotWhole = errors.New("was not kept whole")
)

// NotKept stands for the number of an answer that was not kept whole.
const NotKept = "not kept"

// Answer is the answer of a function as the model gets it, kept by s.Reads on the way: masked is the
// answer after the mask, limit the bytes the model sees of it (0 – all). Without references the model
// gets what it got before them – the answer, or a JSON string with the start of it and a cut mark – and
// that is kept. In a run with references the whole answer is kept and the model gets it in an envelope
// with its number, or its start with the number in the cut mark.
func Answer(ctx context.Context, s ToolScope, call ReadCall, masked json.RawMessage, limit int) json.RawMessage {
	cut := limit > 0 && len(masked) > limit
	if s.Reads == nil || !s.Refs {
		out := masked
		if cut {
			out, _ = json.Marshal(Clip(string(masked), limit, ""))
		}
		if s.Reads != nil {
			_, _ = s.Reads.Keep(ctx, call, out, len(out), false)
		}
		return out
	}
	shown := len(masked)
	if cut {
		shown = clipAt(string(masked), limit)
	}
	ref := NotKept
	if k, err := s.Reads.Keep(ctx, call, masked, shown, true); err == nil && k.SHA256 != nil {
		ref = fmt.Sprintf("s%d", k.N)
	}
	if !cut {
		b, _ := json.Marshal(map[string]any{"ref": ref, "answer": masked})
		return b
	}
	b, _ := json.Marshal(Clip(string(masked), limit, ref))
	return b
}

// Clip cuts s to at most n bytes on a rune boundary and marks the cut; full names the whole answer.
func Clip(s string, n int, full string) string {
	if len(s) <= n {
		return s
	}
	cut := clipAt(s, n)
	if full == "" {
		return s[:cut] + fmt.Sprintf("\n[cut: %d of %d bytes]", cut, len(s))
	}
	return s[:cut] + fmt.Sprintf("\n[cut: %d of %d bytes; full: %s]", cut, len(s), full)
}

// Cut is the beginning of s, at most n bytes, on a rune boundary and without a mark.
func Cut(s string, n int) string { return s[:clipAt(s, n)] }

func clipAt(s string, n int) int {
	if len(s) <= n {
		return len(s)
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return cut
}
