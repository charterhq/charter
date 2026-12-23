package integration

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PublishedAgent is the latest published version of an agent, as far as tools go.
type PublishedAgent struct {
	Name      string
	Version   string
	Scenarios []PublishedScenario
	// Systems are what the package describes itself.
	Systems OwnSystems
}

// PublishedScenario is what a scenario declares: tools for the model, an action, and whether the
// action waits for a person.
type PublishedScenario struct {
	Name     string
	Tools    []string
	Action   string
	Autonomy string
	Approval bool
	// Integrated are the package scripts of the scenario that read through an integration (spec 019): they
	// run in the pool of generated code, not in the pools of the agent.
	Integrated []string
}

// Acts says whether the scenario calls its action.
func (s PublishedScenario) Acts() bool {
	return s.Action != "" && !strings.HasPrefix(s.Action, "@") && (s.Autonomy == "act" || s.Approval || strings.HasPrefix(s.Name, "@transition/"))
}

// Refs are the refs an agent declares, in its scenarios and actions.
func (a PublishedAgent) Refs() []string {
	var out []string
	for _, s := range a.Scenarios {
		for _, t := range append(slices.Clone(s.Tools), s.Action) {
			if t == "" || strings.HasPrefix(t, "@") || strings.HasPrefix(t, ScriptRef+".") {
				continue // a package script is run by a runner, no server serves it
			}
			if ref, _ := SplitTool(t); !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	sort.Strings(out)
	return out
}

// DecodeAgent reads the tools of a stored package.
func DecodeAgent(name, version string, pkg []byte) (PublishedAgent, error) {
	var p struct {
		Scenarios map[string]struct {
			Tools      []string        `json:"tools"`
			Action     string          `json:"action"`
			Autonomy   string          `json:"autonomy"`
			Approval   json.RawMessage `json:"approval"`
			Transition json.RawMessage `json:"transition"`
			Functions  []struct {
				Name        string `json:"name"`
				Integration string `json:"integration"`
			} `json:"functions"`
		} `json:"scenarios"`
		Systems OwnSystems `json:"systems"`
	}
	if err := json.Unmarshal(pkg, &p); err != nil {
		return PublishedAgent{}, err
	}
	a := PublishedAgent{Name: name, Version: version, Systems: p.Systems}
	for n, s := range p.Scenarios {
		ps := PublishedScenario{Name: n, Tools: s.Tools, Action: s.Action, Autonomy: s.Autonomy,
			Approval: len(s.Approval) > 0 && string(s.Approval) != "null"}
		for _, f := range s.Functions {
			if f.Integration != "" {
				ps.Integrated = append(ps.Integrated, f.Name)
			}
		}
		a.Scenarios = append(a.Scenarios, ps)
	}
	sort.Slice(a.Scenarios, func(i, j int) bool { return a.Scenarios[i].Name < a.Scenarios[j].Name })
	return a, nil
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PublishedAgents reads the latest published version of every agent.
func PublishedAgents(ctx context.Context, q querier) ([]PublishedAgent, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (agent) agent, version, package FROM agent_versions
		WHERE applied_at IS NOT NULL ORDER BY agent, applied_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublishedAgent
	for rows.Next() {
		var name, version string
		var raw []byte
		if err := rows.Scan(&name, &version, &raw); err != nil {
			return nil, err
		}
		a, err := DecodeAgent(name, version, raw)
		if err != nil {
			continue // a package the core cannot read declares nothing it could use either
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PackageRefs are the refs the agents declare: part of the naming set.
func PackageRefs(agents []PublishedAgent) []string {
	var out []string
	for _, a := range agents {
		for _, r := range a.Refs() {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	sort.Strings(out)
	return out
}
