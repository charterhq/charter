package run

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/integration"
)

// What a publication does in the words of people: when the agent starts, what it reads and changes in which
// system, where its answers go. The names a package has for it stay beside.

// PublishSchedule is a timetable the agent will start by: Cron without its zone, TZ the zone it runs in.
type PublishSchedule struct {
	Scenario   string `json:"scenario"`
	Connection string `json:"connection"`
	Cron       string `json:"cron"`
	TZ         string `json:"tz"`
}

// PublishSystem is a system the agent works in, with the titles of the installation.
type PublishSystem struct {
	Name      string                  `json:"name"`
	Title     string                  `json:"title"`
	Functions []PublishSystemFunction `json:"functions"`
}

// PublishSystemFunction: Effect is read or change; Mode of a change is approval – a person says yes to each, auto –
// it goes by itself, "" – nobody agreed to it yet.
type PublishSystemFunction struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Effect string `json:"effect"`
	Mode   string `json:"mode,omitempty"`
}

// PublishPlace is where a connection answers. Channel is the one for its answers in shadow, "" – the journal only;
// Needed: the agent starts by itself there and nobody sees its answers without a channel. Reply is the channel it
// writes to once it is live, when the package names one. A title is told only of a channel the draft has a right to.
type PublishPlace struct {
	Connection string `json:"connection"`
	Channel    string `json:"channel,omitempty"`
	Title      string `json:"title,omitempty"`
	Needed     bool   `json:"needed"`
	Reply      string `json:"reply,omitempty"`
	ReplyTitle string `json:"reply_title,omitempty"`
}

// tellPublication fills the words of a summary from the package it would store.
func (e *Engine) tellPublication(ctx context.Context, s *PublishSummary, pub Publication) error {
	if len(s.Stored) == 0 {
		return nil
	}
	var p Package
	if err := json.Unmarshal(s.Stored, &p); err != nil {
		return err
	}
	s.Schedules = schedulesOf(p, e.loc.String())
	var err error
	if s.Places, err = e.placesOf(ctx, s, p, pub); err != nil {
		return err
	}
	s.Systems, err = e.systemsOf(ctx, s, pub)
	return err
}

// schedulesOf are the timetables as they will run: that of the connection holds over that of the scenario.
func schedulesOf(p Package, zone string) []PublishSchedule {
	var out []PublishSchedule
	for _, conn := range sortedNames(p.Connections) {
		if p.Connections[conn].Status == ConnPaused {
			continue
		}
		for _, x := range SurfaceOf(p, conn).Schedules {
			cron, tz := strings.TrimSpace(x.Cron), zone
			for _, prefix := range []string{"CRON_TZ=", "TZ="} {
				if rest, ok := strings.CutPrefix(cron, prefix); ok {
					tz, cron, _ = strings.Cut(rest, " ")
					cron = strings.TrimSpace(cron)
				}
			}
			out = append(out, PublishSchedule{Scenario: x.Scenario, Connection: conn, Cron: cron, TZ: tz})
		}
	}
	return out
}

// startsItself says that something but a person starts scenarios of a connection: nobody waits there for an answer.
func startsItself(s Surface) bool {
	return len(s.Schedules) > 0 || slices.ContainsFunc(s.Sources, func(x SurfaceSource) bool {
		return !slices.Contains([]string{"web", "chat", "call"}, x.Kind)
	})
}

func (e *Engine) placesOf(ctx context.Context, s *PublishSummary, p Package, pub Publication) ([]PublishPlace, error) {
	if e.finder() == nil {
		return nil, nil // no chat here: the answers are in the journal
	}
	// a name is told only to who has a right to the channel already
	title := func(id string) (string, bool, error) {
		if id == "" {
			return "", false, nil
		}
		ok, err := confirmedPlace(ctx, e.pool, Holder{Object: pub.ObjectID}, id)
		if err != nil || ok == nil {
			return "", false, err
		}
		return e.PlaceTitle(ctx, id), true, nil
	}
	var out []PublishPlace
	for _, conn := range sortedNames(p.Connections) {
		surface := SurfaceOf(p, conn)
		if p.Connections[conn].Status == ConnPaused || !startsItself(surface) {
			continue
		}
		live := slices.ContainsFunc(s.Connections, func(c ConnectionState) bool { return c.Name == conn && c.Effective == EffActive })
		x := PublishPlace{Connection: conn, Channel: surface.ShadowChannel, Reply: surface.Reply, Needed: s.New && !live}
		var proved bool
		var err error
		if x.Title, proved, err = title(x.Channel); err != nil {
			return nil, err
		}
		if s.New && !proved {
			x.Channel = "" // the package names a channel nobody proved: nothing would come there
		}
		if x.ReplyTitle, _, err = title(x.Reply); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// systemsOf are the systems of the registry and of the package itself the agent works in. A function neither
// knows stays in Tools under its name: whether it reads or changes is not guessed.
func (e *Engine) systemsOf(ctx context.Context, s *PublishSummary, pub Publication) ([]PublishSystem, error) {
	uses, err := e.systemUses(ctx, SystemUse{Agent: s.Agent, Object: pub.ObjectID, Live: pub.Base != uuid.Nil, Owner: pub.Owner}, s.Stored)
	if err != nil {
		return nil, err
	}
	open, err := e.Systems(ctx)
	if err != nil {
		return nil, err
	}
	var out []PublishSystem
	for _, u := range uses {
		var y *integration.System
		if i := slices.IndexFunc(open, func(x *integration.System) bool { return x.Name == u.System }); i >= 0 {
			y = open[i]
		} else if y = u.Own[u.System]; y == nil {
			continue
		}
		var state SystemState
		if e.systems != nil {
			if state, err = e.systems.State(ctx, u); err != nil {
				return nil, err
			}
		}
		x := PublishSystem{Name: u.System, Title: y.Title, Functions: []PublishSystemFunction{}}
		names := u.Functions
		if slices.Contains(names, "*") {
			names = nil
			for _, n := range sortedNames(y.Functions) {
				if f := y.Functions[n]; f.Effect == "read" && !f.Closed && !f.Listed || slices.Contains(u.Functions, n) {
					names = append(names, n)
				}
			}
		}
		for _, n := range names {
			f, ok := y.Functions[n]
			if !ok && y.Takes(n) {
				f, ok = integration.SystemFunction{Title: n, Effect: integration.EffectChange}, true // nobody has seen it yet
			}
			if !ok {
				continue
			}
			pf := PublishSystemFunction{Name: n, Title: f.Title, Effect: f.Effect}
			if i := slices.IndexFunc(state.Functions, func(z SystemFunctionState) bool { return z.Name == n }); i >= 0 {
				pf.Mode = state.Functions[i].Mode
			}
			x.Functions = append(x.Functions, pf)
		}
		out = append(out, x)
	}
	return out, nil
}
