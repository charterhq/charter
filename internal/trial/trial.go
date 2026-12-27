// Package trial runs the read functions of a draft a model wrote on the access of the owner of its object
// (spec 019, П6): the agent that writes packages learns whether each function works and what its answer
// looks like – an outcome from a closed list, the statuses the system answered and the shape of the answer
// without values. Neither the output nor the errors of the script reach the model.
package trial

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tools"
)

// Defaults of CHARTER_TRIAL_CALLS and CHARTER_TRIAL_TIMEOUT.
const (
	DefaultCalls   = 5
	DefaultTimeout = time.Minute
)

// cacheTTL is how long the same files and access give the same answer; cacheSize bounds the answers kept.
const (
	cacheTTL  = 10 * time.Minute
	cacheSize = 256
)

// Drafts gives the package an object would publish now (run.Engine).
type Drafts interface {
	DraftPackage(ctx context.Context, id string) (run.Draft, error)
}

// Scripts calls a function of a draft on the access of the creator of its object, and a canary of a
// published version on the access of the owner of the agent (scripts.Service).
type Scripts interface {
	Trial(ctx context.Context, owner uuid.UUID, agent string, fn driver.ScriptFunction, args json.RawMessage) (tools.ScriptOutcome, error)
	Canary(ctx context.Context, agent, version string, fn driver.ScriptFunction, args json.RawMessage) (tools.ScriptOutcome, error)
}

// Runner tries drafts.
type Runner struct {
	Drafts Drafts
	// Scripts is nil without a listener of runners: nothing runs.
	Scripts Scripts
	// Systems reads the systems a draft describes by requests: no runner is needed.
	Systems Systems
	Live    func() *integration.Snapshot
	// Formats are the formats of connections of the installation, to load a draft as a publication does.
	Formats map[string]bool
	// Calls bounds the calls of one trial; Timeout bounds the trial whole.
	Calls   int
	Timeout time.Duration
	// Mask hides the secrets of the installation in samples; nil – none known.
	Mask func(string) string
	// Pool is the database of the canaries; CanaryFails and CanaryEvery tune them (DefaultCanaryFails,
	// DefaultCanaryEvery).
	Pool        *pgxpool.Pool
	CanaryFails int
	CanaryEvery time.Duration
	// CanaryTimeout bounds a run of the canaries of an integration whole; 0 – DefaultTimeout.
	CanaryTimeout time.Duration
	Log           *slog.Logger

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at     time.Time
	result Integration
}

// Result is what the model learns of a trial.
type Result struct {
	Agent        string        `json:"agent"`
	Integrations []Integration `json:"integrations"`
}

// Integration is the trial of one integration: its state and the calls of its canaries.
type Integration struct {
	Name string `json:"name"`
	// Kind is system for one the package describes by requests; "" – an integration with scripts.
	Kind string `json:"kind,omitempty"`
	// State: ok – the canaries were called; access_missing, access_refused, needs_consent, generated_off,
	// scripts_off, no_canaries – nothing was called and why.
	State string `json:"state"`
	Calls []Call `json:"calls"`
	// Skipped are the canaries over the calls of a trial.
	Skipped int `json:"skipped,omitempty"`
	// Cached: the same files and access were tried a moment ago; the system was not called again.
	Cached bool `json:"cached,omitempty"`
	// Published is how the canaries of the published version of the agent go: a builder that fixes an
	// integration learns what changed in the system. Nil before the first publication with samples.
	Published *Published `json:"published,omitempty"`
}

// Published is the last run of the canaries of the published version, without values.
type Published struct {
	Version string `json:"version"`
	// State: ok, failing (fails in a row under the limit), broken (the agent does not read the system),
	// unchecked (no run yet).
	State     string    `json:"state"`
	Fails     int       `json:"fails"`
	Problems  []Problem `json:"problems"`
	CheckedAt string    `json:"checked_at,omitempty"`
}

// Call is one call of a canary: the function, the outcome, the statuses of the system, the shape.
type Call struct {
	Function string          `json:"function"`
	Outcome  string          `json:"outcome"`
	Statuses []int           `json:"statuses"`
	Shape    json.RawMessage `json:"shape,omitempty"`
	// Of a system described by requests. Missing are the fields the description names and the system does not give,
	// Ambiguous those with several values; SystemShape is what the system sent, when something is missing.
	Missing     []string        `json:"missing,omitempty"`
	Ambiguous   []string        `json:"ambiguous,omitempty"`
	Records     *int            `json:"records,omitempty"`
	SystemShape json.RawMessage `json:"system_shape,omitempty"`
	// Of is the canary whose answer gave no value for the arguments: the outcome is untried.
	Of string `json:"of,omitempty"`
}

// Trial tries the integrations of the draft of the object; args may name one integration.
func (r *Runner) Trial(ctx context.Context, objectID string, args json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Integration string `json:"integration"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, &driver.ToolError{Text: "the arguments are {\"integration\": \"<name>\"} or {}"}
		}
	}
	d, err := r.Drafts.DraftPackage(ctx, objectID)
	if errors.Is(err, run.ErrNoPublish) {
		return nil, &driver.ToolError{Text: "the object publishes no package: nothing to try"}
	}
	var pe *run.PublishError
	if errors.As(err, &pe) {
		return nil, &driver.ToolError{Text: pe.Error()}
	}
	if err != nil {
		return nil, err
	}
	l, err := r.load(ctx, d.Files)
	if err != nil {
		return nil, &driver.ToolError{Text: err.Error()}
	}
	agent := l.Package.Agent.Metadata.Name
	fns := publish.Functions(l.Stored)
	res := Result{Agent: agent, Integrations: []Integration{}}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	left := r.Calls
	if left <= 0 {
		left = DefaultCalls
	}
	known := false
	for _, in := range l.Package.Agent.Spec.Integrations {
		if a.Integration != "" && in.Name != a.Integration {
			continue
		}
		known = true
		it := r.integration(ctx, d.Creator, agent, in, fns, &left)
		if it.Published, err = r.published(ctx, agent, in.Name); err != nil {
			return nil, err
		}
		res.Integrations = append(res.Integrations, it)
	}
	draft := tools.SystemTry{Agent: agent, Object: objectID, Owner: d.Creator, Own: l.Package.Systems}
	for _, name := range slices.Sorted(maps.Keys(l.Package.Systems)) {
		if a.Integration != "" && name != a.Integration {
			continue
		}
		known = true
		it, _ := r.system(ctx, draft, l.Package.Systems[name], false, false)
		res.Integrations = append(res.Integrations, it)
	}
	if a.Integration != "" && !known {
		return nil, &driver.ToolError{Text: "the draft has no integration " + a.Integration}
	}
	return json.Marshal(res)
}

// load reads files as a package, as a publication does, without the skills of skill sources.
func (r *Runner) load(ctx context.Context, files []run.PublishFile) (publish.Loaded, error) {
	fsys, err := publish.Files(files)
	if err != nil {
		return publish.Loaded{}, fmt.Errorf("the draft: %w", err)
	}
	l, problems, err := publish.FromFS(ctx, fsys, r.Formats, nil, publish.FetchNone)
	if problems != nil {
		return publish.Loaded{}, fmt.Errorf("the draft does not load as a package: %s", problems.Error())
	}
	if err != nil {
		return publish.Loaded{}, fmt.Errorf("the draft does not load as a package: %w", err)
	}
	return l, nil
}

// integration tries one integration within the calls left.
func (r *Runner) integration(ctx context.Context, owner uuid.UUID, agent string, in pkg.Integration, fns []driver.ScriptFunction, left *int) Integration {
	it := Integration{Name: in.Name, Calls: []Call{}}
	snap := r.Live()
	acc := snap.IntegrationAccessOf(access.AgentOf(ctx, agent), in.Name)
	auth, _ := json.Marshal(in.Auth)
	switch {
	case r.Scripts == nil:
		it.State = "scripts_off"
	case snap.GeneratedPool() == nil:
		it.State = "generated_off"
	case acc == nil || owner == uuid.Nil || acc.Owner != owner.String() || !integration.SameAuth(acc.Auth, auth):
		it.State = "access_missing"
	case acc.OpsDigest != pkg.OpsDigest(in):
		it.State = "needs_consent"
	case acc.State != "ok":
		it.State = "access_refused"
	case len(in.Canaries) == 0:
		it.State = "no_canaries"
	}
	if it.State != "" {
		return it
	}
	key := cacheKey(agent, in, fns, acc)
	if c, ok := r.cached(key); ok {
		c.Cached = true
		return c
	}
	it.State = "ok"
	for _, c := range in.Canaries {
		if *left <= 0 {
			it.Skipped++
			continue
		}
		i := slices.IndexFunc(fns, func(f driver.ScriptFunction) bool { return f.Name == c.Function && f.Integration == in.Name })
		if i < 0 {
			it.Calls = append(it.Calls, Call{Function: c.Function, Outcome: "unknown_function", Statuses: []int{}})
			continue
		}
		*left--
		args := c.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		out, err := r.Scripts.Trial(ctx, owner, agent, fns[i], args)
		call := Call{Function: c.Function, Statuses: statuses(out.Events, in.Name)}
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			call.Outcome = "timeout"
		case err != nil:
			call.Outcome = "failed"
		default:
			call.Outcome, call.Shape = outcome(out, call.Statuses)
		}
		it.Calls = append(it.Calls, call)
	}
	if it.Skipped == 0 && ctx.Err() == nil {
		r.keep(key, it)
	}
	return it
}

// outcome is the closed list a model learns: denied_<reason> – the core refused a request; http_4xx,
// http_5xx – the system answered an error; timeout, limit, exit_code and the states of the queue; then
// invalid_json – the answer is no JSON object or array; ok with the shape.
func outcome(out tools.ScriptOutcome, statuses []int) (string, json.RawMessage) {
	for _, e := range out.Events {
		if e.Kind == tools.EventScriptDenied {
			if reason, _ := e.Data["reason"].(string); reason != "" {
				return "denied_" + reason, nil
			}
		}
	}
	if out.Failure == "integration_unavailable" {
		return "denied_access", nil
	}
	worst := 0
	for _, s := range statuses {
		worst = max(worst, s)
	}
	if worst >= 400 {
		return fmt.Sprintf("http_%dxx", worst/100), nil
	}
	switch out.Failure {
	case "":
	case "limit":
		for _, e := range out.Events {
			if l, _ := e.Data["limit"].(string); e.Kind == tools.EventScriptLimit && l == "timeout" {
				return "timeout", nil
			}
		}
		return "limit", nil
	case "exit":
		return "exit_code", nil
	case "runner_missing":
		return "no_runner", nil
	case "busy", "aborted", "generated_off":
		return out.Failure, nil
	default:
		return "failed", nil
	}
	if t := strings.TrimSpace(string(out.Output)); !strings.HasPrefix(t, "{") && !strings.HasPrefix(t, "[") {
		return "invalid_json", nil
	}
	shape, ok := Shape(out.Output)
	if !ok {
		return "invalid_json", nil
	}
	return "ok", shape
}

// statuses are the statuses the system answered through the integration in a call.
func statuses(events []tools.ScriptEvent, name string) []int {
	out := []int{}
	for _, e := range events {
		if e.Kind != tools.EventScriptNet || e.Data["endpoint"] != name {
			continue
		}
		if s, ok := e.Data["statuses"].([]int); ok {
			out = append(out, s...)
		}
	}
	return out
}

// cacheKey names the files and the access of a trial: the integration as the draft has it, the digests of
// its functions, the access and its state.
func cacheKey(agent string, in pkg.Integration, fns []driver.ScriptFunction, acc *integration.IntegrationAccess) string {
	h := sha256.New()
	b, _ := json.Marshal(in)
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00", agent, b, acc.ID, acc.Origin, acc.State, acc.OpsDigest)
	for _, f := range fns {
		if f.Integration == in.Name {
			fmt.Fprintf(h, "%s=%s\x00", f.Name, f.Digest)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *Runner) cached(key string) (Integration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.cache[key]
	if !ok || time.Since(c.at) > cacheTTL {
		return Integration{}, false
	}
	return c.result, true
}

func (r *Runner) keep(key string, it Integration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil || len(r.cache) >= cacheSize {
		r.cache = map[string]cached{}
	}
	r.cache[key] = cached{at: time.Now(), result: it}
}
