package run

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/quote"
)

// DefaultSourcesMaxBytes bounds the text of what the model read in one run that the core keeps.
const DefaultSourcesMaxBytes = 4 << 20

// cutMark ends an answer the tools port cut: it turns the answer into a JSON string with the mark.
var cutMark = regexp.MustCompile(`\n\[cut: \d+ of \d+ bytes\]$`)

// isCut says whether the tools port cut the answer.
func isCut(res json.RawMessage) bool {
	var s string
	return json.Unmarshal(res, &s) == nil && cutMark.MatchString(s)
}

// readSink keeps what the model read.
type readSink interface {
	add(ctx context.Context, s quote.Source) error
}

// readingPort is the tools port of a model step that keeps every answer the model got: the checks of
// the result search quotes in it, a new attempt gets it as already read.
type readingPort struct {
	driver.ScopedTools
	sink readSink
	mask func(json.RawMessage) json.RawMessage
}

func (p readingPort) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	res, err := p.ScopedTools.Call(ctx, tool, args)
	if err != nil {
		return res, err
	}
	var a map[string]any
	_ = json.Unmarshal(p.mask(args), &a)
	_ = p.sink.add(ctx, quote.Source{Kind: "call", Tool: tool, Args: a, Text: string(res), Cut: isCut(res)})
	return res, nil
}

// memSink keeps what the model read in memory: an evaluation has no run.
type memSink struct {
	mu   sync.Mutex
	list []quote.Source
	left int
}

func (m *memSink) add(_ context.Context, s quote.Source) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(s.Text) > m.left {
		s.Text, s.Cut = "", true
	}
	m.left -= len(s.Text)
	m.list = append(m.list, s)
	return nil
}

func (m *memSink) sources() []quote.Source {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]quote.Source(nil), m.list...)
}

// runSink keeps what the model read in run_sources, up to the bound of the run.
type runSink struct {
	e       *Engine
	run     string
	attempt int
}

func (s runSink) add(ctx context.Context, src quote.Source) error {
	args, _ := json.Marshal(src.Args)
	_, err := s.e.pool.Exec(ctx, `
		INSERT INTO run_sources (run_id, attempt, tool, args, text, cut)
		SELECT $1, $2, $3, $4,
		       CASE WHEN coalesce(sum(length(text)), 0) + length($5) > $7 THEN '' ELSE $5 END,
		       $6 OR coalesce(sum(length(text)), 0) + length($5) > $7
		FROM run_sources WHERE run_id = $1`, s.run, s.attempt, src.Tool, args, src.Text, src.Cut, s.e.sourcesMax)
	if err != nil {
		s.e.log.Warn("what the model read is not kept: quotes from it will be unverifiable", "run_id", s.run, "err", err)
	}
	return err
}

// readCalls lists what the model read in the run, in order.
func (e *Engine) readCalls(ctx context.Context, runID string) ([]quote.Source, error) {
	rows, err := e.pool.Query(ctx, `SELECT tool, coalesce(args, '{}'), text, cut FROM run_sources WHERE run_id = $1 ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []quote.Source
	for rows.Next() {
		s := quote.Source{Kind: "call"}
		var args []byte
		if err := rows.Scan(&s.Tool, &args, &s.Text, &s.Cut); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(args, &s.Args)
		out = append(out, s)
	}
	return out, rows.Err()
}

// checkSources are what the model got in the run: its input, its knowledge and skills, what it read.
func (e *Engine) checkSources(ctx context.Context, r runRow) ([]quote.Source, error) {
	calls, err := e.readCalls(ctx, r.ID.String())
	if err != nil {
		return nil, err
	}
	return append(baseSources(r.Input, r.Scn.Instructions, r.Docs), calls...), nil
}

// baseSources are the input and the knowledge: the skills are in the instructions.
func baseSources(input json.RawMessage, instructions string, docs []Doc) []quote.Source {
	var k strings.Builder
	k.WriteString(instructions)
	for _, d := range docs {
		k.WriteString("\n" + d.Text)
	}
	return []quote.Source{{Kind: "input", Text: string(input)}, {Kind: "knowledge", Text: k.String()}}
}

// readSources are what the model read, as a new attempt gets it.
func readSources(calls []quote.Source) []driver.Source {
	var out []driver.Source
	for _, c := range calls {
		args, _ := json.Marshal(c.Args)
		out = append(out, driver.Source{Tool: c.Tool, Args: args, Text: c.Text, Cut: c.Cut})
	}
	return out
}
