package run

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
)

// RunItem is a run in the list of GET /v1/runs.
type RunItem struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Scenario   string     `json:"scenario"`
	Connection string     `json:"connection"`
	State      string     `json:"state"`
	Status     string     `json:"status"`
	ObjectKey  string     `json:"object_key"`
	Error      string     `json:"error,omitempty"`
	ReceivedAt time.Time  `json:"received_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Runs is the latest runs the scope sees, newest first; agent and status narrow them.
func (e *Engine) Runs(ctx context.Context, scope access.Scope, agent, status string, limit int) ([]RunItem, error) {
	var a access.Args
	seen := access.RowSeen("r", a.Arg, scope)
	ag, st := a.Arg(agent), a.Arg(status)
	open := access.RunOpen("r", a.Arg, scope)
	rows, err := e.pool.Query(ctx, `
		SELECT r.id, r.agent, r.scenario, r.connection, r.state, r.status, r.object_key, CASE WHEN `+open+` THEN r.error ELSE '' END, r.received_at, r.finished_at
		FROM runs r WHERE `+seen+` AND (`+ag+` = '' OR r.agent = `+ag+`) AND (`+st+` = '' OR r.status = `+st+`)
		ORDER BY r.received_at DESC LIMIT `+a.Arg(limit), a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunItem{}
	for rows.Next() {
		var it RunItem
		if err := rows.Scan(&it.ID, &it.Agent, &it.Scenario, &it.Connection, &it.State, &it.Status, &it.ObjectKey,
			&it.Error, &it.ReceivedAt, &it.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RunDoc is a run with its usage, stages and waits, as GET /v1/runs/{id} gives it. A run out of the
// scope is ErrRunNotFound, the same as one that does not exist; a service token sees the runs it
// handed in. A run of a talk gives the envelope, the output and the error to the person of the talk only.
func (e *Engine) RunDoc(ctx context.Context, scope access.Scope, id uuid.UUID) (json.RawMessage, error) {
	// usage is what the columns of the run sum up, in the shape of driver.Usage
	var u driver.Usage
	a := access.Args{id, scope.Token()}
	err := e.pool.QueryRow(ctx, `
		SELECT tokens_in, tokens_out, tokens_cached, tokens_reasoning, tool_calls, tool_errors, cost, cost_unknown,
		       model, provider, finish_reason
		FROM runs r WHERE r.id = $1 AND (`+access.RowSeen("r", a.Arg, scope)+` OR $2 <> '' AND r.accepted_token = $2)`, a...).Scan(&u.InputTokens, &u.OutputTokens, &u.CachedTokens,
		&u.ReasoningTokens, &u.ToolCalls, &u.ToolErrors, &u.Cost, &u.CostUnknown, &u.Model, &u.Provider, &u.FinishReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	usage, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	var doc json.RawMessage
	b := access.Args{id, usage}
	own := access.RunOwn("r", b.Arg, scope)
	err = e.pool.QueryRow(ctx, `
		SELECT jsonb_build_object(
			'id', r.id, 'agent', r.agent, 'version', v.version, 'scenario', r.scenario, 'connection', r.connection,
			'state', r.state, 'status', r.status, 'envelope', CASE WHEN `+own+` THEN r.envelope END, 'output', CASE WHEN `+own+` THEN r.output END, 'usage', $2::jsonb,
			'error', CASE WHEN `+own+` THEN r.error ELSE '' END, 'received_at', r.received_at, 'started_at', r.started_at, 'finished_at', r.finished_at,
			'steps', coalesce((SELECT jsonb_agg(jsonb_build_object('state', s.state, 'attempt', s.attempt,
				'outcome', s.outcome, 'started_at', s.started_at, 'finished_at', s.finished_at) ORDER BY s.seq)
				FROM run_steps s WHERE s.run_id = r.id AND s.kind = 'stage' AND s.outcome IS NOT NULL), '[]'::jsonb),
			'waits', coalesce((SELECT jsonb_agg(jsonb_build_object('id', w.id, 'kind', w.kind, 'state', w.state,
				'deadline', w.deadline, 'resolved_by', w.resolved_by)) FROM waits w WHERE w.run_id = r.id), '[]'::jsonb))
		|| CASE WHEN EXISTS (SELECT 1 FROM drafts d WHERE d.run_id = r.id AND d.step IS NOT NULL) THEN jsonb_build_object(
			'changes_done', r.changes_done, 'changes_total', r.changes_total,
			'actions', (SELECT jsonb_agg(jsonb_build_object('id', d.step, 'title', coalesce((SELECT a ->> 'title'
					FROM jsonb_array_elements(v.package -> 'scenarios' -> r.scenario -> 'actions') a WHERE a ->> 'id' = d.step), CASE WHEN d.step LIKE '~%' THEN coalesce(nullif(d.bound ->> 'function_title', ''), d.function) END, d.step),
				'by', CASE WHEN d.step LIKE '`+loopStep+`%' THEN 'model' ELSE 'list' END,
				'function', d.function, 'important', coalesce(d.important, false), 'needs', coalesce(d.needs, '[]'::jsonb), 'state', d.state, 'reason', coalesce(d.reason, ''),
				'detail', CASE WHEN `+own+` OR d.state <> 'refused' THEN coalesce(d.detail, '') ELSE '' END, 'args', CASE WHEN `+own+` THEN coalesce(d.sent, d.action) END, 'later', CASE WHEN `+own+` AND d.sent IS NULL THEN coalesce(d.refs, '[]'::jsonb) ELSE '[]'::jsonb END) ORDER BY d.idx NULLS FIRST, length(d.step), d.step)
				FROM drafts d WHERE d.run_id = r.id AND d.step IS NOT NULL)) ELSE '{}'::jsonb END
		FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE r.id = $1`, b...).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	return doc, err
}

// RunVisible says whether the scope sees run id: ErrRunNotFound when not. Rights come before the
// state of the run: a finished run of someone else is not found, not finished.
func (e *Engine) RunVisible(ctx context.Context, scope access.Scope, id uuid.UUID) error {
	a := access.Args{id}
	var ok bool
	err := e.pool.QueryRow(ctx, `SELECT true FROM runs r WHERE r.id = $1 AND `+access.RowSeen("r", a.Arg, scope), a...).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRunNotFound
	}
	return err
}
