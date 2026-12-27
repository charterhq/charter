package run

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/driver"
)

// SetStepWriteHook runs f before each write of a step and before counting the steps of a run; an
// error from f fails that write. Set it before Start.
func SetStepWriteHook(e *Engine, f func(context.Context) error) { e.stepWriteHook = f }

// SetBeforeCallClose runs f before a call of the model closes and before a closed call is inserted.
// Set it before Start.
func SetBeforeCallClose(e *Engine, f func()) { e.callCloseHook = f }

// LateWrites runs the statements of the writer of steps that may come after the stage closed: the
// close of the call callSeq, the insert of a closed call and the insert of a started step under the
// stage parent.
func LateWrites(ctx context.Context, pool *pgxpool.Pool, runID uuid.UUID, parent, callSeq int64, u driver.Usage) error {
	if err := closeCall(ctx, pool, runID, callSeq, stepOK, "", u, time.Time{}); err != nil {
		return err
	}
	if err := insertClosedCall(ctx, pool, runID, parent, stepOK, "", u, time.Time{}); err != nil {
		return err
	}
	_, err := insertStarted(ctx, pool, runID, parent, kindToolCall, "late.tool", time.Time{})
	return err
}

// SetOutcomeForTest records a result of run id from source in a transaction of its own.
func SetOutcomeForTest(ctx context.Context, pool *pgxpool.Pool, id string, o Outcome, source string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return setOutcome(ctx, tx, uuid.MustParse(id), o, source) })
}

// PoolForTest is the pool of the engine.
func PoolForTest(e *Engine) *pgxpool.Pool { return e.pool }

// KeepCanaries writes the baselines of a confirmed publication.
var KeepCanaries = keepCanaries

// InAgentOrg is the organization a message without a caller works in.
func InAgentOrg(pool *pgxpool.Pool, ctx context.Context, agent, connection string) (context.Context, error) {
	return (&Engine{pool: pool}).inAgentOrg(ctx, agent, connection)
}

// CatalogText is the catalog as the model reads it.
func CatalogText(c Catalog) string { return catalogText(c) }

// HandSystems gives the connections of a draft to the agent it was published as.
func HandSystems(ctx context.Context, e *Engine, tx pgx.Tx, object uuid.UUID, result json.RawMessage) error {
	return e.handSystems(ctx, tx, object, result)
}

// SetPause holds the steps of an engine at the points "begun" and "done" of a stage.
func SetPause(e *Engine, f func(state, point string)) { e.pauseHook = f }

// FillDocs are the documents of the core as a step that works on input sees them.
func (e *Engine) FillDocs(ctx context.Context, docs []Doc, input json.RawMessage) ([]Doc, error) {
	return e.fillDocs(ctx, docs, "", catalogArea{}, input)
}

// The stored plan of a run, for the tests with a database.
type ChangeRow = changeRow

var (
	WritePlan = writePlan
	ReadPlan  = readPlan
	SavePlan  = savePlan
	PlanOf    = planOf
	ChangeID  = changeID
	States    = states
)
