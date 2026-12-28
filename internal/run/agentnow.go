package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AgentNow is the published agent a draft changes, as it works now: facts of the core, for a model that is asked
// how the agent does and what comes next. What the files say is not enough for that: they know neither the grant nor
// the runs.
type AgentNow struct {
	DraftBase
	Connections []ConnectionNow `json:"connections,omitempty"`
	// LastRun is the last run that ended and counts; nil – there was none.
	LastRun *RunNow `json:"last_run,omitempty"`
}

// ConnectionNow is how a connection of the agent runs.
type ConnectionNow struct {
	Name string `json:"name"`
	// Mode is live, shadow, awaiting_grant or paused.
	Mode string `json:"mode"`
	// NextRun is when a schedule starts it next, with the zone of the installation.
	NextRun string `json:"next_run,omitempty"`
}

// RunNow is a run by its outcome. Why it failed is not said: the error may hold what the run read.
type RunNow struct {
	Scenario string `json:"scenario"`
	Version  string `json:"version"`
	Status   string `json:"status"`
	At       string `json:"at"`
}

const modePaused = "paused"

// agentNow reads the agent of a draft; nil for an object that is the draft of nothing.
func (e *Engine) agentNow(ctx context.Context, link *agentLink) (*AgentNow, error) {
	if link == nil {
		return nil, nil
	}
	out := &AgentNow{DraftBase: *link.named()}
	states, err := e.ConnectionStates(ctx, link.Agent)
	if err != nil {
		return nil, err
	}
	now := e.now().In(e.loc)
	for _, st := range states {
		c := ConnectionNow{Name: st.Name, Mode: ConnectionMode(st)}
		if c.Mode == "" {
			c.Mode = modePaused
			out.Connections = append(out.Connections, c)
			continue
		}
		cv, err := ConnectionVersion(ctx, e.pool, link.Agent, st.Name)
		if err != nil {
			return nil, err
		}
		var next time.Time
		for _, s := range cronsOf(link.Agent, connVersion{agent: link.Agent, connection: st.Name, cv: cv}.only(), e.loc, e.log.Warn) {
			if at := s.schedule.Next(now); !at.IsZero() && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
		if !next.IsZero() {
			c.NextRun = next.Format(time.RFC3339)
		}
		out.Connections = append(out.Connections, c)
	}
	var r RunNow
	var at time.Time
	err = e.pool.QueryRow(ctx, `SELECT r.scenario, v.version, r.status, coalesce(r.finished_at, r.received_at)
		FROM runs r JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE r.agent = $1 AND r.org_id = charter_org() AND r.state = 'done' AND r.status NOT IN ('cancelled', 'suspended', 'skipped')
		ORDER BY r.received_at DESC LIMIT 1`, link.Agent).Scan(&r.Scenario, &r.Version, &r.Status, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	r.At = at.In(e.loc).Format(time.RFC3339)
	out.LastRun = &r
	return out, nil
}

// baseProblems are what this core has against the version a draft stands on: an earlier release published it.
func (e *Engine) baseProblems(ctx context.Context, objectID string) ([]string, error) {
	_, w, err := e.draftOf(ctx, objectID)
	if err != nil || e.pkgs == nil {
		return nil, err
	}
	var pe *PublishError
	if errors.As(e.pkgs.Check(ctx, w.base, uuid.Nil), &pe) {
		return pe.Problems, nil
	}
	return nil, nil
}

// draftHolds says why the draft of a published agent cannot be published now: what @publish itself would refuse.
func (e *Engine) draftHolds(ctx context.Context, objectID string) ([]string, error) {
	d, err := e.GetAgentDraft(ctx, objectID)
	if errors.Is(err, ErrNoDraft) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch {
	case d.Stale:
		return []string{fmt.Sprintf("version %s was published after %s, which the draft stands on: its changes are moved to it first", d.Current, d.Base)}, nil
	case len(d.Conflicts) > 0:
		return []string{"both the draft and version " + d.Base + " changed these files, decide each first: " + strings.Join(d.Conflicts, ", ")}, nil
	case len(d.Files) == 0 && len(d.Problems) == 0:
		out := []string{"nothing to publish: the draft changes nothing in version " + d.Base + ", which works already"}
		// said before the first change, not after it
		if ps, err := e.baseProblems(ctx, objectID); err != nil || len(ps) == 0 {
			return out, err
		} else if len(ps) > 0 {
			out = append(out, "a new version of this agent, whatever it changes, is published only when this is mended in it too, it was published before it was checked: "+strings.Join(ps, "; "))
		}
		return out, nil
	}
	return d.Problems, nil
}
