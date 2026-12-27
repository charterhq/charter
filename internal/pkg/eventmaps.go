package pkg

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/charterhq/charter/internal/eventmap"
)

// checkEventMaps checks the maps of the bodies systems send (spec.triggers.<source>.event): one goes
// with an event source whose body comes as it is, its paths parse, and it fills the input of every
// scenario the source starts.
func checkEventMaps(file string, c *Connection, scenarios map[string]*Scenario, ps, ws *Problems) {
	for _, src := range sortedKeys(c.Spec.Triggers) {
		t := c.Spec.Triggers[src]
		if t.Event == nil {
			continue
		}
		if t.Receiver != "" && t.Receiver != "raw" {
			ps.add(file, "trigger %q: event reads a body as it is sent (receiver raw), the format %s already reads it", src, t.Receiver)
		}
		if _, err := eventmap.Compile(*t.Event); err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				ps.add(file, "trigger %q: event.%s", src, line)
			}
		}
		started := false
		for _, name := range c.Spec.Scenarios {
			s := scenarios[name]
			if s == nil || !slices.ContainsFunc(s.Spec.Triggers, func(t Trigger) bool { return t.Type == "event" && t.Source == src }) {
				continue
			}
			started = true
			checkEventInput(file, src, t.Event, name, s, ps)
			if len(t.Event.ObjectKey) > 0 {
				continue
			}
			switch {
			case s.Spec.Object != nil:
				ps.add(file, "trigger %q: scenario %s works on the object its event names, event.object_key is needed", src, name)
			case len(s.Spec.Actions) > 0:
				ws.add(file, "trigger %q: without event.object_key the core cannot tell that the action of scenario %s causes its own next event", src, name)
			}
		}
		if !started {
			ps.add(file, "trigger %q: event is only meaningful for event sources", src)
		}
	}
}

// checkEventInput compares the fields a map fills with the input of a scenario. The input of a scenario
// over an object is made by the core around the event, so it is not compared.
func checkEventInput(file, src string, e *eventmap.Spec, name string, s *Scenario, ps *Problems) {
	if s.Spec.Object != nil || len(s.InputSchema) == 0 {
		return
	}
	var in struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties json.RawMessage            `json:"additionalProperties"`
	}
	if json.Unmarshal(s.InputSchema, &in) != nil {
		return // readSchema has said what is wrong
	}
	for _, f := range sortedKeys(e.Input) {
		if _, ok := in.Properties[f]; !ok && string(in.AdditionalProperties) == "false" {
			ps.add(file, "trigger %q: event.input.%s is not in the input of scenario %s", src, f, name)
		}
	}
	for _, f := range in.Required {
		if m, ok := e.Input[f]; !ok {
			ps.add(file, "trigger %q: scenario %s needs %s, event.input does not fill it", src, name, f)
		} else if m.Optional {
			ps.add(file, "trigger %q: scenario %s needs %s, event.input.%s cannot be optional", src, name, f, f)
		}
	}
}
