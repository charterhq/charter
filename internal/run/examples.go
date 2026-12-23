package run

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ExamplesOf is a package whose cases people try, with whose accesses a trial of it reads.
type ExamplesOf struct {
	// Object is the draft, or Version the version that works now: one of them.
	Object, Version uuid.UUID
	Files           []PublishFile
	// Digest is of the files of a draft as they are now (Trial.Digest); "" for a version.
	Digest string
	// Owner is the only one who starts a trial and reads what it gave.
	Owner uuid.UUID
}

// ErrNoFiles means the version was stored before the core kept the files of packages.
var ErrNoFiles = errors.New("the files of this version are not kept")

// AgentExamples is the version of an agent that works now, with its files.
func (e *Engine) AgentExamples(ctx context.Context, agent string) (ExamplesOf, error) {
	cur, err := currentOf(ctx, e.pool, agent)
	if err != nil {
		return ExamplesOf{}, err
	}
	if !cur.HasFiles {
		return ExamplesOf{}, ErrNoFiles
	}
	x := ExamplesOf{Version: cur.ID}
	if err := e.pool.QueryRow(ctx, `SELECT coalesce(owner_id, '00000000-0000-0000-0000-000000000000') FROM agents
		WHERE name = $1 AND org_id = charter_org()`, agent).Scan(&x.Owner); err != nil {
		return x, err
	}
	x.Files, err = versionFiles(ctx, e.pool, cur.ID)
	return x, err
}

// DraftExamples is the package the draft of an object makes now.
func (e *Engine) DraftExamples(ctx context.Context, object string) (ExamplesOf, error) {
	id, err := uuid.Parse(object)
	if err != nil {
		return ExamplesOf{}, ErrObjectNotFound
	}
	d, err := e.DraftPackage(ctx, object)
	if err != nil {
		return ExamplesOf{}, err
	}
	return ExamplesOf{Object: id, Files: d.Files, Digest: filesDigest(d.Files), Owner: d.Creator}, nil
}

// LastTrials are the last trials of the cases of a package, by scenario and case. They show what was read with
// the accesses of the owner: only the owner gets them.
func (e *Engine) LastTrials(ctx context.Context, x ExamplesOf) (map[[2]string]Trial, error) {
	rows, err := e.pool.Query(ctx, `SELECT DISTINCT ON (scenario, case_id) id FROM trials
		WHERE org_id = charter_org() AND case_id <> '' AND by_account = $3
		  AND CASE WHEN $1::uuid IS NOT NULL THEN object_id = $1 ELSE version_id = $2 END
		ORDER BY scenario, case_id, created_at DESC`, orNull(x.Object), orNull(x.Version), x.Owner)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	out := map[[2]string]Trial{}
	for _, id := range ids {
		t, err := e.GetTrial(ctx, id)
		if errors.Is(err, ErrNoTrial) {
			continue // its time was up meanwhile
		}
		if err != nil {
			return nil, err
		}
		out[[2]string{t.Scenario, t.Case}] = t
	}
	return out, nil
}

// TryCase starts a trial of a case, or gives the one of the same case that has not ended: a second press
// does not spend the model twice.
func (e *Engine) TryCase(ctx context.Context, r TrialRequest) (id uuid.UUID, err error) {
	err = pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		of := r.Object
		if of == uuid.Nil {
			of = r.Version
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "trial:"+of.String()+":"+r.Scenario+":"+r.Case); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM trials WHERE org_id = charter_org() AND coalesce(object_id, version_id) = $1 AND scenario = $2 AND case_id = $3 AND input_digest = $6
			AND by_account = $4 AND (state = 'queued' OR state = 'running' AND started_at > $5) LIMIT 1`,
			of, r.Scenario, r.Case, r.By, e.now().Add(-trialTimeout), inputDigest(e.keptInput(ctx, r.Input))).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		id, err = e.StartTrial(ctx, tx, r)
		return err
	})
	return id, err
}
