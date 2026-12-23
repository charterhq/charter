// Package scripts is the side of the core of package scripts: a queue of calls in Postgres, the listener
// of runners that take them, and the status of both. A caller writes a call with everything a runner
// needs; a replica of the core with a free runner of the right pool and runtime takes it, gives it to the
// runner, writes the result; the caller reads and deletes it. Replicas share nothing but the database.
package scripts

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
)

// Channels of notifications: a new call, a call ended, a call cancelled. The payload is the id of a call.
const (
	chanCall   = "script_call"
	chanDone   = "script_done"
	chanCancel = "script_cancel"
)

// poll is how often a waiter looks at the database when no notification comes.
const poll = 250 * time.Millisecond

// Service is the queue and the listener of one replica of the core.
type Service struct {
	pool *pgxpool.Pool
	cfg  config.Scripts
	live func() *integration.Snapshot
	log  *slog.Logger
	// Core names this replica in the rows it takes.
	Core string
	// Keys reads the keys of endpoints, Masker tells a secret in a URL a script asks for; HTTP is the
	// client of the proxy (nil – a default one). Set before Start.
	Keys   *secret.Store
	Masker *secret.Set
	HTTP   *http.Client

	httpOnce   sync.Once
	httpClient *http.Client
	// AccessRate is CHARTER_ACCESS_RATE: requests an hour of one access of an integration (spec 019).
	AccessRate int
	// Budget counts them; nil – the service makes its own. Whoever makes it runs it.
	Budget     *budget.Budget
	guards     map[string]*http.Client // clients of integrations by the policy of the installation
	budgetOnce sync.Once

	mu      sync.Mutex
	waiters map[string][]chan struct{} // by call id: done or cancel
	newCall chan struct{}              // closed and replaced on every new call

	restOnce sync.Once
	resting  chan struct{}  // closed when this core gives runners no more calls
	calls    sync.WaitGroup // the calls its runners do now
}

// New returns the service; Start runs its listener of notifications and its cleaning.
func New(pool *pgxpool.Pool, cfg config.Scripts, live func() *integration.Snapshot, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{pool: pool, cfg: cfg, live: live, log: log, Core: uuid.NewString(),
		waiters: map[string][]chan struct{}{}, newCall: make(chan struct{}), resting: make(chan struct{})}
}

// Rest gives runners no more calls and waits for those they do, until ctx ends: a call may be of another core, the
// queue is one for all. Runners then find a core that stays.
func (s *Service) Rest(ctx context.Context) {
	s.restOnce.Do(func() {
		s.mu.Lock()
		close(s.resting)
		s.mu.Unlock()
	})
	done := make(chan struct{})
	go func() {
		s.calls.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// begin counts a call a runner is about to take; false – this core rests.
func (s *Service) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.resting:
		return false
	default:
		s.calls.Add(1)
		return true
	}
}

// MaxArgs bounds the arguments of a call.
func (s *Service) MaxArgs() int64 { return s.cfg.MaxArgs }

// Start listens for notifications and cleans until ctx ends. It takes one connection of the pool.
func (s *Service) Start(ctx context.Context) {
	go s.listen(ctx)
	go s.cleanLoop(ctx)
	if s.Budget == nil {
		go s.budget().Run(ctx)
	}
}

func (s *Service) listen(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.listenOnce(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("scripts: notifications lost, waiters poll", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}

func (s *Service) listenOnce(ctx context.Context) error {
	conn, err := s.pool.Acquire(tenant.Infra(ctx))
	if err != nil {
		return err
	}
	defer conn.Release()
	for _, ch := range []string{chanCall, chanDone, chanCancel} {
		if _, err := conn.Exec(ctx, "LISTEN "+ch); err != nil {
			return err
		}
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		s.wake(n.Channel, n.Payload)
	}
}

func (s *Service) wake(channel, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if channel == chanCall {
		close(s.newCall)
		s.newCall = make(chan struct{})
		return
	}
	for _, ch := range s.waiters[channel+id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// subscribe gives a channel that fires on a notification of the call on the channel.
func (s *Service) subscribe(channel, id string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	key := channel + id
	s.mu.Lock()
	s.waiters[key] = append(s.waiters[key], ch)
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		list := s.waiters[key]
		for i, c := range list {
			if c == ch {
				s.waiters[key] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(s.waiters[key]) == 0 {
			delete(s.waiters, key)
		}
	}
}

func (s *Service) callSignal() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newCall
}

// bundle is what a runner needs of a call besides its arguments.
type bundle struct {
	Entry     string              `json:"entry"`
	Files     []driver.ScriptFile `json:"files"`
	Argv      []string            `json:"argv,omitempty"`
	Env       map[string]string   `json:"env,omitempty"`
	Limits    runnerproto.Limits  `json:"limits"`
	Endpoints []string            `json:"endpoints,omitempty"`
	Digest    string              `json:"digest"`
	// Generated: a model wrote the code; only the pool of generated code takes the call.
	Generated bool `json:"generated,omitempty"`
	// Integration is the integration the script reads through and the access the caller checked: the
	// proxy reads only with this access, within these prefixes.
	Integration *bundleIntegration `json:"integration,omitempty"`
}

// bundleIntegration is an integration of a call: the version's way in and prefixes, the access checked.
type bundleIntegration struct {
	Name      string          `json:"name"`
	AccessID  string          `json:"access_id"`
	Auth      json.RawMessage `json:"auth"`
	Prefixes  []string        `json:"prefixes"`
	OpsDigest string          `json:"ops_digest"`
}

// limits are the limits of a call: the function's within the ceilings, the defaults where it names none.
// clamped names a limit the function asked above a ceiling lowered after it was published.
func (s *Service) limits(l driver.ScriptLimits) (out runnerproto.Limits, clamped []string) {
	pick := func(name string, v, def, max int64) int64 {
		switch {
		case v == 0:
			return def
		case max > 0 && v > max:
			clamped = append(clamped, name)
			return max
		}
		return v
	}
	out.TimeoutMS = pick("timeout", l.TimeoutMS, s.cfg.Default.Timeout.Milliseconds(), s.cfg.Max.Timeout.Milliseconds())
	out.CPUMS = pick("cpu", l.CPUMS, s.cfg.Default.CPU.Milliseconds(), s.cfg.Max.CPU.Milliseconds())
	out.MemoryBytes = pick("memory", l.MemoryBytes, s.cfg.Default.Memory, s.cfg.Max.Memory)
	out.OutputBytes = pick("output", l.OutputBytes, s.cfg.Default.Output, s.cfg.Max.Output)
	return out, clamped
}

// Call queues a call and waits for its end (tools.Scripts).
func (s *Service) Call(ctx context.Context, sc driver.ToolScope, fn driver.ScriptFunction, args json.RawMessage, inputs []tools.ScriptInput) (tools.ScriptOutcome, error) {
	return s.call(ctx, sc, fn, args, how{inputs: inputs, trialOwner: sc.TrialOwner})
}

// Trial calls a function of an integration of a draft a model wrote (spec 019, П6): the agent may not be
// published yet, so the access counts when owner – the creator of the object – entered it. The code is
// generated whatever the draft says: only the pool of generated code runs it.
func (s *Service) Trial(ctx context.Context, owner uuid.UUID, agent string, fn driver.ScriptFunction, args json.RawMessage) (tools.ScriptOutcome, error) {
	if fn.Integration == "" || owner == uuid.Nil {
		return tools.ScriptOutcome{Failure: "integration_unavailable", Text: "a trial runs a function of an integration of a draft with a creator"}, nil
	}
	fn.FromPackage, fn.FromObject = true, true
	return s.call(ctx, driver.ToolScope{Agent: agent, Scenario: "@trial", Version: "draft", Via: driver.ViaEval}, fn, args, how{trialOwner: owner.String()})
}

// Canary calls a canary of an integration of a published version (spec 019, S3): on the access of the
// owner of the agent, in the pool its code runs in, past the broken state – a passing canary is how an
// integration stops being broken.
func (s *Service) Canary(ctx context.Context, agent, version string, fn driver.ScriptFunction, args json.RawMessage) (tools.ScriptOutcome, error) {
	if fn.Integration == "" {
		return tools.ScriptOutcome{Failure: "integration_unavailable", Text: "a canary calls a function of an integration"}, nil
	}
	return s.call(ctx, driver.ToolScope{Agent: agent, Scenario: "@canary", Version: version, Via: driver.ViaEval}, fn, args, how{canary: true})
}

// how is who a call is for: trialOwner is the owner of the access of a trial, "" – the owner of the
// published agent; a canary calls a broken integration.
type how struct {
	trialOwner string
	canary     bool
	// inputs are the files of the call: answers the run read, by reference (spec 017)
	inputs []tools.ScriptInput
}

// queuedInput is a file of a call as the queue keeps it until the runner takes it.
type queuedInput struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Text   []byte `json:"text"`
}

// call queues a call and waits for its end.
func (s *Service) call(ctx context.Context, sc driver.ToolScope, fn driver.ScriptFunction, args json.RawMessage, h how) (tools.ScriptOutcome, error) {
	var out tools.ScriptOutcome
	key := access.AgentOf(ctx, sc.Agent)
	if sc.Org != uuid.Nil {
		key = access.AgentKey{Org: sc.Org, Name: sc.Agent}
	}
	pools := s.live().PoolsOfFunction(key, fn.Integration != "", fn.Generated())
	lim, clamped := s.limits(fn.Limits)
	for _, c := range clamped {
		out.Events = append(out.Events, tools.ScriptEvent{Kind: "tool.script_limit_clamped", Data: map[string]any{"limit": c}})
	}
	bd := bundle{Entry: fn.Entry, Files: fn.Files, Argv: fn.Argv, Env: fn.Env, Limits: lim, Endpoints: fn.Endpoints, Digest: fn.Digest,
		Generated: fn.Generated()}
	if fn.Generated() && (fn.Integration == "" || s.live().GeneratedPool() == nil) {
		// the guard refuses it before: a model wrote the code and no pool of generated code takes it
		out.Failure, out.Text = "generated_off", "this installation does not run code a model wrote"
		out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptDenied,
			Data: map[string]any{"function": fn.Name, "reason": "generated_off"}})
		return out, nil
	}
	if fn.Integration != "" {
		bi, why, err := s.integrationOf(ctx, sc.Agent, fn, h)
		if err != nil {
			return out, err
		}
		if bi == nil {
			out.Failure, out.Text = "integration_unavailable", why
			out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptDenied,
				Data: map[string]any{"endpoint": fn.Integration, "reason": DenyAccess}})
			return out, nil
		}
		bd.Integration, bd.Endpoints = bi, []string{fn.Integration}
	}
	if !s.runnerThere(ctx, pools, fn.Runtime) {
		return s.missing(out, fn, pools), nil
	}
	b, err := json.Marshal(bd)
	if err != nil {
		return out, err
	}
	id := uuid.NewString()
	var runID any
	if sc.RunID != "" {
		runID = sc.RunID
	}
	version := sc.Version
	if version == "" {
		version = "unknown"
	}
	queued := time.Now()
	done, stop := s.subscribe(chanDone, id)
	defer stop()
	queuedInputs := make([]queuedInput, 0, len(h.inputs))
	for _, in := range h.inputs {
		queuedInputs = append(queuedInputs, queuedInput{Name: in.Name, SHA256: hex.EncodeToString(in.SHA256), Text: in.Text})
	}
	inputs, err := json.Marshal(queuedInputs)
	if err != nil {
		return out, err
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO script_calls (id, run_id, agent, version, function, runtime, pools, bundle, args, state, queued_until, inputs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'queued', now() + $10::interval, $11)`,
		id, runID, sc.Agent, version, fn.Name, fn.Runtime, pools, b, args, s.cfg.QueueWait.String(), inputs); err != nil {
		return out, err
	}
	if _, err := s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, chanCall, id); err != nil {
		s.log.Warn("scripts: notify of a new call", "err", err)
	}
	until := queued.Add(s.cfg.QueueWait)
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.cancel(id)
			return out, ctx.Err()
		case <-done:
		case <-t.C:
		}
		var state string
		var result []byte
		var failure *string
		var claimed *time.Time
		var pool, instance *string
		err := s.pool.QueryRow(ctx, `SELECT state, result, error, claimed_at, pool, instance FROM script_calls WHERE id = $1`, id).
			Scan(&state, &result, &failure, &claimed, &pool, &instance)
		if err != nil {
			if ctx.Err() != nil {
				s.cancel(id) // the caller left while the state was read: the call ends as if it left between reads
				return out, ctx.Err()
			}
			return out, err
		}
		switch state {
		case "queued":
			if time.Now().Before(until) {
				continue
			}
			tag, err := s.pool.Exec(ctx, `UPDATE script_calls SET state = 'expired', error = 'busy' WHERE id = $1 AND state = 'queued'`, id)
			if err != nil {
				return out, err
			}
			if tag.RowsAffected() == 0 {
				continue // a runner took it just now
			}
			s.forget(id)
			if !s.runnerThere(ctx, pools, fn.Runtime) {
				return s.missing(out, fn, pools), nil
			}
			out.Failure, out.Text = "busy", "the runners are busy: call the function again later"
			out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptBusy,
				Data: map[string]any{"runtime": fn.Runtime, "waited_ms": time.Since(queued).Milliseconds()}})
			return out, nil
		case "running":
			continue
		}
		s.forget(id)
		var waited int64
		if claimed != nil {
			waited = claimed.Sub(queued).Milliseconds()
		}
		return s.outcome(out, fn, state, result, failure, deref(pool), deref(instance), waited), nil
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Service) missing(out tools.ScriptOutcome, fn driver.ScriptFunction, pools []string) tools.ScriptOutcome {
	out.Failure = "runner_missing"
	out.Text = fmt.Sprintf("no runner with the runtime %s is connected: the function cannot run now", fn.Runtime)
	out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptRunnerMissing, Data: map[string]any{"runtime": fn.Runtime, "pools": pools}})
	return out
}

// runnerThere says whether a runner of the pools with the runtime is connected or was a minute ago: a
// runner connects again after every call.
func (s *Service) runnerThere(ctx context.Context, pools []string, runtime string) bool {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM script_runners WHERE pool = ANY($1) AND $2 = ANY(runtimes) AND seen_at > now() - interval '60 seconds')`, pools, runtime).Scan(&ok)
	return err == nil && ok
}

// cancel ends a call the caller no longer waits for.
func (s *Service) cancel(id string) {
	// past the context of the caller, which is gone: the call is found by its id
	ctx, done := context.WithTimeout(tenant.System(context.Background(), tenant.Cleanup), 5*time.Second)
	defer done()
	_, _ = s.pool.Exec(ctx, `UPDATE script_calls SET state = 'failed', error = 'cancelled' WHERE id = $1 AND state IN ('queued', 'running')`, id)
	_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, chanCancel, id)
	s.forget(id)
}

// forget deletes a call whose end the caller read.
func (s *Service) forget(id string) {
	ctx, done := context.WithTimeout(tenant.System(context.Background(), tenant.Cleanup), 5*time.Second)
	defer done()
	_, _ = s.pool.Exec(ctx, `DELETE FROM script_calls WHERE id = $1 AND state IN ('done', 'failed', 'expired')`, id)
}

// outcome turns the end of a call into what the model and the journal get.
func (s *Service) outcome(out tools.ScriptOutcome, fn driver.ScriptFunction, state string, result []byte, failure *string, pool, instance string, waited int64) tools.ScriptOutcome {
	if state != "done" {
		out.Failure, out.Text = "aborted", "the runner stopped the call before its end: the function may be called again"
		reason := "aborted"
		if failure != nil {
			reason = *failure
		}
		out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptAborted, Data: map[string]any{"reason": reason}})
		return out
	}
	var res struct {
		runnerproto.Frame
		Net *NetReport `json:"net,omitempty"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		out.Failure, out.Text = "aborted", "the result of the runner does not read"
		return out
	}
	ex := res.Frame
	out.Events = append(out.Events, netEvents(res.Net)...)
	out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptCall, Data: map[string]any{"digest": fn.Digest, "pool": pool,
		"instance": instance, "duration_ms": ex.DurationMS, "cpu_ms": ex.CPUMS, "max_rss": ex.MaxRSS, "exit": ex.Code, "waited_ms": waited}})
	switch {
	case ex.Limit != "":
		out.Failure, out.Text = "limit", "limit exceeded: "+ex.Limit
		out.Events = append(out.Events, tools.ScriptEvent{Kind: tools.EventScriptLimit, Data: map[string]any{"limit": ex.Limit}})
	case ex.Code != 0:
		out.Failure = "exit"
		out.Text = fmt.Sprintf("the script exited with code %d", ex.Code)
		if t := strings.TrimSpace(ex.StderrTail); t != "" {
			out.Text += ":\n" + t
		}
	case !utf8.Valid(ex.Stdout):
		out.Failure, out.Text = "exit", "the script wrote something that is not UTF-8 text"
	case json.Valid(ex.Stdout) && len(strings.TrimSpace(string(ex.Stdout))) > 0:
		out.Output = json.RawMessage(strings.TrimSpace(string(ex.Stdout)))
	default:
		b, _ := json.Marshal(string(ex.Stdout))
		out.Output = b
	}
	return out
}

// cleanLoop ends calls past their deadline, forgets runners of dead replicas and old rows.
func (s *Service) cleanLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Clean(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("scripts: cleaning", "err", err)
			}
		}
	}
}

// Clean is one pass of cleaning; every replica runs it, every statement is safe to repeat.
func (s *Service) Clean(ctx context.Context) error {
	ctx = tenant.System(ctx, tenant.Cleanup) // the calls of every organization
	rows, err := s.pool.Query(ctx, `UPDATE script_calls SET state = 'failed', error = 'aborted' WHERE state = 'running' AND deadline < now() RETURNING id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, chanDone, id.String())
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM script_runners WHERE seen_at < now() - interval '60 seconds'`); err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM script_calls WHERE created_at < now() - interval '1 hour'`)
	return err
}

// Runner is a connected runner as the status shows it.
type Runner struct {
	Pool     string    `json:"pool"`
	Instance string    `json:"instance"`
	Runtimes []string  `json:"runtimes"`
	State    string    `json:"state"`
	Egress   string    `json:"egress"`
	Version  string    `json:"version"`
	SeenAt   time.Time `json:"seen_at"`
}

// Status of scripts on the installation (GET /v1/status).
type Status struct {
	Listen       bool           `json:"listen"`
	Runners      []Runner       `json:"runners"`
	Queued       map[string]int `json:"queued"`
	OldestWaitMS int64          `json:"oldest_wait_ms"`
}

// RuntimesByPool are the runtimes of the connected runners, by pool.
func (st Status) RuntimesByPool() map[string][]string {
	out := map[string][]string{}
	for _, r := range st.Runners {
		out[r.Pool] = append(out[r.Pool], r.Runtimes...)
	}
	return out
}

// Status reads the runners and the queue.
func (s *Service) Status(ctx context.Context) (Status, error) {
	ctx = tenant.System(ctx, tenant.Installation) // the runners and the queue of the installation
	st := Status{Listen: s.cfg.Listen != "", Runners: []Runner{}, Queued: map[string]int{}}
	rows, err := s.pool.Query(ctx, `SELECT pool, instance, runtimes, state, egress, version, seen_at FROM script_runners ORDER BY pool, instance`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var r Runner
		if err := rows.Scan(&r.Pool, &r.Instance, &r.Runtimes, &r.State, &r.Egress, &r.Version, &r.SeenAt); err != nil {
			rows.Close()
			return st, err
		}
		st.Runners = append(st.Runners, r)
	}
	rows.Close()
	rows, err = s.pool.Query(ctx, `SELECT runtime, count(*), COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)) * 1000, 0)::bigint
		FROM script_calls WHERE state = 'queued' GROUP BY runtime`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var rt string
		var n int
		var oldest int64
		if err := rows.Scan(&rt, &n, &oldest); err != nil {
			return st, err
		}
		st.Queued[rt] = n
		st.OldestWaitMS = max(st.OldestWaitMS, oldest)
	}
	return st, rows.Err()
}

var errNoCall = errors.New("no call")

// integrationOf checks the access of an agent to the integration of a function: entered by the owner of
// the agent, with the way in of the version, agreed to its operations, not refused. nil and why not – the
// text the model gets.
func (s *Service) integrationOf(ctx context.Context, agent string, fn driver.ScriptFunction, h how) (*bundleIntegration, string, error) {
	spec := fn.Access
	if spec == nil {
		return nil, "the integration " + fn.Integration + " is not in this version", nil
	}
	a := s.live().IntegrationAccessOf(access.AgentOf(ctx, agent), fn.Integration)
	switch {
	case a == nil:
		return nil, "nobody connected " + fn.Integration + " yet: the owner of the agent enters the access", nil
	case !integration.SameAuth(a.Auth, spec.Auth):
		return nil, "the access to " + fn.Integration + " was entered for another way in: the owner enters it again", nil
	case a.OpsDigest != spec.OpsDigest:
		return nil, "the owner of the agent has not agreed to what this version reads in " + fn.Integration, nil
	case a.State != "ok":
		return nil, fn.Integration + " refused the key: the owner of the agent enters it again", nil
	case a.Broken && !h.canary:
		return nil, "the integration " + fn.Integration + " is broken: its answers no longer match what was published; the owner of the agent fixes it", nil
	}
	owner := h.trialOwner
	if owner == "" {
		err := s.pool.QueryRow(ctx, `SELECT owner_id::text FROM agents WHERE name = $1`, agent).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "the agent is not published: an access counts for an agent of its owner", nil
		}
		if err != nil {
			return nil, "", err
		}
	}
	if owner != a.Owner {
		return nil, "the access to " + fn.Integration + " was entered by another owner: the owner of the agent enters it again", nil
	}
	return &bundleIntegration{Name: fn.Integration, AccessID: a.ID, Auth: spec.Auth, Prefixes: spec.Prefixes, OpsDigest: spec.OpsDigest}, "", nil
}
