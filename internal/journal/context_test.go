package journal_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

const canary = "sk-canary-4f1d0b7e9a"

// row writes one step under run id; body nil – no body, body with nil sides – a body gone by age.
func (s *stand) row(id string, seq int64, parent *int64, kind string, in, out *string, body bool) {
	s.t.Helper()
	ctx := tenant.Background()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO run_steps (run_id, seq, state, attempt, outcome, started_at, finished_at, kind, parent_seq, status, has_body)
		OVERRIDING SYSTEM VALUE
		VALUES ($1::uuid, $2, 'model', 1, 'done', now() - interval '1 hour', now() - interval '1 hour', $3, $4, 'ok', $5)`,
		id, seq, kind, parent, body); err != nil {
		s.t.Fatal(err)
	}
	if body && (in != nil || out != nil) {
		if _, err := s.pool.Exec(ctx, `INSERT INTO run_step_bodies (run_id, seq, input, output, input_bytes, output_bytes)
			VALUES ($1::uuid, $2, $3, $4, coalesce(length($3), 0), coalesce(length($4), 0))`, id, seq, in, out); err != nil {
			s.t.Fatal(err)
		}
	}
}

func p[T any](v T) *T { return &v }

func TestCallContext(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	j := journal.New(s.pool, journal.Options{Masker: secret.NewSet([]string{canary}), MaxBody: 1024})

	id := s.add(run{})
	if _, err := s.pool.Exec(ctx, `
		WITH i AS (INSERT INTO run_instructions (hash, text) VALUES ('h1', 'You triage alerts.') RETURNING hash)
		UPDATE runs SET instructions_hash = (SELECT hash FROM i), input = $2 WHERE id = $1::uuid`,
		id, `{"alert":"disk full","token":"`+canary+`"}`); err != nil {
		t.Fatal(err)
	}
	// stage 1: call 2 with the run input, tool 3, call 4 with the tool result; stage 5: call 6
	s.row(id, 1, nil, "stage", nil, nil, false)
	s.row(id, 2, p(int64(1)), "model_call", p(`[{"ref":"run.input"}]`), p(`{"role":"assistant","source":"model","tool_calls":[{"id":"t1","tool":"metrics.query"}]}`), true)
	s.row(id, 3, p(int64(1)), "tool_call", p(`{"q":"disk"}`), p(`{"used":"99%"}`), true)
	s.row(id, 4, p(int64(1)), "model_call", p(`[{"ref":"step","seq":3}]`), p(`{"role":"assistant","source":"model","text":"disk is full"}`), true)
	s.row(id, 5, nil, "stage", nil, nil, false)
	s.row(id, 6, p(int64(5)), "model_call", p(`[{"role":"user","source":"input","text":"x"}]`), p(`{}`), true)

	c, err := j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 4)
	if err != nil {
		t.Fatal(err)
	}
	if c.Instructions == nil || *c.Instructions != "You triage alerts." || !c.Partial || c.Dropped != 0 {
		t.Fatalf("context %+v", c)
	}
	if c.Input == nil || strings.Contains(*c.Input, canary) || !strings.Contains(*c.Input, "disk full") || c.InputTruncated {
		t.Fatalf("the run input is masked and shown: %v", c.Input)
	}
	if len(c.Calls) != 2 || c.Calls[0].Seq != 2 || c.Calls[1].Seq != 4 {
		t.Fatalf("calls of the same attempt of the stage: %+v", c.Calls)
	}
	var msgs []map[string]any
	if err := json.Unmarshal([]byte(*c.Calls[1].Input), &msgs); err != nil || len(msgs) != 1 ||
		msgs[0]["role"] != "tool" || msgs[0]["text"] != `{"used":"99%"}` || msgs[0]["seq"] != 3.0 {
		t.Fatalf("the tool result is put in place of its reference: %s %v", *c.Calls[1].Input, err)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'journal.context' AND actor_token = 'ops' AND target = $1`,
		id+"/4").Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit %d %v", audits, err)
	}

	// the call of another stage sees only its own attempt; the input follows the first call of its row
	if c, err = j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 6); err != nil || len(c.Calls) != 1 || c.Calls[0].Seq != 6 {
		t.Fatalf("stage 5: %+v %v", c, err)
	}
	if _, err := j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 3); !errors.Is(err, journal.ErrNotModelCall) {
		t.Fatalf("a tool call has no context: %v", err)
	}
	if _, err := j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 99); !errors.Is(err, journal.ErrStepNotFound) {
		t.Fatalf("no step: %v", err)
	}

	// the input is clipped by MaxBody after masking
	if _, err := s.pool.Exec(ctx, `UPDATE runs SET input = to_jsonb(repeat('a', 5000)) WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if c, err = j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 4); err != nil || c.Input == nil || len(*c.Input) > 1024 || !c.InputTruncated {
		t.Fatalf("clipped input: %v %v", c.InputTruncated, err)
	}

	// the body of the first call is gone by age: the input is not shown
	if _, err := s.pool.Exec(ctx, `DELETE FROM run_step_bodies WHERE run_id = $1::uuid AND seq = 2`, id); err != nil {
		t.Fatal(err)
	}
	if c, err = j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 4); err != nil || c.Input != nil {
		t.Fatalf("input after the first body expired: %v %v", c.Input, err)
	}
	// with no instructions left the field is null
	if _, err := s.pool.Exec(ctx, `DELETE FROM run_instructions`); err != nil {
		t.Fatal(err)
	}
	if c, err = j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 4); err != nil || c.Instructions != nil {
		t.Fatalf("instructions after their days: %v %v", c.Instructions, err)
	}
}

// Over 2 MB the oldest calls go; the chosen call stays, its beginning cut when it alone is over.
func TestCallContextLimit(t *testing.T) {
	s := newStand(t, journal.Options{})
	ctx := tenant.Background()
	id := s.add(run{})
	mb := func(n float64) *string { return p(strings.Repeat("x", int(n*(1<<20)))) }
	s.row(id, 1, nil, "stage", nil, nil, false)
	s.row(id, 2, p(int64(1)), "model_call", mb(0.5), nil, true)
	s.row(id, 3, p(int64(1)), "model_call", mb(1.2), nil, true)
	s.row(id, 4, p(int64(1)), "model_call", mb(0.7), nil, true)
	s.row(id, 5, p(int64(1)), "model_call", p("new"+strings.Repeat("y", 3<<20)), nil, true)

	c, err := s.j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 4)
	if err != nil {
		t.Fatal(err)
	}
	// 0.7 + 1.2 MB fit, 0.5 more does not: the oldest call goes
	if c.Dropped != 1 || len(c.Calls) != 2 || c.Calls[0].Seq != 3 || c.Calls[1].Seq != 4 || c.Calls[1].Truncated {
		t.Fatalf("dropped %d, kept %+v", c.Dropped, len(c.Calls))
	}

	c, err = s.j.For(everything).Context(ctx, audit.Actor{Name: "ops"}, id, 5)
	if err != nil {
		t.Fatal(err)
	}
	last := c.Calls[len(c.Calls)-1]
	if len(c.Calls) != 1 || c.Dropped != 3 || !last.Truncated || len(*last.Input) > 2<<20 || strings.HasPrefix(*last.Input, "new") {
		t.Fatalf("a call over 2 MB alone: kept %d, dropped %d, truncated %v, %d bytes", len(c.Calls), c.Dropped, last.Truncated, len(*last.Input))
	}
}
