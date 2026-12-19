// Package bifrosttest is a fake OpenAI-compatible gateway for tests of the model driver and of the
// engine: it answers calls in order, whole or as a stream, slowly, silently or broken.
package bifrosttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// Reply is one answer of the gateway. Status other than 0 and 200 answers with Body as is. Parts stream
// as data lines, each after Every, then [DONE] unless BreakAfter cuts the stream after that many parts.
// Silence waits before the first part. Whole answers with Body as application/json.
type Reply struct {
	Status     int
	Body       string
	Parts      []string
	Every      time.Duration
	Silence    time.Duration
	BreakAfter int
	Pings      time.Duration // comment lines at this rate during Silence
	Whole      bool
	Delay      time.Duration // before the headers of a whole answer
}

// Gateway serves replies in order; the last one repeats.
type Gateway struct {
	*httptest.Server
	mu       sync.Mutex
	replies  []Reply
	calls    int
	Bodies   []map[string]any
	Canceled int // calls whose client went away before the reply ended
}

// New starts a gateway with the replies.
func New(replies ...Reply) *Gateway {
	g := &Gateway{replies: replies}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	return g
}

// Calls is how many requests the gateway got.
func (g *Gateway) Calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// CanceledCalls is how many calls the client abandoned.
func (g *Gateway) CanceledCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Canceled
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	g.mu.Lock()
	i := min(g.calls, len(g.replies)-1)
	g.calls++
	g.Bodies = append(g.Bodies, body)
	rep := g.replies[i]
	g.mu.Unlock()
	canceled := func() {
		g.mu.Lock()
		g.Canceled++
		g.mu.Unlock()
	}

	if rep.Status != 0 && rep.Status != http.StatusOK {
		w.WriteHeader(rep.Status)
		_, _ = w.Write([]byte(rep.Body))
		return
	}
	if rep.Whole {
		select {
		case <-time.After(rep.Delay):
		case <-r.Context().Done():
			canceled()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(rep.Body))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	if fl != nil {
		fl.Flush()
	}
	if !wait(r, w, fl, rep.Silence, rep.Pings) {
		canceled()
		return
	}
	for n, p := range rep.Parts {
		if rep.BreakAfter > 0 && n == rep.BreakAfter {
			// cut the connection mid-stream
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
				}
			}
			return
		}
		if n > 0 && !wait(r, w, fl, rep.Every, 0) {
			canceled()
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", p)
		if fl != nil {
			fl.Flush()
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// wait sleeps for d, sending a comment line every ping; false when the client went away.
func wait(r *http.Request, w http.ResponseWriter, fl http.Flusher, d, ping time.Duration) bool {
	end := time.After(d)
	var tick <-chan time.Time
	if ping > 0 {
		t := time.NewTicker(ping)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-end:
			return true
		case <-r.Context().Done():
			return false
		case <-tick:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}
}

// Text is a stream of one answer: the content in pieces, a finish reason and usage in the last part.
func Text(content string, pieces int, usage string) []string {
	var parts []string
	step := max(len(content)/max(pieces, 1), 1)
	for i := 0; i < len(content); i += step {
		end := min(i+step, len(content))
		c, _ := json.Marshal(content[i:end])
		parts = append(parts, fmt.Sprintf(`{"model":"m-real","choices":[{"index":0,"delta":{"content":%s}}]}`, c))
	}
	parts = append(parts, `{"model":"m-real","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	if usage != "" {
		parts = append(parts, fmt.Sprintf(`{"model":"m-real","choices":[],"usage":%s,"extra_fields":{"provider":"sail"}}`, usage))
	}
	return parts
}
