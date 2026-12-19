package tools

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Backend is a client of one MCP server; drivers/mcp implements it on internal/driver types only.
type Backend interface {
	// List lists the functions of the server with the key of the agent ("" agent: the shared key).
	List(ctx context.Context, agent string) ([]driver.ToolDef, error)
	// Call calls a function by its name on the server: the raw answer, not clipped. ErrNotSent when
	// nothing left the core or the server refused the key; a JSON-RPC error of the server is a ToolError.
	Call(ctx context.Context, agent, function string, args json.RawMessage) (json.RawMessage, error)
	Close() error
}

// BackendFactory builds a client of a server of the snapshot; header gives the key of a request.
type BackendFactory func(srv *integration.Server, header integration.HeaderFunc) (Backend, error)

// backends keeps one client per server while its address and auth stay the same.
type backends struct {
	mu   sync.Mutex
	byNm map[string]backendEntry
}

type backendEntry struct {
	b  Backend
	fp string
}

func fingerprint(srv *integration.Server) string {
	b, _ := json.Marshal(struct {
		URL  string
		Auth integration.Auth
		Max  int
	}{srv.URL, srv.Auth, srv.MaxResultBytes})
	return string(b)
}

func (g *Guard) backend(srv *integration.Server) (Backend, error) {
	g.bk.mu.Lock()
	defer g.bk.mu.Unlock()
	fp := fingerprint(srv)
	if e, ok := g.bk.byNm[srv.Name]; ok {
		if e.fp == fp {
			return e.b, nil
		}
		_ = e.b.Close()
		delete(g.bk.byNm, srv.Name)
	}
	name := srv.Name
	header := func(ctx context.Context, agent string) (string, string, string, error) {
		snap := g.snapshot()
		cur, ok := snap.Servers[name]
		if !ok {
			return "", "", "", driver.ErrNotSent
		}
		k, err := snap.KeyOf(ctx, g.cfg.Store, cur, agent)
		return k.Name, k.Value, k.Origin, err
	}
	b, err := g.cfg.Backends(srv, header)
	if err != nil {
		return nil, err
	}
	g.bk.byNm[srv.Name] = backendEntry{b: b, fp: fp}
	return b, nil
}

// listCache keeps the list of a server per agent for list_ttl.
type listCache struct {
	mu sync.Mutex
	m  map[listKey]listEntry
}

type listKey struct{ server, agent, fp string }

type listEntry struct {
	defs []driver.ToolDef
	at   time.Time
}

func (g *Guard) list(ctx context.Context, srv *integration.Server, agent string) ([]driver.ToolDef, error) {
	k := listKey{srv.Name, agent, fingerprint(srv)}
	g.lists.mu.Lock()
	e, ok := g.lists.m[k]
	g.lists.mu.Unlock()
	if ok && g.now().Sub(e.at) < srv.ListTTL {
		return e.defs, nil
	}
	b, err := g.backend(srv)
	if err != nil {
		return nil, err
	}
	defs, err := b.List(ctx, agent)
	if err != nil {
		return nil, err
	}
	g.lists.mu.Lock()
	g.lists.m[k] = listEntry{defs: defs, at: g.now()}
	g.lists.mu.Unlock()
	return defs, nil
}
