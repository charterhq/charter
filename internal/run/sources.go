package run

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/quote"
)

// DefaultSourcesMaxBytes bounds the text of what the model read in one run that the core keeps.
const DefaultSourcesMaxBytes = 4 << 20

// cutMark ends an answer the tools port cut: it turns the answer into a JSON string with the mark; in a
// run with references the mark names the whole answer (spec 017).
var cutMark = regexp.MustCompile(`\n\[cut: \d+ of \d+ bytes(; full: (s\d+|not kept))?\]$`)

// isCut says whether the tools port cut the answer.
func isCut(res json.RawMessage) bool {
	var s string
	return json.Unmarshal(res, &s) == nil && cutMark.MatchString(s)
}

// memSink keeps what the model read in memory: an evaluation has no run.
type memSink struct {
	mu   sync.Mutex
	list []readRow
	left int
}

func (m *memSink) Keep(_ context.Context, call driver.ReadCall, text []byte, shown int, whole bool) (driver.Kept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := driver.Kept{N: len(m.list) + 1, Size: len(text), Shown: shown}
	s := quote.Source{Kind: "call", Tool: call.Tool, Text: string(text), Cut: !whole && isCut(text)}
	_ = json.Unmarshal(call.Args, &s.Args)
	over := len(text) > m.left
	if over {
		s.Text, s.Cut = "", true
	} else if whole {
		sum := sha256.Sum256(text)
		k.SHA256 = sum[:]
	}
	m.left -= len(s.Text)
	m.list = append(m.list, readRow{Source: s, Kept: k, ByRef: whole && !over})
	return k, nil
}

func (m *memSink) Find(_ context.Context, n int) (driver.Kept, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n < 1 || n > len(m.list) {
		return driver.Kept{}, nil, driver.ErrNoRef
	}
	r := m.list[n-1]
	if r.SHA256 == nil {
		return r.Kept, nil, driver.ErrNotWhole
	}
	return r.Kept, []byte(r.Text), nil
}

func (m *memSink) rows() []readRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]readRow(nil), m.list...)
}

func (m *memSink) sources() []quote.Source { return sourcesOf(m.rows()) }

// readRow is an answer the run read: the source the checks search, its number and how it was kept.
type readRow struct {
	quote.Source
	driver.Kept
	// ByRef: kept whole for a reference; the model got it in an envelope or cut with its number.
	ByRef bool
	// At is when the model read it.
	At time.Time
}

// seen is the answer as the model got it.
func (r readRow) seen() string {
	if !r.ByRef {
		return r.Text
	}
	ref := driver.NotKept
	if r.SHA256 != nil {
		ref = fmt.Sprintf("s%d", r.N)
	}
	if r.Shown >= r.Size {
		b, _ := json.Marshal(map[string]any{"ref": ref, "answer": json.RawMessage(r.Text)})
		return string(b)
	}
	b, _ := json.Marshal(driver.Clip(r.Text, r.Shown, ref))
	return string(b)
}

func sourcesOf(rows []readRow) []quote.Source {
	out := make([]quote.Source, len(rows))
	for i, r := range rows {
		out[i] = r.Source
	}
	return out
}

// runSink keeps what the model read in run_sources, up to the bound of the run, numbered in the run.
type runSink struct {
	e       *Engine
	run     string
	stage   int64
	attempt int
}

func (s runSink) Keep(ctx context.Context, call driver.ReadCall, text []byte, shown int, whole bool) (driver.Kept, error) {
	k := driver.Kept{Size: len(text), Shown: shown}
	var sum []byte
	var shownCol *int
	if whole {
		h := sha256.Sum256(text)
		sum, shownCol = h[:], &shown
	}
	var err error
	for range 3 { // two answers numbered at once: the second takes the next number
		var kept bool
		err = s.e.pool.QueryRow(ctx, `
			INSERT INTO run_sources (run_id, attempt, tool, args, text, cut, n, size, shown, sha256)
			SELECT $1, $2, $3, $4, CASE WHEN f.over THEN '' ELSE $5 END, $6 OR f.over,
			       f.n, CASE WHEN $8::bytea IS NULL OR f.over THEN NULL ELSE octet_length($5) END,
			       CASE WHEN f.over THEN NULL ELSE $9::int END, CASE WHEN f.over THEN NULL ELSE $8::bytea END
			FROM (SELECT coalesce(sum(octet_length(text)), 0) + octet_length($5) > $7 AS over,
			             coalesce(max(n), 0) + 1 AS n
			      FROM run_sources WHERE run_id = $1) f
			WHERE $10::bigint = 0 OR EXISTS (SELECT 1 FROM run_steps WHERE run_id = $1 AND seq = $10 AND status = 'running' FOR SHARE)
			RETURNING n, sha256 IS NOT NULL`,
			s.run, s.attempt, call.Tool, nullJSON(call.Args), string(text), !whole && isCut(text), s.e.sourcesMax, sum, shownCol, s.stage).Scan(&k.N, &kept)
		if err == nil {
			if !kept {
				k.SHA256 = nil
			} else {
				k.SHA256 = sum
			}
			return k, nil
		}
		if !isUniqueViolation(err) {
			break
		}
	}
	s.e.log.Warn("what the model read is not kept: quotes from it will be unverifiable", "run_id", s.run, "err", err)
	return k, err
}

func (s runSink) Find(ctx context.Context, n int) (driver.Kept, []byte, error) {
	k := driver.Kept{N: n}
	var text string
	var size, shown *int
	err := s.e.pool.QueryRow(ctx, `SELECT text, size, shown, sha256 FROM run_sources WHERE run_id = $1 AND n = $2`, s.run, n).
		Scan(&text, &size, &shown, &k.SHA256)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return k, nil, driver.ErrNoRef
	case err != nil:
		return k, nil, err
	case k.SHA256 == nil || size == nil:
		return k, nil, driver.ErrNotWhole
	}
	k.Size = *size
	if shown != nil {
		k.Shown = *shown
	}
	return k, []byte(text), nil
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// nullJSON is the arguments of a call for a jsonb column: NULL when there are none.
func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// readCalls lists what the model read in the run, in order: the checks search the whole of an answer
// kept for a reference, a new attempt gets it as the model saw it.
func (e *Engine) readCalls(ctx context.Context, runID string) ([]readRow, error) {
	rows, err := e.pool.Query(ctx, `SELECT tool, coalesce(args, '{}'), text, cut, coalesce(n, 0), coalesce(size, 0), shown, sha256, at
		FROM run_sources WHERE run_id = $1 ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []readRow
	for rows.Next() {
		r := readRow{Source: quote.Source{Kind: "call"}}
		var args []byte
		var shown *int
		if err := rows.Scan(&r.Tool, &args, &r.Text, &r.Cut, &r.N, &r.Size, &shown, &r.SHA256, &r.At); err != nil {
			return nil, err
		}
		if shown != nil {
			r.Shown, r.ByRef = *shown, true
		}
		_ = json.Unmarshal(args, &r.Args)
		out = append(out, r)
	}
	return out, rows.Err()
}

// checkSources are what the model got in the run: its input, its knowledge and skills, what it read.
func (e *Engine) checkSources(ctx context.Context, r runRow) ([]quote.Source, error) {
	calls, err := e.readCalls(ctx, r.ID.String())
	if err != nil {
		return nil, err
	}
	return append(baseSources(r.Input, r.Scn.Instructions, r.Docs), sourcesOf(calls)...), nil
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

// countReads is how many of the calls opened attached files.
func countReads(calls []readRow) (n int) {
	for _, c := range calls {
		if c.Tool == ReadTool {
			n++
		}
	}
	return n
}

// readSources are what the model read, as a new attempt gets it: as it saw it, with the numbers.
func readSources(calls []readRow) []driver.Source {
	var out []driver.Source
	for _, c := range calls {
		args, _ := json.Marshal(c.Args)
		out = append(out, driver.Source{Tool: c.Tool, Args: args, Text: c.seen(), Cut: c.Cut, Bare: c.Tool == ReadTool || c.Tool == LinksTool && lostTexts(c.Text)})
	}
	return out
}
