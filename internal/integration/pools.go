package integration

import (
	"context"
	"slices"
)

// ScriptRef is the ref of package scripts: a function script.<name> is run by a runner, never by an MCP
// server or the gateway.
const ScriptRef = "script"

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

	// service are the agents of the service account in a snapshot: "*" lets in only them (rule of 016).
	service map[string]bool
}

// Admits says whether the pool takes calls of the agent: by its name, or by "*" an agent of the service
// account.
func (p *Pool) Admits(agent string) bool {
	if slices.Contains(p.Agents, agent) {
		return true
	}
	return p.AnyAgent && (p.service == nil || p.service[agent])
}

// PoolsOf are the names of the pools that take calls of the agent.
func (s *Snapshot) PoolsOf(agent string) []string {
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
