package run

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/tenant"
)

// Canaries of published integrations (spec 019, S3): a tick on the River leader once a minute takes the
// integrations whose canaries are due and queues a job for each; the job runs them (Trials.Canary).
const (
	canaryInterval = time.Minute
	// canaryLease moves a taken row forward until its job writes the real next time: a tick does not queue
	// an integration again while its canaries run.
	canaryLease = 10 * time.Minute
	// canaryBatch bounds the integrations one tick queues; the next tick takes the rest.
	canaryBatch = 500
)

type canaryTickArgs struct{}

func (canaryTickArgs) Kind() string { return "charter_canary_tick" }

// InsertOpts: a failed tick is not retried, the next one takes what is due.
func (canaryTickArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

type canaryTickWorker struct {
	river.WorkerDefaults[canaryTickArgs]
	e *Engine
}

func (w *canaryTickWorker) Work(ctx context.Context, _ *river.Job[canaryTickArgs]) error {
	_, err := w.e.CanaryTick(ctx)
	return err
}

type canaryArgs struct {
	Agent       string    `json:"agent"`
	Integration string    `json:"integration"`
	Org         uuid.UUID `json:"org"`
}

func (canaryArgs) Kind() string { return "charter_canary" }

// InsertOpts: one job per integration at a time; a failed run waits for its next time.
func (canaryArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}}
}

type canaryWorker struct {
	river.WorkerDefaults[canaryArgs]
	e *Engine
}

func (w *canaryWorker) Work(ctx context.Context, j *river.Job[canaryArgs]) error {
	if w.e.trials == nil {
		return nil
	}
	return w.e.trials.Canary(tenant.With(ctx, tenant.JobOrg(j.Args.Org)), j.Args.Agent, j.Args.Integration)
}

// CanaryTick queues a job for each integration whose canaries are due and says how many.
func (e *Engine) CanaryTick(ctx context.Context) (int, error) {
	if e.trials == nil {
		return 0, nil
	}
	ctx = tenant.System(ctx, tenant.Work) // canaries of every organization; each job runs in its own
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		UPDATE integration_canaries c SET next_at = now() + $1 * interval '1 second'
		FROM (SELECT agent, integration, org_id FROM integration_canaries WHERE next_at <= now()
		      ORDER BY next_at LIMIT $2 FOR UPDATE SKIP LOCKED) due
		WHERE c.agent = due.agent AND c.integration = due.integration AND c.org_id = due.org_id
		RETURNING c.agent, c.integration, c.org_id`, int64(canaryLease/time.Second), canaryBatch)
	if err != nil {
		return 0, err
	}
	var jobs []river.InsertManyParams
	for rows.Next() {
		var a canaryArgs
		if err := rows.Scan(&a.Agent, &a.Integration, &a.Org); err != nil {
			rows.Close()
			return 0, err
		}
		jobs = append(jobs, river.InsertManyParams{Args: a})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(jobs) > 0 {
		if _, err := e.client.InsertManyTx(ctx, tx, jobs); err != nil {
			return 0, err
		}
	}
	return len(jobs), tx.Commit(ctx)
}

// canaryBaseline is what the canaries of a function compare with: the shape of the sample people
// confirmed and the schema the package expects (trial.Baseline).
type canaryBaseline struct {
	Shape  json.RawMessage `json:"shape,omitempty"`
	Expect json.RawMessage `json:"expect,omitempty"`
}

// keepCanaries writes the baselines of the integrations people confirmed with a publication: the
// canaries of the new version run at once, a broken integration starts over. An integration without an
// access has no canary – the access goes first, and its canary row goes with it.
func keepCanaries(ctx context.Context, tx pgx.Tx, agent, version string, ins []PublishIntegration) error {
	bump := false
	for _, pi := range ins {
		if pi.Kind != "" {
			continue // a system has no canaries of its published version yet
		}
		base := map[string]canaryBaseline{}
		for _, s := range pi.Samples {
			base[s.Function] = canaryBaseline{Shape: s.Shape, Expect: pi.Expect[s.Function]}
		}
		for fn, ex := range pi.Expect {
			if _, ok := base[fn]; !ok {
				base[fn] = canaryBaseline{Expect: ex}
			}
		}
		b, _ := json.Marshal(base)
		var was bool
		err := tx.QueryRow(ctx, `SELECT broken FROM integration_canaries WHERE agent = $1 AND integration = $2`, agent, pi.Name).Scan(&was)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO integration_canaries (agent, integration, version, baseline, next_at)
			SELECT $1, $2, $3, $4, now() FROM integration_accesses WHERE agent = $1 AND integration = $2
			ON CONFLICT (agent, integration, org_id) DO UPDATE SET version = $3, baseline = $4, fails = 0, broken = false, ok = NULL,
				problems = '[]', checked_at = NULL, next_at = now()`, agent, pi.Name, version, b); err != nil {
			return err
		}
		bump = bump || was
	}
	if bump {
		_, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`)
		return err
	}
	return nil
}
