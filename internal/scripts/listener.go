package scripts

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
)

// Handler is the listener of runners: GET /runner/v1/connect, a WebSocket with the token of a pool.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+runnerproto.Path, s.connect)
	return mux
}

// Server is the HTTP server of the listener with limits on what comes before the token.
func (s *Service) Server() *http.Server {
	return &http.Server{Addr: s.cfg.Listen, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10}
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, code)
}

// poolOf finds the pool of a token: every token is compared, in constant time.
func (s *Service) poolOf(tok string) (string, bool) {
	found := ""
	for t, pool := range s.cfg.Runners {
		if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
			found = pool
		}
	}
	return found, found != ""
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	pool, known := s.poolOf(tok)
	if !ok || !known {
		refuse(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.live().Pools[pool] == nil {
		refuse(w, http.StatusForbidden, "runner_unknown")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		refuse(w, http.StatusUpgradeRequired, "upgrade_required")
		return
	}
	select {
	case <-s.resting:
		refuse(w, http.StatusServiceUnavailable, "stopping")
		return
	default:
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(runnerproto.MaxRunnerFrame)
	// a runner serves the calls of every organization: each call carries its own
	if err := s.serve(tenant.System(r.Context(), tenant.Work), c, pool); err != nil && !errors.Is(err, context.Canceled) {
		s.log.Info("scripts: runner connection ended", "pool", pool, "err", err)
	}
}

// conn is one connection of a runner: its frames come through a channel, a lost connection cancels ctx.
type conn struct {
	c      *websocket.Conn
	frames chan runnerproto.Frame
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func (s *Service) serve(parent context.Context, c *websocket.Conn, pool string) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	rc := &conn{c: c, frames: make(chan runnerproto.Frame, 8), ctx: ctx, cancel: cancel}
	go func() {
		defer close(rc.frames)
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				cancel(err)
				return
			}
			f, err := runnerproto.Decode(b)
			if err != nil {
				cancel(err)
				return
			}
			rc.frames <- f
		}
	}()
	var hello runnerproto.Frame
	select {
	case f, ok := <-rc.frames:
		if !ok || f.T != runnerproto.THello || f.Instance == "" || len(f.Runtimes) == 0 {
			return fmt.Errorf("want hello, got %q", f.T)
		}
		hello = f
	case <-time.After(10 * time.Second):
		return fmt.Errorf("no hello")
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	db := context.WithoutCancel(ctx)
	if _, err := s.pool.Exec(db, `
		INSERT INTO script_runners (instance, pool, runtimes, version, egress, core, state) VALUES ($1, $2, $3, $4, $5, $6, 'idle')
		ON CONFLICT (instance) DO UPDATE SET pool = $2, runtimes = $3, version = $4, egress = $5, core = $6, state = 'idle', seen_at = now()`,
		hello.Instance, pool, hello.Runtimes, hello.Version, hello.Egress, s.Core); err != nil {
		return err
	}
	// the runner connects again after every call: its row stays, away, and cleaning forgets it a minute later
	defer func() {
		_, _ = s.pool.Exec(db, `UPDATE script_runners SET state = 'away', seen_at = now() WHERE instance = $1`, hello.Instance)
	}()
	go s.ping(rc, hello.Instance)

	for {
		if s.live().Pools[pool] == nil {
			_ = c.Close(websocket.StatusPolicyViolation, "the pool is gone")
			return nil
		}
		if !s.begin() {
			_ = c.Close(websocket.StatusGoingAway, "the core stops")
			return nil
		}
		id, err := s.claim(db, pool, hello)
		if err == nil {
			defer s.calls.Done()
			return s.run(rc, id, hello.Instance)
		}
		s.calls.Done()
		if !errors.Is(err, errNoCall) {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-s.resting:
		case <-s.callSignal():
		case <-time.After(poll):
		}
	}
}

func (s *Service) ping(rc *conn, instance string) {
	t := time.NewTicker(runnerproto.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-rc.ctx.Done():
			return
		case <-t.C:
			pctx, done := context.WithTimeout(rc.ctx, runnerproto.DeadAfter-runnerproto.PingEvery)
			err := rc.c.Ping(pctx)
			done()
			if err != nil {
				rc.cancel(fmt.Errorf("ping: %w", err))
				return
			}
			_, _ = s.pool.Exec(context.WithoutCancel(rc.ctx), `UPDATE script_runners SET seen_at = now() WHERE instance = $1`, instance)
		}
	}
}

// claim takes the call of the pool and runtimes whose agent was served longest ago, within the soft
// ceiling of calls of an agent at once, and marks it running for this runner.
func (s *Service) claim(ctx context.Context, pool string, hello runnerproto.Frame) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id, agent string
	var org uuid.UUID
	var timeoutMS int64
	var integ, generated bool
	err = tx.QueryRow(ctx, `
		SELECT c.id, c.agent, c.org_id, (c.bundle->'limits'->>'timeout_ms')::bigint, c.bundle ? 'integration', coalesce((c.bundle->>'generated')::boolean, false) FROM script_calls c
		LEFT JOIN script_fair f ON f.agent = c.agent AND f.org_id = c.org_id
		WHERE c.state = 'queued' AND c.runtime = ANY($1) AND $2 = ANY(c.pools) AND c.queued_until > now()
		  AND (SELECT count(*) FROM script_calls r WHERE r.agent = c.agent AND r.org_id = c.org_id AND r.state = 'running') < $3
		ORDER BY f.served_at NULLS FIRST, c.created_at
		LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, hello.Runtimes, pool, s.cfg.AgentCalls).Scan(&id, &agent, &org, &timeoutMS, &integ, &generated)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoCall
	}
	if err != nil {
		return "", err
	}
	// the pool may have dropped the agent since the call was queued: the replica checks its own registry;
	// the pool of generated code takes only functions of integrations, and those go nowhere else
	if !slices.Contains(s.live().PoolsOfFunction(access.AgentKey{Org: org, Name: agent}, integ, generated), pool) {
		if _, err := tx.Exec(ctx, `UPDATE script_calls SET state = 'failed', error = 'no_pool' WHERE id = $1`, id); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, chanDone, id)
		return "", errNoCall
	}
	if _, err := tx.Exec(ctx, `UPDATE script_calls SET state = 'running', pool = $2, instance = $3, core = $4, claimed_at = now(),
		deadline = now() + ($5 + 10000) * interval '1 millisecond' WHERE id = $1`, id, pool, hello.Instance, s.Core, timeoutMS); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO script_fair (agent, org_id, served_at) VALUES ($1, $2, now())
		ON CONFLICT (agent, org_id) DO UPDATE SET served_at = now()`, agent, org); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE script_runners SET state = 'busy' WHERE instance = $1`, hello.Instance); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// run gives a taken call to the runner and writes how it ended.
func (s *Service) run(rc *conn, id, instance string) error {
	db := context.WithoutCancel(rc.ctx)
	var b bundle
	var raw, args, rawInputs []byte
	var runtime, agent string
	var org uuid.UUID
	if err := s.pool.QueryRow(db, `SELECT bundle, args, runtime, agent, org_id, inputs FROM script_calls WHERE id = $1`, id).
		Scan(&raw, &args, &runtime, &agent, &org, &rawInputs); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return err
	}
	var inputs []queuedInput
	if err := json.Unmarshal(rawInputs, &inputs); err != nil {
		return err
	}
	files := make([]runnerproto.File, 0, len(b.Files))
	for _, f := range b.Files {
		files = append(files, runnerproto.File{Path: f.Path, Data: f.Text})
	}
	limits := b.Limits
	start := runnerproto.Frame{T: runnerproto.TStart, Call: id, Runtime: runtime, Entry: b.Entry, Files: files, Argv: b.Argv,
		Env: b.Env, Stdin: args, Limits: &limits, Endpoints: b.Endpoints}
	for _, in := range inputs {
		start.Inputs = append(start.Inputs, runnerproto.Input{Name: in.Name, Bytes: int64(len(in.Text)), SHA256: in.SHA256})
	}
	fail := func(reason string) error {
		_, _ = s.pool.Exec(db, `UPDATE script_calls SET state = 'failed', error = $2 WHERE id = $1 AND state = 'running'`, id, reason)
		_, _ = s.pool.Exec(db, `SELECT pg_notify($1, $2)`, chanDone, id)
		return nil
	}
	if err := send(rc, start); err != nil {
		return fail("aborted")
	}
	if err := sendInputs(rc, inputs); err != nil {
		return fail("aborted")
	}
	cancelled, stop := s.subscribe(chanCancel, id)
	defer stop()
	net := s.newNet(rc, access.AgentKey{Org: org, Name: agent}, b.Endpoints, b.Integration)
	defer net.stop()
	deadline := time.NewTimer(time.Duration(limits.TimeoutMS)*time.Millisecond + 10*time.Second)
	defer deadline.Stop()
	for {
		select {
		case f, ok := <-rc.frames:
			if !ok {
				return fail("aborted")
			}
			switch f.T {
			case runnerproto.TExit:
				res, _ := json.Marshal(struct {
					runnerproto.Frame
					Net *NetReport `json:"net,omitempty"`
				}{f, net.stop()})
				if _, err := s.pool.Exec(db, `UPDATE script_calls SET state = 'done', result = $2 WHERE id = $1 AND state = 'running'`, id, res); err != nil {
					return err
				}
				_, _ = s.pool.Exec(db, `SELECT pg_notify($1, $2)`, chanDone, id)
				_ = rc.c.Close(websocket.StatusNormalClosure, "")
				return nil
			case runnerproto.THTTPReq:
				if !net.take(f) {
					_ = rc.c.Close(websocket.StatusPolicyViolation, "request ids do not grow")
					return fail("aborted")
				}
			default:
				_ = rc.c.Close(websocket.StatusPolicyViolation, "unexpected frame")
				return fail("aborted")
			}
		case <-cancelled:
			_ = send(rc, runnerproto.Frame{T: runnerproto.TCancel})
			_ = rc.c.Close(websocket.StatusNormalClosure, "cancelled")
			return nil
		case <-deadline.C:
			_ = send(rc, runnerproto.Frame{T: runnerproto.TCancel})
			_ = rc.c.Close(websocket.StatusNormalClosure, "past the deadline")
			return fail("aborted")
		case <-rc.ctx.Done():
			return fail("aborted")
		}
	}
}

func send(rc *conn, f runnerproto.Frame) error {
	b, err := runnerproto.Encode(f)
	if err != nil {
		return err
	}
	ctx, done := context.WithTimeout(rc.ctx, 10*time.Second)
	defer done()
	return rc.c.Write(ctx, websocket.MessageText, b)
}

// sendInputs sends the files of a call after its start, each in input frames to its end.
func sendInputs(rc *conn, inputs []queuedInput) error {
	for _, in := range inputs {
		data := in.Text
		for end := false; !end; {
			n := min(len(data), runnerproto.MaxInputChunk)
			end = n == len(data)
			if err := send(rc, runnerproto.Frame{T: runnerproto.TInput, Name: in.Name, Data: data[:n], End: end}); err != nil {
				return err
			}
			data = data[n:]
		}
	}
	return nil
}
