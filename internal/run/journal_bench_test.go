package run_test

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// SC-004: how much writing the steps of a run costs. 200 runs one after another, three series; a run
// is three model calls and five tool calls of the stub with their pauses, and the delivery of the
// answer to the stub chat: nine substeps. Compare the medians with the
// same test on the core before the journal (spec 004, research R21). SC004_QUICK=1 runs one series
// of 40 to compare changes quickly.
//
//	CHARTER_BENCH=1 CHARTER_TEST_DATABASE_URL=... go test -run SC004 -timeout 30m ./internal/run
func TestSC004Bench(t *testing.T) {
	if os.Getenv("CHARTER_BENCH") == "" {
		t.Skip("CHARTER_BENCH is not set")
	}
	runs, last := 200, 3
	if os.Getenv("SC004_QUICK") != "" {
		runs, last = 40, 1
	}
	for series := 1; series <= last; series++ {
		pool := newDB(t)
		scn := advise
		scn.Instructions = strings.Repeat("Triage alerts of the SRE team: say whether the alert is noise. ", 40)
		applyAgent(t, pool, scn)
		steps := make([][]driver.StepEvent, runs)
		for i := range steps {
			steps[i] = sc004Events()
		}
		model := &stub.Model{Outputs: []string{`{"verdict":"noise"}`}, Steps: steps, Pause: sc004Pause}
		drv, _, _, _ := stub.Set(model)
		drv.Journal = nil
		eng := startWith(t, pool, drv, nil)
		ctx := tenant.Background()
		for i := range runs {
			id, _, err := eng.Accept(ctx, "alert-triage", "triage", envelope(fmt.Sprintf("s%d-%d", series, i), fmt.Sprintf("o%d", i)))
			if err != nil {
				t.Fatal(err)
			}
			if status := waitDone(t, pool, id); status != run.StatusOK {
				t.Fatalf("status %s", status)
			}
		}
		rows, err := pool.Query(ctx, `SELECT extract(epoch FROM finished_at - started_at) * 1000 FROM runs`)
		if err != nil {
			t.Fatal(err)
		}
		var ms []float64
		for rows.Next() {
			var v float64
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			ms = append(ms, v)
		}
		rows.Close()
		sort.Float64s(ms)
		dropped := 0
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('journal_events') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists { // the core before the journal has no events: nothing is dropped there
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM journal_events WHERE kind = 'step.dropped'`).Scan(&dropped); err != nil {
				t.Fatal(err)
			}
		}
		// sizes on disk (bodies are compressed by TOAST) and the raw size of the kept text
		var bodies, instructions, raw int64
		if exists {
			if err := pool.QueryRow(ctx, `SELECT pg_total_relation_size('run_step_bodies'), pg_total_relation_size('run_instructions'),
				(SELECT coalesce(sum(octet_length(coalesce(input, '')) + octet_length(coalesce(output, ''))), 0) FROM run_step_bodies)`).
				Scan(&bodies, &instructions, &raw); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("SC004 series=%d median_ms=%.1f dropped=%d runs=%d bodies_disk=%d bodies_raw=%d instructions_disk=%d", series, ms[len(ms)/2],
			dropped, runs, bodies, raw, instructions)
	}
}
