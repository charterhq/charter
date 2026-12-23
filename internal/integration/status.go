package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
)

// CheckPeriod is how often a replica checks the servers and secrets of the registry.
const CheckPeriod = 5 * time.Minute

// StatusFunction is a function of a server as its last check saw it.
type StatusFunction struct {
	Ref          string `json:"ref"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Read         bool   `json:"read"`
	ReadOnlyHint bool   `json:"read_only_hint"`
}

// ReplicaID names a replica: its host and a suffix of this start.
func ReplicaID() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "agentd"
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return host + "-" + hex.EncodeToString(b)
}

// Checks checks the servers and secrets of the registry from one replica: at start, after a new
// generation and every 5 minutes. A status depends on the secrets of the replica, so every replica
// writes its own rows; writing them changes neither the revision nor a generation.
type Checks struct {
	Live    *Live
	Store   *secret.Store
	Pool    *pgxpool.Pool
	Check   Checker
	Replica string
	Mask    func(string) string
	Log     *slog.Logger
}

// Run checks until ctx ends.
func (c *Checks) Run(ctx context.Context) {
	t := time.NewTicker(CheckPeriod)
	defer t.Stop()
	for {
		if err := c.Once(ctx); err != nil && ctx.Err() == nil {
			c.Log.Warn("integrations check failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.Live.Changed():
		}
	}
}

// Once checks every server and secret of the current snapshot and writes the statuses.
func (c *Checks) Once(ctx context.Context) error {
	ctx = tenant.System(ctx, tenant.Work) // the statuses of the installation, the keys of every organization
	if c.Mask == nil {
		c.Mask = func(s string) string { return s }
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	snap := c.Live.Snapshot()
	agents, err := PublishedAgents(ctx, c.Pool)
	if err != nil {
		return err
	}
	var secrets, servers []string
	for _, sec := range snap.Secrets {
		secrets = append(secrets, sec.Name)
		status, reason, fallback := c.secretStatus(ctx, snap, sec, agents)
		if _, err := c.Pool.Exec(ctx, `
			INSERT INTO integration_status (kind, name, replica, status, reason, fallback_agents, checked_at)
			VALUES ('secret', $1, $2, $3, $4, $5, now())
			ON CONFLICT (kind, name, replica) DO UPDATE SET status = $3, reason = $4, fallback_agents = $5, checked_at = now()`,
			sec.Name, c.Replica, status, c.Mask(reason), fallback); err != nil {
			return err
		}
	}
	for _, srv := range snap.Servers {
		servers = append(servers, srv.Name)
		status, reason, fns := c.serverStatus(ctx, snap, srv)
		var raw []byte
		var hash *string
		if fns != nil {
			raw, _ = json.Marshal(fns)
			sum := sha256.Sum256(raw)
			h := "sha256:" + hex.EncodeToString(sum[:])
			hash = &h
		}
		// the list of functions is written only when it changed
		if _, err := c.Pool.Exec(ctx, `
			INSERT INTO integration_status (kind, name, replica, status, reason, functions, functions_hash, checked_at)
			VALUES ('server', $1, $2, $3, $4, $5, $6, now())
			ON CONFLICT (kind, name, replica) DO UPDATE SET status = $3, reason = $4, checked_at = now(),
			    functions = CASE WHEN $6::text IS NULL OR integration_status.functions_hash IS DISTINCT FROM $6
			                     THEN coalesce($5, integration_status.functions) ELSE integration_status.functions END,
			    functions_hash = coalesce($6, integration_status.functions_hash)`,
			srv.Name, c.Replica, status, c.Mask(reason), raw, hash); err != nil {
			return err
		}
	}
	if _, err := c.Pool.Exec(ctx, `
		DELETE FROM integration_status WHERE checked_at < now() - interval '1 day'
		   OR replica = $1 AND (kind = 'server' AND NOT (name = ANY($2)) OR kind = 'secret' AND NOT (name = ANY($3)))`,
		c.Replica, servers, secrets); err != nil {
		return err
	}
	return nil
}

// secretStatus reads a secret for its status: a template for every agent that uses it.
func (c *Checks) secretStatus(ctx context.Context, snap *Snapshot, sec *Secret, agents []PublishedAgent) (string, string, []string) {
	r, err := secret.ParseRef(sec.Ref)
	if err != nil {
		return secret.StatusError, err.Error(), nil
	}
	if !r.Template {
		if _, err := c.Store.Fresh(ctx, r); err != nil {
			return statusOf(err)
		}
		// a failed read keeps the last value and gives no error: the store still knows it failed
		if st, reason := c.Store.Status(r); st == secret.StatusError {
			return st, reason, nil
		}
		return secret.StatusOK, "", nil
	}
	fallbackAgents := []string{}
	var missing, failed []string
	for _, srv := range snap.Servers {
		if srv.Auth.Type != AuthAgentHeader || srv.Auth.Secret != sec.Name {
			continue
		}
		for _, agent := range agentsOf(snap, srv, agents) {
			k, err := snap.KeyOf(ctx, c.Store, srv, agent)
			switch {
			case err == nil && c.keyFailed(snap, srv, agent, k):
				failed = append(failed, agent)
			case err == nil && k.ViaFallback:
				fallbackAgents = append(fallbackAgents, agent)
			case err == nil:
			case errors.Is(err, secret.ErrNoValue):
				missing = append(missing, agent)
			default:
				failed = append(failed, agent)
			}
		}
	}
	sort.Strings(fallbackAgents)
	switch {
	case len(failed) > 0:
		return secret.StatusError, "cannot read the key of " + strings.Join(failed, ", "), fallbackAgents
	case len(missing) > 0:
		return secret.StatusMissing, "no key for " + strings.Join(missing, ", "), fallbackAgents
	}
	return secret.StatusOK, "", fallbackAgents
}

// keyFailed says whether the last read of the key an agent gets failed: KeyOf answers from the cache,
// which keeps the last value while the backend fails.
func (c *Checks) keyFailed(snap *Snapshot, srv *Server, agent string, k Key) bool {
	name := srv.Auth.Secret
	if k.ViaFallback {
		name = srv.Auth.Fallback
	}
	sec, ok := snap.SecretOf(name)
	if !ok {
		return false
	}
	r, err := secret.ParseRef(sec.Ref)
	if err != nil {
		return false
	}
	if r.Template {
		r = r.Expand(agent)
	}
	st, _ := c.Store.Status(r)
	return st == secret.StatusError
}

func statusOf(err error) (string, string, []string) {
	switch {
	case err == nil:
		return secret.StatusOK, "", nil
	case errors.Is(err, secret.ErrNoValue):
		return secret.StatusMissing, "no value", nil
	}
	return secret.StatusError, err.Error(), nil
}

// serverStatus lists a server with the shared or fallback key.
func (c *Checks) serverStatus(ctx context.Context, snap *Snapshot, srv *Server) (string, string, []StatusFunction) {
	if c.Check == nil {
		return secret.StatusUnchecked, "servers are not checked here", nil
	}
	if _, err := snap.KeyOf(ctx, c.Store, srv, ""); err != nil {
		if errors.Is(err, ErrNothingToCheck) {
			return secret.StatusUnknown, err.Error(), nil
		}
		return secret.StatusError, "no key: " + err.Error(), nil
	}
	header := func(ctx context.Context, _ string) (string, string, string, error) {
		k, err := snap.KeyOf(ctx, c.Store, srv, "")
		return k.Name, k.Value, k.Origin, err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	defs, err := c.Check(cctx, srv, header)
	if err != nil {
		return secret.StatusError, err.Error(), nil
	}
	fns := []StatusFunction{}
	for _, d := range defs {
		ref, fn, ok := snap.RefOf(srv, d.Name)
		if !ok {
			continue
		}
		fns = append(fns, StatusFunction{Ref: ref, Name: fn, Description: c.Mask(d.Description), Read: srv.IsRead(ref, fn), ReadOnlyHint: d.ReadOnlyHint})
	}
	sort.Slice(fns, func(i, j int) bool {
		return fns[i].Ref+"."+fns[i].Name < fns[j].Ref+"."+fns[j].Name
	})
	fns = slices.Clip(fns)
	return secret.StatusOK, "", fns
}
