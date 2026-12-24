package run

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/webhook"
)

// The event map a model writes is checked by the events that came. Whether a path is in a body code tells for
// certain, and a model that leaves out a level is told the right one and writes it again.

// mapEvents is how many of the last bodies of a source are looked at: kinds of events differ, and a path found in
// one of them is right.
const mapEvents = 5

// eventMaps are the event maps in a connection file, by "<connection>/<source>".
func eventMaps(f PublishFile) map[string]eventmap.Spec {
	if f.Deleted || !strings.HasPrefix(f.Path, "connections/") {
		return nil
	}
	var c struct {
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		Spec struct {
			Triggers map[string]struct {
				Event any `yaml:"event"`
			} `yaml:"triggers"`
		} `yaml:"spec"`
	}
	if yaml.Unmarshal([]byte(f.Content), &c) != nil {
		return nil // the check of the package says what is wrong with the file
	}
	out := map[string]eventmap.Spec{}
	for src, t := range c.Spec.Triggers {
		var s eventmap.Spec
		if raw, err := json.Marshal(t.Event); t.Event == nil || err != nil || json.Unmarshal(raw, &s) != nil {
			continue
		}
		out[c.Metadata.Name+"/"+src] = s
	}
	return out
}

// falseMaps says which paths of the event maps an answer wrote or changed lead nowhere in the events that came. text
// is a file of the base of the draft, bodies the last events of a source, none when nothing came or it is not for
// this model to know. A map that was there before is left alone.
func falseMaps(fields []object.Field, before, after map[string]any, text func(path string) (string, bool), bodies func(name string) []any) []string {
	old := changesOf(objectRow{Fields: fields, State: before})
	var out []string
	for _, f := range changesOf(objectRow{Fields: fields, State: after}) {
		now := eventMaps(f)
		if len(now) == 0 {
			continue
		}
		var was map[string]eventmap.Spec
		if i := slices.IndexFunc(old, func(o PublishFile) bool { return o.Path == f.Path }); i >= 0 {
			was = eventMaps(old[i])
		} else if t, ok := text(f.Path); ok {
			was = eventMaps(PublishFile{Path: f.Path, Content: t})
		}
		for _, name := range sortedNames(now) {
			if s, ok := was[name]; ok && reflect.DeepEqual(s, now[name]) {
				continue
			}
			for _, p := range now[name].Missing(bodies(name)) {
				out = append(out, fmt.Sprintf("%s: the event of %s: %s", f.Path, name, p))
			}
		}
	}
	if len(out) > 0 {
		out = append(out, "take every path from `sample`, letter by letter, from its very top")
	}
	return out
}

// draftEvents are the bodies of the last events of a source of the draft, of the agent it changes when none came to
// the draft. Only the one whose events they are, the owner, is served by a model that knows them (lastEvents).
func (e *Engine) draftEvents(ctx context.Context, r runRow, o objectRow, w draftWork) func(name string) []any {
	return func(name string) []any {
		owner, err := e.DraftOwner(ctx, o.ID)
		if err != nil || r.Env.Initiator.Account == "" || r.Env.Initiator.Account != owner.String() {
			return nil
		}
		conn, src, _ := strings.Cut(name, "/")
		targets := []webhook.Target{{Object: o.ID, Connection: conn, Source: src}}
		if w.link != nil {
			targets = append(targets, webhook.Target{Agent: w.link.Agent, Connection: conn, Source: src})
		}
		for _, t := range targets {
			out, err := e.lastBodies(ctx, t)
			if err != nil {
				// the map is tried by the next event all the same
				e.log.Warn("an event map is not checked by the events", "object", o.ID, "source", name, "err", err)
				return nil
			}
			if len(out) > 0 {
				return out
			}
		}
		return nil
	}
}

func (e *Engine) lastBodies(ctx context.Context, t webhook.Target) ([]any, error) {
	rows, err := e.pool.Query(ctx, `SELECT ev.body FROM webhook_events ev WHERE `+ofTarget+` AND ev.body IS NOT NULL
		ORDER BY ev.at DESC, ev.id DESC LIMIT $5`, t.Args(mapEvents)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		var v any
		if json.Unmarshal(b, &v) == nil {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// caseEvents are the events of a case of an evaluation: the sample its @connect answers with.
func caseEvents(connect json.RawMessage) func(name string) []any {
	return func(name string) []any {
		var c struct {
			Name   string `json:"name"`
			Sample any    `json:"sample"`
		}
		if json.Unmarshal(connect, &c) != nil || c.Name != name || c.Sample == nil {
			return nil
		}
		return []any{c.Sample}
	}
}
