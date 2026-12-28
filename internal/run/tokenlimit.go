package run

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
)

// Who set the limit of tokens a run came to.
const (
	limitPackage      = "package"
	limitInstallation = "installation"
)

// overBudget is what the journal keeps of a run its token limit stopped. At is what was read last: a function, or the
// sources the core gathered before the model; "" – nothing was, the input alone is too large.
type overBudget struct {
	Limit  int    `json:"limit"`
	By     string `json:"by"`
	Spent  int    `json:"spent"`
	Needed int    `json:"needed"`
	At     string `json:"at,omitempty"`
}

// tokenLimit is how many tokens a run of the scenario may take and who said so: the lesser of its package and of the
// installation, 0 – nobody did.
func (e *Engine) tokenLimit(scn Scenario) (int, string) {
	if e.maxTokens > 0 && (scn.MaxTokens <= 0 || e.maxTokens < scn.MaxTokens) {
		return e.maxTokens, limitInstallation
	}
	return scn.MaxTokens, limitPackage
}

// over tells of a run without room for the next call of its model; nil – the error is another one.
func (e *Engine) over(scn Scenario, err error) *overBudget {
	var b *driver.ErrBudget
	if !errors.As(err, &b) {
		return nil
	}
	_, by := e.tokenLimit(scn)
	at := b.After
	if at == "" && len(scn.Gather) > 0 {
		ids := make([]string, 0, len(scn.Gather))
		for _, s := range scn.Gather {
			ids = append(ids, s.ID)
		}
		at = "gather " + strings.Join(ids, ", ")
	}
	return &overBudget{Limit: b.Limit, By: by, Spent: b.Spent, Needed: b.Needed, At: at}
}

// stopped ends a run its limit stopped: nothing of it is done, and people are told.
func (e *Engine) stopped(r runRow, w *stepWriter, o overBudget, err error, usage driver.Usage) outcome {
	var b *driver.ErrBudget
	errors.As(err, &b)
	b.After = o.At
	return outcome{next: Recording, status: StatusBudgetExceeded, errText: b.Error(),
		apply: func(ctx context.Context, tx pgx.Tx) error {
			// first: the lock of the stage row comes before the lock of the run
			if err := e.reconcile(ctx, tx, r, w, usage, err); err != nil {
				return err
			}
			return e.writeEvent(ctx, tx, journalEvent{Kind: eventBudget, RunID: &r.ID, StepSeq: stageSeq(r), Agent: r.Agent, Scenario: r.Scenario, Data: o})
		}}
}

// budgetWords are for the people who wait for the answer: a template may say nothing of the reason.
const budgetWords = "There is no answer: the agent read more than its limit allows. The owner of the agent can ask for less at once or raise the limit."
