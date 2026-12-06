package secret

import (
	"io"
	"sync"
)

// Writer masks the secrets of the set in what it writes. Under a slog handler it masks every record
// whole: the message, the attributes and the errors in them, in any of their encodings. A handler
// writes a record with one Write, so a secret is never split between two writes.
type Writer struct {
	mu  sync.Mutex
	w   io.Writer
	set *Set
}

// NewWriter returns a writer that masks the secrets of set before w.
func NewWriter(w io.Writer, set *Set) *Writer { return &Writer{w: w, set: set} }

// Write writes p masked. It reports len(p) on success: a caller counts what it gave, not what went out.
func (w *Writer) Write(p []byte) (int, error) {
	out := w.set.String(string(p))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.w, out); err != nil {
		return 0, err
	}
	return len(p), nil
}
