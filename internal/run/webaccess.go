package run

import (
	"context"
	"encoding/json"
	"slices"
)

// WebAccess is who sees an agent in the chat of the UI besides its owner and the administrators (spec 036):
// VisibleTo opens it, and the users and groups of a source, when it names any, narrow that.
type WebAccess struct {
	VisibleTo string `json:"visible_to"`
	// Sources are where people of the UI talk to it; none – the agent has no chat here.
	Sources []WebSource `json:"sources"`
	// Live says that a connection with such a source was granted: until then nobody but the owner sees the agent.
	Live bool `json:"live"`
}

// WebSource is a web message source of a connection and whom it names; nobody named is everybody let in.
type WebSource struct {
	Connection string   `json:"connection"`
	Source     string   `json:"source"`
	Users      []string `json:"users"`
	Groups     []string `json:"groups"`
}

func webSourcesOf(p Package, connection string) []WebSource {
	c := p.Connections[connection]
	var out []WebSource
	for _, src := range webSources(p, c) {
		out = append(out, WebSource{Connection: connection, Source: src, Users: sortedCopy(c.Triggers[src].Users), Groups: sortedCopy(c.Triggers[src].Groups)})
	}
	return out
}

// WebAccess reads who sees the agent, by the version each connection runs on.
func (e *Engine) WebAccess(ctx context.Context, agent string) (WebAccess, error) {
	out := WebAccess{Sources: []WebSource{}}
	var err error
	if out.VisibleTo, err = seenByOf(ctx, e.pool, agent); err != nil {
		return out, err
	}
	conns, err := connectionVersionsOf(ctx, e.pool, []string{agent}, e.log.Warn)
	if err != nil {
		return out, err
	}
	for _, c := range conns[agent] {
		sources := webSourcesOf(c.cv.Package, c.connection)
		out.Sources = append(out.Sources, sources...)
		out.Live = out.Live || len(sources) > 0 && c.cv.Mode != EffUngranted
	}
	return out, nil
}

// PublishAccess is who will see the agent once the stored package is published: a new one its owner alone.
func PublishAccess(ctx context.Context, q Querier, agent string, exists bool, stored json.RawMessage) (*WebAccess, error) {
	var p Package
	if err := json.Unmarshal(stored, &p); err != nil {
		return nil, err
	}
	out := WebAccess{VisibleTo: SeenByOwner, Sources: []WebSource{}}
	for _, name := range sortedNames(p.Connections) {
		out.Sources = slices.Concat(out.Sources, webSourcesOf(p, name))
	}
	if exists {
		var err error
		if out.VisibleTo, err = seenByOf(ctx, q, agent); err != nil {
			return nil, err
		}
	}
	return &out, nil
}
