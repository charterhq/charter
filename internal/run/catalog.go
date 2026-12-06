package run

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The catalog says what this installation can run: how an agent starts, which model and data classes
// it may take, where it answers and which agents already work. An agent that designs agents reads it
// as knowledge ({builtin: catalog}); templates of checks and views read it as .catalog. It names
// kinds and agents, never addresses, settings, models, accounts or channel ids.

// CatalogBase is what the catalog takes from the settings of the installation; the rest comes from the registry.
type CatalogBase struct {
	// Receivers are the webhook formats besides raw and web.
	Receivers []string
	// ModelClasses are the classes the installation maps; AnyModel – a default model serves every class.
	ModelClasses []string
	AnyModel     bool
	// Channels are the chat systems the core answers in.
	Channels []string
}

// Catalog is what the installation can run.
type Catalog struct {
	Launch      []CatalogLaunch `json:"launch"`
	Models      CatalogModels   `json:"models"`
	DataClasses []string        `json:"data_classes"`
	Channels    []string        `json:"channels"`
	// Tools are the tool sets agents may call; empty until the core lists the servers of the integrations
	// registry for the catalog.
	Tools  []string       `json:"tools"`
	Agents []CatalogAgent `json:"agents"`
	// Flat lists for has in templates.
	LaunchTypes []string `json:"launch_types"`
	AgentNames  []string `json:"agent_names"`
}

// CatalogLaunch is a way an agent starts and the receivers it takes.
type CatalogLaunch struct {
	Type      string   `json:"type"`
	Receivers []string `json:"receivers,omitempty"`
}

// CatalogModels are the model classes an agent may name.
type CatalogModels struct {
	Classes []string `json:"classes"`
	Any     bool     `json:"any"`
}

// CatalogAgent is an agent already published here.
type CatalogAgent struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Version     string              `json:"version"`
	Triggers    []string            `json:"triggers"`
	Connections []PublishConnection `json:"connections"`
}

// BuiltinDoc prefixes the path of a knowledge document the core writes: "@builtin/catalog".
const BuiltinDoc = "@builtin/"

// fillDocs writes the documents the core owns into the knowledge of a step; catalog overrides the
// catalog (an evaluation case brings its own).
func (e *Engine) fillDocs(ctx context.Context, docs []Doc, catalog string) ([]Doc, error) {
	out := make([]Doc, 0, len(docs))
	for _, d := range docs {
		if d.Path == BuiltinDoc+"catalog" {
			if catalog == "" {
				c, err := e.Catalog(ctx)
				if err != nil {
					return nil, err
				}
				catalog = catalogText(c)
			}
			d = Doc{Path: "catalog", Text: catalog}
		}
		out = append(out, d)
	}
	return out, nil
}

// dataClasses are the data classes of the package format.
var dataClasses = []string{"public", "internal", "confidential", "personal"}

// Catalog reads what the installation can run now.
func (e *Engine) Catalog(ctx context.Context) (Catalog, error) {
	b := e.catalog
	c := Catalog{
		Launch: []CatalogLaunch{
			{Type: "event", Receivers: append([]string{"raw"}, b.Receivers...)},
			{Type: "schedule"}, {Type: "message", Receivers: append([]string{ReceiverWeb}, b.Channels...)}, {Type: "call"}, {Type: TriggerObject},
		},
		Models: CatalogModels{Classes: append([]string{}, b.ModelClasses...), Any: b.AnyModel}, DataClasses: dataClasses,
		Channels: append([]string{}, b.Channels...), Tools: []string{}, Agents: []CatalogAgent{}, LaunchTypes: []string{}, AgentNames: []string{},
	}
	for _, l := range c.Launch {
		c.LaunchTypes = append(c.LaunchTypes, l.Type)
	}
	rows, err := e.pool.Query(ctx, `
		SELECT DISTINCT ON (agent) agent, version, package FROM agent_versions
		WHERE applied_at IS NOT NULL ORDER BY agent, applied_at DESC`)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, version string
		var raw []byte
		if err := rows.Scan(&name, &version, &raw); err != nil {
			return c, err
		}
		var p struct {
			Agent struct {
				Spec struct {
					Description string `json:"description"`
				} `json:"spec"`
			} `json:"agent"`
			Scenarios   map[string]Scenario   `json:"scenarios"`
			Connections map[string]Connection `json:"connections"`
		}
		_ = json.Unmarshal(raw, &p)
		a := CatalogAgent{Name: name, Description: p.Agent.Spec.Description, Version: version, Triggers: []string{}, Connections: []PublishConnection{}}
		for sn, s := range p.Scenarios {
			if strings.HasPrefix(sn, "@") {
				continue
			}
			for _, t := range s.Triggers {
				a.Triggers = append(a.Triggers, t.Type+":"+t.Source)
			}
		}
		sort.Strings(a.Triggers)
		for cn, conn := range p.Connections {
			a.Connections = append(a.Connections, PublishConnection{Name: cn, Status: conn.Status})
		}
		sort.Slice(a.Connections, func(i, j int) bool { return a.Connections[i].Name < a.Connections[j].Name })
		c.Agents = append(c.Agents, a)
		c.AgentNames = append(c.AgentNames, name)
	}
	return c, rows.Err()
}

// catalogText is the catalog as a knowledge document for a model.
func catalogText(c Catalog) string {
	var s strings.Builder
	s.WriteString("# What this installation can run\n\nAnything a design needs that is not here is a gap, not a reason to refuse the agent.\n\n## How an agent starts\n\n")
	for _, l := range c.Launch {
		fmt.Fprintf(&s, "- `%s`", l.Type)
		if len(l.Receivers) > 0 {
			fmt.Fprintf(&s, " – receivers: %s", strings.Join(l.Receivers, ", "))
		}
		s.WriteString("\n")
	}
	s.WriteString("\n## Model and data classes\n\n")
	classes := strings.Join(c.Models.Classes, ", ")
	if c.Models.Any {
		classes += " (any other class runs on the default model)"
	}
	fmt.Fprintf(&s, "- models: %s\n- data: %s\n", classes, strings.Join(c.DataClasses, ", "))
	fmt.Fprintf(&s, "\n## Tools\n\n%s\n", orNone(c.Tools))
	s.WriteString("\n## Agents already working\n\n")
	if len(c.Agents) == 0 {
		s.WriteString("none\n")
	}
	for _, a := range c.Agents {
		fmt.Fprintf(&s, "- `%s` %s – %s; starts on %s\n", a.Name, a.Version, a.Description, orNone(a.Triggers))
	}
	return s.String()
}

func orNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}
