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

// runSeen is the condition on run r for a scope, as access.AgentNameSeen: $1 the organization (NULL
// when the scope sees everything), $2 the owners (NULL for the platform: every agent of the
// organization).
const runSeen = `($1::uuid IS NULL OR r.agent IN (SELECT name FROM agents WHERE org_id = $1::uuid AND ($2::uuid[] IS NULL OR owner_id = ANY($2::uuid[]))))`

func scopeArgs(scope access.Scope) (any, any) {
	if scope.Everything() {
		return nil, nil
	}
	if scope.Platform() {
		return scope.Org(), nil
	}
	owners := scope.Owners()
	if owners == nil {
		owners = []uuid.UUID{}
	}
	return scope.Org(), owners
}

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
	org, owners := scopeArgs(scope)
	rows, err := e.pool.Query(ctx, `
		SELECT r.id, r.agent, r.scenario, r.connection, r.state, r.status, r.object_key, r.error, r.received_at, r.finished_at
		FROM runs r WHERE `+runSeen+` AND ($3 = '' OR r.agent = $3) AND ($4 = '' OR r.status = $4)
		ORDER BY r.received_at DESC LIMIT $5`, org, owners, agent, status, limit)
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
// handed in.
func (e *Engine) RunDoc(ctx context.Context, scope access.Scope, id uuid.UUID) (json.RawMessage, error) {
	org, owners := scopeArgs(scope)
	// usage is what the columns of the run sum up, in the shape of driver.Usage
	var u driver.Usage
	err := e.pool.QueryRow(ctx, `
		SELECT tokens_in, tokens_out, tokens_cached, tokens_reasoning, tool_calls, tool_errors, cost, cost_unknown,
		       model, provider, finish_reason
		FROM runs r WHERE r.id = $3 AND (`+runSeen+` OR $4 <> '' AND r.accepted_token = $4)`, org, owners, id, scope.Token()).Scan(&u.InputTokens, &u.OutputTokens, &u.CachedTokens,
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
	err = e.pool.QueryRow(ctx, `
		SELECT jsonb_build_object(
			'id', r.id, 'agent', r.agent, 'version', v.version, 'scenario', r.scenario, 'connection', r.connection,
			'state', r.state, 'status', r.status, 'envelope', r.envelope, 'output', r.output, 'usage', $2::jsonb,
			'error', r.error, 'received_at', r.received_at, 'started_at', r.started_at, 'finished_at', r.finished_at,
			'steps', coalesce((SELECT jsonb_agg(jsonb_build_object('state', s.state, 'attempt', s.attempt,
				'outcome', s.outcome, 'started_at', s.started_at, 'finished_at', s.finished_at) ORDER BY s.seq)
				FROM run_steps s WHERE s.run_id = r.id AND s.kind = 'stage' AND s.outcome IS NOT NULL), '[]'::jsonb),
			'waits', coalesce((SELECT jsonb_agg(jsonb_build_object('id', w.id, 'kind', w.kind, 'state', w.state,
				'deadline', w.deadline, 'resolved_by', w.resolved_by)) FROM waits w WHERE w.run_id = r.id), '[]'::jsonb))
		FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE r.id = $1`, id, usage).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	return doc, err
}

// RunVisible says whether the scope sees run id: ErrRunNotFound when not. Rights come before the
// state of the run: a finished run of someone else is not found, not finished.
func (e *Engine) RunVisible(ctx context.Context, scope access.Scope, id uuid.UUID) error {
	org, owners := scopeArgs(scope)
	var ok bool
	err := e.pool.QueryRow(ctx, `SELECT true FROM runs r WHERE r.id = $3 AND `+runSeen, org, owners, id).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRunNotFound
	}
	return err
}
