package integration

import (
	"context"
	"slices"

	"github.com/charterhq/charter/internal/access"
)

// ScriptRef is the ref of package scripts: a function script.<name> is run by a runner, never by an MCP
// server or the gateway.
const ScriptRef = "script"

// CoreRef is the ref of functions of the core the model calls (charter.trial): no server serves it.
const CoreRef = "charter"

// FileScripts is the scripts section of the integrations file.
type FileScripts struct {
	Pools []FilePool `yaml:"pools"`
}

// FilePool is a pool of script runners in the file.
type FilePool struct {
	Name   string `yaml:"name"`
	Agents Agents `yaml:"agents"`
}

// Pool is a pool of script runners: the runners connected with its token take calls of its agents.
type Pool struct {
	Name     string   `json:"name"`
	Owner    string   `json:"owner"`
	AnyAgent bool     `json:"any_agent"`
	Agents   []string `json:"agents"`

	// Generated: the pool owners.generated_pool names – it runs functions of integrations of any agent and
	// nothing else (spec 019).
	Generated bool `json:"generated,omitempty"`

	// service are the agents of the service account in a snapshot: "*" lets in only them (rule of 016).
	service map[string]bool
}

// Admits says whether the pool takes calls of ordinary functions of the agent: by its name, or by "*" an
// agent of the service account. The pool of generated code takes none.
func (p *Pool) Admits(k access.AgentKey) bool {
	if p.Generated || !k.Default() {
		return false
	}
	if slices.Contains(p.Agents, k.Name) {
		return true
	}
	return p.AnyAgent && (p.service == nil || p.service[k.Name])
}

// PoolsOfFunction are the names of the pools that take a call of a function of the agent. A function of
// an integration goes only to the pool of generated code, which takes any agent; without that pool a
// function people wrote goes to the pools of the agent. Code a model wrote (generated) runs only in the
// pool of generated code and only as a function of an integration. An ordinary function never goes to
// the pool of generated code.
func (s *Snapshot) PoolsOfFunction(agent access.AgentKey, integration, generated bool) []string {
	if s == nil {
		return nil
	}
	if integration {
		if p := s.GeneratedPool(); p != nil {
			return []string{p.Name}
		}
	}
	if generated {
		return nil
	}
	return s.PoolsOf(agent)
}

// GeneratedPool is the pool owners.generated_pool names; nil – code a model wrote does not run here.
func (s *Snapshot) GeneratedPool() *Pool {
	if s == nil {
		return nil
	}
	if p := s.Pools[s.Owners.GeneratedPool]; p != nil && p.Generated {
		return p
	}
	return nil
}

// PoolsOf are the names of the pools that take calls of ordinary functions of the agent.
func (s *Snapshot) PoolsOf(agent access.AgentKey) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, p := range s.Pools {
		if p.Admits(agent) {
			out = append(out, p.Name)
		}
	}
	slices.Sort(out)
	return out
}

func loadPools(ctx context.Context, q querier, service map[string]bool) (map[string]*Pool, error) {
	rows, err := q.Query(ctx, `SELECT name, owner, agents FROM script_pools ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Pool{}
	for rows.Next() {
		var p Pool
		var agents []string
		if err := rows.Scan(&p.Name, &p.Owner, &agents); err != nil {
			return nil, err
		}
		if agents == nil {
			p.AnyAgent = true
		} else {
			p.Agents = agents
		}
		p.service = service
		out[p.Name] = &p
	}
	return out, rows.Err()
}
