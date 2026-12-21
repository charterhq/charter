package tools

import (
	"context"
	"encoding/json"

	"github.com/charterhq/charter/internal/driver"
)

// For binds a scope: the handle a model driver gets in its step.
func (g *Guard) For(s driver.ToolScope) driver.ScopedTools { return scoped{g: g, s: s} }

type scoped struct {
	g *Guard
	s driver.ToolScope
}

func (s scoped) List(ctx context.Context) (driver.ToolList, error) { return s.g.List(ctx, s.s) }

func (s scoped) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	sc := s.s
	sc.Refs = s.g.RefsOffered(ctx, sc)
	return s.g.Call(ctx, sc, tool, args)
}
