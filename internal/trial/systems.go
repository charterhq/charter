package trial

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tools"
)

// KindSystem is a system the package describes by requests, among the integrations of a trial and of a publication.
const KindSystem = "system"

// Systems reads a function of a system a draft describes, on the connection of the draft (tools.Guard).
type Systems interface {
	TrySystem(ctx context.Context, t tools.SystemTry, system, function string, args json.RawMessage) (connector.Reading, string, error)
	// TryRead reads by a function of any system the draft is connected to, one of the catalog too.
	TryRead(ctx context.Context, t tools.SystemTry, function string, args json.RawMessage) (answer, shown json.RawMessage, err error)
}

// ErrUnknownSystem is a system the draft does not describe.
var ErrUnknownSystem = errors.New("the draft describes no such system")

// System tries one system the draft of the object describes, now: a person has just agreed to it.
func (r *Runner) System(ctx context.Context, objectID, name string) (json.RawMessage, error) {
	d, err := r.Drafts.DraftPackage(ctx, objectID)
	if err != nil {
		return nil, err
	}
	l, err := r.load(ctx, d.Files)
	if err != nil {
		return nil, &run.PublishError{Code: "invalid", Msg: err.Error()}
	}
	y := l.Package.Systems[name]
	if y == nil {
		return nil, ErrUnknownSystem
	}
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	it, _ := r.system(ctx, tools.SystemTry{Agent: l.Package.Agent.Metadata.Name, Object: objectID, Owner: d.Creator, Own: l.Package.Systems}, y, false, true)
	return json.Marshal(it)
}

func (r *Runner) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if r.Timeout > 0 {
		return context.WithTimeout(ctx, r.Timeout)
	}
	return context.WithTimeout(ctx, DefaultTimeout)
}

// states says why the reads of a system do not go, by the reason of the registry.
var states = map[string]string{
	integration.ReasonNotConnectedSystem: "access_missing", integration.ReasonRevoked: "access_missing",
	integration.ReasonKeyRefused: "access_refused", integration.ReasonAddressClosed: "access_refused",
	integration.ReasonNeedsConsent: "needs_consent", integration.ReasonFunctionChanged: "needs_consent",
	integration.ReasonStopped: "stopped",
}

// ready is ok when each of the functions may be read on the connection of the draft, else why not.
func (r *Runner) ready(ctx context.Context, d tools.SystemTry, system string, functions []string) (string, *integration.SystemConnection) {
	key := access.AgentOf(ctx, d.Agent)
	snap := r.Live().With(d.Own)
	c := snap.SystemConnectionOf(key, d.Object, system)
	if c == nil || d.Owner == uuid.Nil || c.Owner != d.Owner.String() {
		return "access_missing", c
	}
	for _, f := range functions {
		switch why := snap.SystemReason(key, d.Object, system, f, integration.PathEval); {
		case why == "":
		case states[why] != "":
			return states[why], c
		default:
			return "closed", c
		}
	}
	return "ok", c
}

// system tries the canaries of a system: those that take nothing from others first. samples leaves out what no sample
// needs; fresh asks the system again though it answered a moment ago.
func (r *Runner) system(ctx context.Context, d tools.SystemTry, y *integration.System, samples, fresh bool) (Integration, map[string]connector.Reading) {
	it := Integration{Name: y.Name, Kind: KindSystem, Calls: []Call{}}
	canaries := y.CanariesInOrder()
	if samples {
		canaries = slices.DeleteFunc(canaries, func(c integration.SystemCanary) bool {
			return !c.Sample && !slices.ContainsFunc(y.Canaries, func(o integration.SystemCanary) bool { return o.Sample && takesFrom(o, c.Function) })
		})
	}
	var fns []string
	for _, c := range canaries {
		fns = append(fns, c.Function)
	}
	var conn *integration.SystemConnection
	switch {
	case r.Systems == nil:
		it.State = "closed"
	case len(canaries) == 0:
		it.State = "no_canaries"
	default:
		it.State, conn = r.ready(ctx, d, y.Name, fns)
	}
	if it.State != "ok" {
		return it, nil
	}
	key := systemKey(d, y, conn)
	if !fresh && !samples {
		if c, ok := r.cached(key); ok {
			c.Cached = true
			return c, nil
		}
	}
	readings, answers := map[string]connector.Reading{}, map[string]any{}
	for _, c := range canaries {
		args, of := c.Arguments(answers)
		if of != "" {
			it.Calls = append(it.Calls, Call{Function: c.Function, Outcome: "untried", Statuses: []int{}, Of: of})
			continue
		}
		got, outcome, err := r.Systems.TrySystem(ctx, d, y.Name, c.Function, args)
		call := Call{Function: c.Function, Outcome: outcome, Statuses: []int{}}
		if err != nil {
			call.Outcome = "failed"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				call.Outcome = "timeout"
			}
			if r.Log != nil {
				r.Log.Warn("a trial of a system", "system", y.Name, "function", c.Function, "err", err)
			}
		}
		if got.Status != 0 {
			call.Statuses = append(call.Statuses, got.Status)
		}
		if call.Outcome == "ok" {
			v := withoutNotice(got.Answer)
			answers[c.Function], readings[c.Function] = v, got
			b, _ := json.Marshal(v)
			call.Shape, _ = Shape(b)
			call.Missing, call.Ambiguous = got.Notice.Absent, got.Notice.Ambiguous
			call.Records = records(y.Functions[c.Function], v)
			if len(call.Missing) > 0 {
				b, _ = json.Marshal(got.Doc)
				call.SystemShape, _ = Shape(b)
			}
		}
		it.Calls = append(it.Calls, call)
	}
	if !samples && ctx.Err() == nil {
		r.keep(key, it)
	}
	return it, readings
}

func takesFrom(c integration.SystemCanary, function string) bool {
	for _, f := range c.From {
		if f.Function == function {
			return true
		}
	}
	return false
}

// systemKey names what an answer of a trial depends on: the description, the key and what was agreed to.
func systemKey(d tools.SystemTry, y *integration.System, c *integration.SystemConnection) string {
	b, _ := json.Marshal([]any{KindSystem, d.Object, y, c.ID, c.KeyRev, c.Address, c.Functions})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func withoutNotice(answer json.RawMessage) any {
	dec := json.NewDecoder(bytes.NewReader(answer))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v)
	if m, ok := v.(map[string]any); ok {
		delete(m, integration.NoticeField)
	}
	return v
}

// records is how many the answer has, when it has one list of them.
func records(f integration.SystemFunction, answer any) *int {
	m, _ := answer.(map[string]any)
	var out *int
	for n, a := range f.Answer {
		l, ok := m[n].([]any)
		if a.Fields == nil || !ok {
			continue
		}
		if out != nil {
			return nil
		}
		k := len(l)
		out = &k
	}
	return out
}

// lost are the missing names that are whole lists: without one the agent has nothing to read, while many systems
// leave out a field that is empty.
func lost(f integration.SystemFunction, missing []string) []string {
	var out []string
	for _, n := range missing {
		if a, ok := f.Answer[n]; ok && (a.List || a.Fields != nil) {
			out = append(out, n)
		}
	}
	return out
}

// readBy are the systems of the package its scenarios read, with the functions they name.
func readBy(p *pkg.Package) map[string][]string {
	out := map[string][]string{}
	for _, s := range p.Scenarios {
		names := slices.Clone(s.Spec.Tools)
		for _, g := range s.Spec.Gather {
			names = append(names, g.Function)
		}
		for _, t := range names {
			ref, fn, _ := strings.Cut(t, ".")
			y := p.Systems[ref]
			if y == nil {
				continue
			}
			for _, n := range y.FunctionNames() {
				if (fn == n || fn == "*") && y.Functions[n].Effect == integration.EffectRead && !slices.Contains(out[ref], n) {
					out[ref] = append(out[ref], n)
				}
			}
		}
	}
	return out
}

// Ready says, without a call, what keeps the systems a draft describes from being shown before its publication: no
// canary, no key, no agreement.
func (r *Runner) Ready(ctx context.Context, files []run.PublishFile, pub run.Publication) error {
	l, err := r.load(ctx, files)
	if err != nil {
		return &run.PublishError{Code: "invalid", Msg: err.Error()}
	}
	return r.readySystems(ctx, l.Package, pub)
}

func (r *Runner) readySystems(ctx context.Context, p *pkg.Package, pub run.Publication) error {
	reads := readBy(p)
	d := tools.SystemTry{Agent: p.Agent.Metadata.Name, Object: pub.ObjectID.String(), Owner: pub.Owner, Own: p.Systems}
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		y := p.Systems[name]
		if len(y.Canaries) == 0 {
			return &run.PublishError{Code: "no_canary", Msg: "systems/" + name + ".yml has no canaries: nothing can be shown of " + y.Title + " before the publication"}
		}
		fns := slices.Clone(reads[name])
		for _, c := range y.Canaries {
			if !slices.Contains(fns, c.Function) {
				fns = append(fns, c.Function)
			}
		}
		switch state, _ := r.ready(ctx, d, name, fns); state {
		case "ok":
		case "needs_consent":
			return &run.PublishError{Code: "needs_consent", Msg: "the owner agrees to what the version reads in " + y.Title + " first"}
		case "stopped", "closed":
			return &run.PublishError{Code: "trial_failed", Msg: y.Title + " is closed in this installation now"}
		default:
			return &run.PublishError{Code: "access_missing", Msg: "the owner connects " + y.Title + " with a key first: before the publication they see what it answers"}
		}
	}
	return nil
}

// systemSamples are the systems the scenarios read, with the answers of their canaries as people see them.
func (r *Runner) systemSamples(ctx context.Context, p *pkg.Package, pub run.Publication, visible []string) ([]run.PublishIntegration, []string, error) {
	if err := r.readySystems(ctx, p, pub); err != nil {
		return nil, nil, err
	}
	d := tools.SystemTry{Agent: p.Agent.Metadata.Name, Object: pub.ObjectID.String(), Owner: pub.Owner, Own: p.Systems}
	reads := readBy(p)
	var out []run.PublishIntegration
	var failed []string
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		y := p.Systems[name]
		address := r.Live().With(p.Systems).SystemConnectionOf(access.AgentOf(ctx, d.Agent), d.Object, name).Address
		pi := run.PublishIntegration{Kind: KindSystem, Name: name, Title: y.Title, Origin: address, Domain: accesses.Domain(hostOf(address)),
			Rights: []run.PublishRight{}, VisibleTo: visible, Samples: []run.PublishSample{}}
		host := ""
		if u, err := url.Parse(address); err == nil {
			host = u.Host + strings.TrimSuffix(u.Path, "/")
		}
		for _, n := range reads[name] {
			f := y.Functions[n]
			path := strings.TrimPrefix(f.Request.Shown(), f.Request.Method+" ")
			pi.Rights = append(pi.Rights, run.PublishRight{Host: host, Path: path, Text: "read " + host + path, Label: f.Title})
		}
		it, got := r.system(ctx, d, y, true, true)
		for _, c := range it.Calls {
			if !slices.ContainsFunc(y.Canaries, func(x integration.SystemCanary) bool { return x.Function == c.Function && x.Sample }) {
				continue
			}
			switch gone := lost(y.Functions[c.Function], c.Missing); {
			case c.Outcome == "untried":
				continue // nothing to take the argument from: the other samples say so
			case c.Outcome != "ok":
				failed = append(failed, fmt.Sprintf("%s: %s: %s", name, c.Function, c.Outcome))
				continue
			case len(gone) > 0:
				failed = append(failed, fmt.Sprintf("%s: %s: the system does not give %s", name, c.Function, strings.Join(gone, ", ")))
				continue
			}
			b, _ := json.Marshal(withoutNotice(got[c.Function].Answer))
			data, cut := r.sample(b)
			pi.Samples = append(pi.Samples, run.PublishSample{Function: c.Function, Data: data, Cut: cut, Shape: c.Shape, Missing: c.Missing, Records: c.Records})
		}
		out = append(out, pi)
	}
	return out, failed, nil
}
