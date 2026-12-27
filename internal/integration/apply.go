package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/secret"
)

// Options of an apply.
type Options struct {
	DryRun, Prune, Takeover, Unbind bool
	// Revision is the revision the caller expects the registry to have now ("none" before the first
	// apply); Expect is the revision the file must give.
	Revision, Expect string
	// OnlyIfEmpty applies only to a registry nothing was applied to (agentd integrations apply).
	OnlyIfEmpty bool
}

// HeaderFunc gives the key header of a request to a server for an agent ("" is the shared key).
type HeaderFunc func(ctx context.Context, agent string) (name, value, origin string, err error)

// Checker lists the functions of a server with a key: main passes a closure over the MCP client.
type Checker func(ctx context.Context, srv *Server, header HeaderFunc) ([]driver.ToolDef, error)

// Env is what apply needs from the installation.
type Env struct {
	Store *secret.Store
	// Check lists a server; nil checks nothing over the network.
	Check       Checker
	StepTimeout time.Duration
	// SecretsDir is CHARTER_SECRETS_DIR, for the "one value, two refs" warning.
	SecretsDir string
	// Mask masks what goes into the answer, statuses and the audit.
	Mask func(string) string
	Log  *slog.Logger
}

// Result is the answer of an apply.
type Result struct {
	Applied      bool           `json:"applied"`
	Unchanged    bool           `json:"unchanged"`
	Skipped      bool           `json:"skipped,omitempty"`
	BaseRevision string         `json:"base_revision"`
	Revision     string         `json:"revision"`
	Source       string         `json:"source"`
	Diff         Diff           `json:"diff"`
	Secrets      []SecretReport `json:"secrets"`
	Servers      []ServerReport `json:"servers"`
	Agents       []AgentReport  `json:"agents"`
	LoopAccess   []Access       `json:"loop_access"`
	Unreferenced []string       `json:"unreferenced_bindings"`
	TwoRefs      []string       `json:"two_refs"`
	Warnings     []string       `json:"warnings"`
	// SkillSources are the skill sources of the file: name and address.
	SkillSources []SkillSourceReport `json:"skill_sources"`
	// Pools are the pools of script runners of the file.
	Pools []PoolReport `json:"script_pools"`
	// Endpoints are the HTTP endpoints of the file scripts read through the core.
	Endpoints []EndpointReport `json:"http_endpoints"`
	// Systems are the systems of the file owners connect their agents to.
	Systems []SystemReport   `json:"systems"`
	checked map[string][]def `json:"-"`
}

// PoolReport is a pool of script runners of the file as apply reports it.
type PoolReport struct {
	Name   string   `json:"name"`
	Agents []string `json:"agents"`
}

// SkillSourceReport is a skill source of the file as apply reports it.
type SkillSourceReport struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Auth string `json:"auth"`
}

// Diff is what an apply changes.
type Diff struct {
	Servers struct {
		Added   []string `json:"added"`
		Changed []string `json:"changed"`
		Removed []string `json:"removed"`
	} `json:"mcp_servers"`
	Secrets struct {
		Added   []string        `json:"added"`
		Changed []string        `json:"changed"`
		Removed []string        `json:"removed"`
		Bound   []BindingChange `json:"bound"`
		Rebound []BindingChange `json:"rebound"`
	} `json:"secrets"`
	Access struct {
		Added       []Access      `json:"added"`
		Removed     []Access      `json:"removed"`
		Invalidated []Invalidated `json:"invalidated"`
	} `json:"access"`
	Systems struct {
		Added   []string `json:"added"`
		Changed []string `json:"changed"`
		Removed []string `json:"removed"`
	} `json:"systems"`
	ReadDescriptionsChanged []string `json:"read_descriptions_changed"`
}

// Invalidated is an access that leads to another server after the apply.
type Invalidated struct {
	Access
	LeadsTo string `json:"leads_to"`
}

// SecretReport is the status of a secret reference.
type SecretReport struct {
	Name           string   `json:"name"`
	Ref            string   `json:"ref"`
	Backend        string   `json:"backend"`
	Status         string   `json:"status"`
	Reason         string   `json:"reason,omitempty"`
	FallbackAgents []string `json:"fallback_agents"`
}

// ServerReport is the status of a server.
type ServerReport struct {
	Name      string   `json:"name"`
	Status    string   `json:"status"`
	Reason    string   `json:"reason,omitempty"`
	Functions int      `json:"functions"`
	Mutating  []string `json:"mutating"`
}

// AgentReport is what an agent declares, sees and misses.
type AgentReport struct {
	Agent               string              `json:"agent"`
	Declared            []string            `json:"declared"`
	Visible             map[string][]string `json:"visible"`
	Missing             []string            `json:"missing"`
	MutatingDeclared    []string            `json:"mutating_declared"`
	ActsWithoutApproval []ActWithout        `json:"acts_without_approval"`
}

// ActWithout is an action that runs without a person approving it.
type ActWithout struct {
	Scenario                 string `json:"scenario"`
	Function                 string `json:"function"`
	DeniedByApprovalRequired bool   `json:"denied_by_approval_required"`
}

// def is a function a server listed, by its package name.
type def struct {
	tool        string
	description string
}

// Apply checks a file and applies it all or nothing.
func Apply(ctx context.Context, pool *pgxpool.Pool, body []byte, who Caller, opt Options, env Env) (*Result, error) {
	if env.Mask == nil {
		env.Mask = func(s string) string { return s }
	}
	if env.Log == nil {
		env.Log = slog.New(slog.DiscardHandler)
	}
	f, err := ParseFile(body)
	if err != nil {
		return nil, err
	}
	cur, err := LoadSnapshot(ctx, pool)
	if err != nil {
		return nil, err
	}
	agents, err := PublishedAgents(ctx, pool)
	if err != nil {
		return nil, err
	}
	d, perr := Check(f, CheckEnv{BackendOn: env.Store.On, StepTimeout: env.StepTimeout, PackageRefs: PackageRefs(agents)})
	if perr != nil {
		return nil, perr
	}
	plan := planBindings(d, cur.Bindings)
	if rerr := rights(who, opt, plan); rerr != nil {
		return nil, rerr
	}
	snap := d.snapshot(cur.Bindings, agents)
	res := &Result{Source: d.Source, Unreferenced: plan.unreferenced, TwoRefs: twoRefs(d, env.SecretsDir),
		Secrets: []SecretReport{}, Servers: []ServerReport{}, Agents: []AgentReport{}, LoopAccess: []Access{}, Warnings: []string{}}
	res.Diff.Secrets.Bound, res.Diff.Secrets.Rebound = plan.bound, plan.rebound
	// secrets and servers: read and checked over the network only for pairs bound before this apply
	values, short := readSecrets(ctx, d, snap, plan, agents, env, res)
	if len(short) > 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "the integrations file has problems", short...)
	}
	checkServers(ctx, d, snap, plan, values, env, res)
	breakdown(snap, agents, res)
	res.Warnings = append(res.Warnings, warnings(d, snap, agents, res)...)
	for _, a := range d.Access {
		if a.Via == ViaLoop {
			res.LoopAccess = append(res.LoopAccess, a)
		}
	}
	res.Pools = []PoolReport{}
	for _, p := range d.Pools {
		agents := p.Agents
		if p.AnyAgent {
			agents = []string{"*"}
		}
		res.Pools = append(res.Pools, PoolReport{Name: p.Name, Agents: agents})
	}
	res.Endpoints = []EndpointReport{}
	for _, e := range d.Endpoints {
		agents := e.Agents
		if e.AnyAgent {
			agents = []string{"*"}
		}
		res.Endpoints = append(res.Endpoints, EndpointReport{Name: e.Name, Origin: e.Origin, Prefixes: e.Prefixes, Secret: e.Auth.Secret, Agents: agents})
	}
	res.Warnings = append(res.Warnings, endpointWarnings(d)...)
	res.Systems = []SystemReport{}
	for _, s := range d.Systems {
		res.Systems = append(res.Systems, s.report())
	}
	res.Warnings = append(res.Warnings, systemWarnings(d)...)
	res.SkillSources = []SkillSourceReport{}
	for _, s := range d.SkillSources {
		res.SkillSources = append(res.SkillSources, SkillSourceReport{Name: s.Name, URL: s.URL, Auth: s.Auth.Type})
	}
	return res, write(ctx, pool, d, who, opt, plan, res, env)
}

// snapshot is the registry the file describes, with the bindings it leaves and the naming set.
func (d *Desired) snapshot(bindings map[string]Binding, agents []PublishedAgent) *Snapshot {
	s := Snapshot{Servers: map[string]*Server{}, Secrets: map[string]*Secret{}, Access: d.Access, Bindings: bindings, Source: d.Source}
	for _, srv := range d.Servers {
		s.Servers[srv.Name] = srv
	}
	for _, sec := range d.Secrets {
		s.Secrets[sec.Name] = sec
	}
	s.Refs = namingSet(d.Servers, d.Access, PackageRefs(agents))
	return NewSnapshot(s)
}

// agentsOf are the published agents that declare a ref the server serves and that the server admits.
func agentsOf(snap *Snapshot, srv *Server, agents []PublishedAgent) []string {
	var out []string
	for _, a := range agents {
		if !srv.Admits(access.DefaultAgent(a.Name)) {
			continue
		}
		for _, ref := range a.Refs() {
			if got, ok := snap.Resolve(ref); ok && got == srv {
				out = append(out, a.Name)
				break
			}
		}
	}
	return out
}

// readSecrets reads the values of bound secrets, a template for the agents that use it. A value shorter
// than 8 characters refuses the file; a missing value or a failure is a status and a warning.
func readSecrets(ctx context.Context, d *Desired, snap *Snapshot, plan bindingPlan, agents []PublishedAgent, env Env,
	res *Result) (map[string]string, []Problem) {
	values := map[string]string{}
	var short []Problem
	for i, s := range d.Secrets {
		r := d.refs[s.Name]
		rep := SecretReport{Name: s.Name, Ref: s.Ref, Backend: r.Backend, FallbackAgents: []string{}}
		if !plan.pairs[r.Canonical()] {
			rep.Status, rep.Reason = secret.StatusUnchecked, "new binding, applied by the platform team"
			// a db value is in the database of the core: whether it is there says nothing to anybody else
			if r.Backend == secret.BackendDB && !r.Template {
				if _, err := env.Store.Fresh(ctx, r); errors.Is(err, secret.ErrNoValue) {
					rep.Status, rep.Reason = secret.StatusMissing, "no value yet: agentctl secrets set "+r.Path
				}
			}
			res.Secrets = append(res.Secrets, rep)
			continue
		}
		if !r.Template {
			v, err := env.Store.Fresh(ctx, r)
			switch {
			case err == nil:
				rep.Status, values[s.Name] = secret.StatusOK, v
			case errors.Is(err, secret.ErrTooShort):
				short = append(short, Problem{Path: fmt.Sprintf("secrets[%d]", i), Msg: fmt.Sprintf("the value of %s is shorter than %d characters", s.Ref, secret.MinValueLen)})
				rep.Status = secret.StatusError
			case errors.Is(err, secret.ErrNoValue) && r.Backend == secret.BackendDB:
				rep.Status, rep.Reason = secret.StatusMissing, "no value yet: agentctl secrets set "+r.Path
			case errors.Is(err, secret.ErrNoValue):
				rep.Status, rep.Reason = secret.StatusMissing, "no value yet"
			default:
				rep.Status, rep.Reason = secret.StatusError, env.Mask(err.Error())
			}
			res.Secrets = append(res.Secrets, rep)
			continue
		}
		// a template: one value per agent that declares a ref of a server reading it
		var fallback *secret.Ref
		var users []string
		for _, srv := range d.Servers {
			if srv.Auth.Type == AuthAgentHeader && srv.Auth.Secret == s.Name {
				users = append(users, agentsOf(snap, srv, agents)...)
				if fb, ok := d.refs[srv.Auth.Fallback]; ok && plan.pairs[fb.Canonical()] {
					fallback = &fb
				}
			}
		}
		slices.Sort(users)
		users = slices.Compact(users)
		rep.Status = secret.StatusOK
		var missing, failed []string
		for _, agent := range users {
			_, err := env.Store.Fresh(ctx, r.Expand(agent))
			switch {
			case err == nil:
			case errors.Is(err, secret.ErrTooShort):
				short = append(short, Problem{Path: fmt.Sprintf("secrets[%d]", i), Msg: fmt.Sprintf("the value of %s for %s is shorter than %d characters", s.Ref, agent, secret.MinValueLen)})
			case errors.Is(err, secret.ErrNoValue) && fallback != nil:
				rep.FallbackAgents = append(rep.FallbackAgents, agent)
			case errors.Is(err, secret.ErrNoValue):
				missing = append(missing, agent)
			default:
				failed = append(failed, agent)
			}
		}
		switch {
		case len(failed) > 0:
			rep.Status, rep.Reason = secret.StatusError, "cannot read the key of "+strings.Join(failed, ", ")
		case len(missing) > 0:
			rep.Status, rep.Reason = secret.StatusMissing, "no key for "+strings.Join(missing, ", ")
		}
		res.Secrets = append(res.Secrets, rep)
	}
	return values, short
}

// checkServers lists the servers whose keys are bound pairs, with the shared key or the fallback.
func checkServers(ctx context.Context, d *Desired, snap *Snapshot, plan bindingPlan, values map[string]string, env Env, res *Result) {
	res.checked = map[string][]def{}
	for _, srv := range d.Servers {
		rep := ServerReport{Name: srv.Name, Mutating: []string{}}
		key := srv.Auth.Secret
		if srv.Auth.Type == AuthAgentHeader {
			key = srv.Auth.Fallback
		}
		var header HeaderFunc
		switch {
		case srv.Auth.Type == AuthNone:
			header = func(context.Context, string) (string, string, string, error) { return "", "", srv.Origin, nil }
		case key == "":
			rep.Status, rep.Reason = secret.StatusUnknown, "nothing to check with: no shared or fallback key"
		case !plan.pairs[d.refs[key].Canonical()]:
			rep.Status, rep.Reason = secret.StatusUnchecked, "new binding, checked by the replicas after apply"
		case values[key] == "":
			rep.Status, rep.Reason = secret.StatusUnknown, "the key of the check is not read"
		default:
			v := values[key]
			header = func(context.Context, string) (string, string, string, error) {
				return srv.Auth.HeaderName(), scheme(srv.Auth.Scheme, v), srv.Origin, nil
			}
		}
		if header != nil && env.Check == nil {
			rep.Status, rep.Reason, header = secret.StatusUnchecked, "servers are not checked here", nil
		}
		if header != nil {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defs, err := env.Check(cctx, srv, header)
			cancel()
			if err != nil {
				rep.Status, rep.Reason = secret.StatusError, env.Mask(err.Error())
			} else {
				rep.Status, rep.Functions = secret.StatusOK, len(defs)
				for _, df := range defs {
					ref, fn, ok := snap.RefOf(srv, df.Name)
					if !ok {
						continue
					}
					tool := ref + "." + fn
					res.checked[srv.Name] = append(res.checked[srv.Name], def{tool: tool, description: env.Mask(df.Description)})
					if !srv.IsRead(ref, fn) {
						rep.Mutating = append(rep.Mutating, tool)
					}
				}
				sort.Strings(rep.Mutating)
			}
		}
		res.Servers = append(res.Servers, rep)
	}
}

func scheme(s, v string) string {
	if s == "" {
		return v
	}
	return s + " " + v
}

// breakdown is what every published agent that declares a ref of the file declares, sees and misses.
func breakdown(snap *Snapshot, agents []PublishedAgent, res *Result) {
	for _, a := range agents {
		var declared []string
		served := false
		for _, ref := range a.Refs() {
			if _, ok := snap.Resolve(ref); ok {
				served = true
			}
		}
		if !served {
			continue
		}
		rep := AgentReport{Agent: a.Name, Visible: map[string][]string{PathLoop: {}, PathAction: {}}, Missing: []string{},
			MutatingDeclared: []string{}, ActsWithoutApproval: []ActWithout{}}
		add := func(t string) {
			if !slices.Contains(declared, t) {
				declared = append(declared, t)
			}
		}
		for _, s := range a.Scenarios {
			for _, t := range s.Tools {
				for _, x := range expand(t, snap, res.checked) {
					add(x)
				}
			}
			for _, x := range s.Acting() {
				add(x.Function)
			}
		}
		sort.Strings(declared)
		for _, t := range declared {
			ref, fn := SplitTool(t)
			if fn == "*" {
				continue
			}
			if k := access.DefaultAgent(a.Name); snap.With(a.Systems).BySystem(k, "", ref, fn) {
				snap := snap.With(a.Systems)
				switch "" {
				case snap.SystemReason(k, "", ref, fn, PathLoop):
					rep.Visible[PathLoop] = append(rep.Visible[PathLoop], t)
				case snap.SystemReason(k, "", ref, fn, PathAction):
					rep.Visible[PathAction] = append(rep.Visible[PathAction], t)
				default:
					rep.Missing = append(rep.Missing, t)
				}
				continue
			}
			loop, act := snap.Visible(access.DefaultAgent(a.Name), ref, fn, PathLoop), snap.Visible(access.DefaultAgent(a.Name), ref, fn, PathAction)
			if loop.Reason == "" {
				rep.Visible[PathLoop] = append(rep.Visible[PathLoop], t)
			}
			if act.Reason == "" {
				rep.Visible[PathAction] = append(rep.Visible[PathAction], t)
			}
			if loop.Reason != "" && act.Reason != "" {
				rep.Missing = append(rep.Missing, t)
			}
			if !act.Read && act.Server != nil {
				rep.MutatingDeclared = append(rep.MutatingDeclared, t)
			}
		}
		for _, s := range a.Scenarios {
			for _, x := range s.Acting() {
				if x.Approval {
					continue
				}
				ref, fn := SplitTool(x.Function)
				g, ok := snap.Grant(access.DefaultAgent(a.Name), ref, fn)
				rep.ActsWithoutApproval = append(rep.ActsWithoutApproval, ActWithout{Scenario: s.Name, Function: x.Function,
					DeniedByApprovalRequired: ok && g.Approval == ApprovalRequired})
			}
		}
		rep.Declared = declared
		res.Agents = append(res.Agents, rep)
	}
}

// expand turns ref.* into the functions the server listed for it, when it was checked.
func expand(t string, snap *Snapshot, checked map[string][]def) []string {
	ref, fn := SplitTool(t)
	if fn != "*" {
		return []string{t}
	}
	srv, ok := snap.Resolve(ref)
	if !ok || len(checked[srv.Name]) == 0 {
		return []string{t}
	}
	var out []string
	for _, d := range checked[srv.Name] {
		if r, _ := SplitTool(d.tool); r == ref {
			out = append(out, d.tool)
		}
	}
	return out
}

// warnings of an apply that do not refuse it.
func warnings(d *Desired, snap *Snapshot, agents []PublishedAgent, res *Result) []string {
	var out []string
	published := map[string]bool{}
	for _, a := range agents {
		published[a.Name] = true
	}
	listed := map[string]bool{}
	for _, defs := range res.checked {
		for _, df := range defs {
			listed[df.tool] = true
		}
	}
	warned := map[string]bool{}
	for _, a := range d.Access {
		if !published[a.Agent] && !warned[a.Agent] {
			warned[a.Agent] = true
			out = append(out, fmt.Sprintf("access %s: no published agent with this name", a.Agent))
		}
		srv := snap.Servers[a.Server]
		if srv != nil && srv.IsRead(a.Ref, a.Function) {
			out = append(out, fmt.Sprintf("access %s %s.%s: the function is in read, access is not needed", a.Agent, a.Ref, a.Function))
		}
		if srv != nil && len(res.checked[srv.Name]) > 0 && !listed[a.Ref+"."+a.Function] {
			out = append(out, fmt.Sprintf("access %s %s.%s: server %s does not list this function", a.Agent, a.Ref, a.Function, a.Server))
		}
	}
	for _, srv := range d.Servers {
		if srv.Auth.Type == AuthHeader && srv.AnyAgent {
			refs := strings.Join(srv.Refs, ", ")
			if srv.Gateway {
				refs = "any ref"
			}
			out = append(out, fmt.Sprintf(`server %s: auth header with agents "*": every agent that declares %s reads with the shared key`, srv.Name, refs))
		}
	}
	for _, s := range res.Secrets {
		if s.Status == secret.StatusMissing || s.Status == secret.StatusError {
			out = append(out, fmt.Sprintf("secret %s: %s (%s)", s.Name, s.Reason, s.Status))
		}
	}
	for _, s := range d.Secrets {
		if r := d.refs[s.Name]; r.Template && !r.OwnPrefix() {
			out = append(out, fmt.Sprintf("secret %s: in %s {agent} is not a whole last segment under a prefix of its own "+
				"(mcp/agents/{agent}, CHARTER_SECRET_MCP_AGENT_{agent}): a value under it goes to the server when an agent gets that name", s.Name, s.Ref))
		}
	}
	for _, a := range res.Agents {
		for _, w := range a.ActsWithoutApproval {
			if w.DeniedByApprovalRequired {
				out = append(out, fmt.Sprintf("agent %s: %s acts with %s without an approval, the access needs one (approval: required): it will be refused",
					a.Agent, w.Scenario, w.Function))
			}
		}
	}
	return out
}

// addedNames are the names of the file an organization has given to a system of its own, by name: an earlier core does not
// know that one and would send its keys to the server of the file.
func addedNames(ctx context.Context, tx pgx.Tx, systems []*System) ([]string, error) {
	names := make([]string, 0, len(systems))
	for _, s := range systems {
		names = append(names, s.Name)
	}
	var mode string
	if err := tx.QueryRow(ctx, `SELECT coalesce(current_setting('charter.mode', true), '')`).Scan(&mode); err != nil {
		return nil, err
	}
	set := func(m string) error {
		_, err := tx.Exec(ctx, `SELECT set_config('charter.mode', $1, true)`, m)
		return err
	}
	if err := set("system"); err != nil { // the rows of every organization, for this one look
		return nil, err
	}
	var taken []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT name ORDER BY name), '{}') FROM org_systems WHERE name = ANY($1)`, names).Scan(&taken); err != nil {
		return nil, err
	}
	return taken, set(mode)
}

// keylessSince is the migration of the release that knows systems without a key and those of organizations.
const keylessSince = 87

// write runs the transaction of an apply: sources, revisions, thresholds, the diff and the writes.
func write(ctx context.Context, pool *pgxpool.Pool, d *Desired, who Caller, opt Options, plan bindingPlan, res *Result, env Env) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	st, err := loadState(ctx, tx, true)
	if err != nil {
		return err
	}
	base := st.Revision
	if base == "" {
		base = NoRevision
	}
	target := Revision(d.Source, d.Servers, d.Secrets, d.Access, d.SkillSources, d.Pools, d.Endpoints, d.Owners, d.Systems, d.LinksFor)
	res.BaseRevision, res.Revision = base, target
	if opt.OnlyIfEmpty && base != NoRevision {
		res.Skipped = true
		return nil
	}
	if st.Source != nil && *st.Source != d.Source && !opt.Takeover {
		return refuse(http.StatusConflict, "source_mismatch",
			fmt.Sprintf("the registry comes from %q, the file is %q: the platform team takes it over with --takeover", *st.Source, d.Source))
	}
	if target == base {
		res.Unchanged = true
		if opt.Expect != "" && opt.Expect != target {
			return refuse(http.StatusConflict, "expect_mismatch", fmt.Sprintf("the file gives %s, not %s", target, opt.Expect))
		}
		return nil
	}
	taken, err := addedNames(ctx, tx, d.Systems)
	if err != nil {
		return err
	}
	if keyless := slices.ContainsFunc(d.Systems, (*System).Keyless); keyless || len(taken) > 0 {
		cores, err := replica.List(ctx, pool)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cores, func(c replica.View) bool { return !c.Lost && c.Schema < keylessSince }) {
			return refuse(http.StatusConflict, "core_updating", "an earlier core is still at work here and does not know systems without a key and systems of organizations: try again in a few minutes")
		}
	}
	for _, n := range taken {
		res.Warnings = append(res.Warnings, fmt.Sprintf("system %s: an organization added one of its own by this name and goes on with it", n))
	}
	if opt.Revision != "" && opt.Revision != base {
		return refuse(http.StatusConflict, "revision_mismatch", fmt.Sprintf("the registry is at %s, not %s: apply the file again after a dry run", base, opt.Revision))
	}
	if opt.Expect != "" && opt.Expect != target {
		return refuse(http.StatusConflict, "expect_mismatch", fmt.Sprintf("the file gives %s, not %s", target, opt.Expect))
	}
	servers, err := loadServers(ctx, tx)
	if err != nil {
		return err
	}
	secrets, err := loadSecrets(ctx, tx)
	if err != nil {
		return err
	}
	access, err := loadAccess(ctx, tx)
	if err != nil {
		return err
	}
	systems, err := loadSystems(ctx, tx, "")
	if err != nil {
		return err
	}
	removedAccess := diff(d, servers, secrets, access, res)
	diffSystems(d, systems, res)
	if err := readDescriptions(ctx, tx, d, res); err != nil {
		return err
	}
	if !opt.Prune {
		if why := overThreshold(len(servers), len(access), len(systems), res, removedAccess); why != "" {
			e := refuse(http.StatusConflict, "prune_required", why+": pass --prune to remove them")
			e.Extra = map[string]any{"removed": map[string]any{"mcp_servers": res.Diff.Servers.Removed, "secrets": res.Diff.Secrets.Removed, "systems": res.Diff.Systems.Removed},
				"access_removed": removedAccess}
			return e
		}
	}
	if opt.DryRun {
		return nil
	}
	if err := writeObjects(ctx, tx, d, who, res, plan, opt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE integrations_state SET source_id = $1, revision = $2, generation = generation + 1, applied_by = $3, applied_at = now()`,
		d.Source, target, who.Name); err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]any{"source": d.Source, "base_revision": base, "revision": target, "diff": res.Diff,
		"unbound": unbound(opt, plan)})
	if err := audit.Write(ctx, tx, (audit.Actor{Name: who.Name, Account: who.Account}).Entry(audit.IntegrationsApply, d.Source,
		json.RawMessage(env.Mask(string(details))))); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	res.Applied = true
	return nil
}

func unbound(opt Options, plan bindingPlan) []string {
	if opt.Unbind {
		return plan.unreferenced
	}
	return []string{}
}

// diff fills the diff of the result and returns the access an apply removes, the access of removed
// servers included.
func diff(d *Desired, servers []*Server, secrets []*Secret, access []Access, res *Result) []Access {
	dx := &res.Diff
	dx.Servers.Added, dx.Servers.Changed, dx.Servers.Removed = []string{}, []string{}, []string{}
	dx.Secrets.Added, dx.Secrets.Changed, dx.Secrets.Removed = []string{}, []string{}, []string{}
	dx.Access.Added, dx.Access.Removed, dx.Access.Invalidated = []Access{}, []Access{}, []Invalidated{}
	dx.ReadDescriptionsChanged = []string{}
	if dx.Secrets.Bound == nil {
		dx.Secrets.Bound = []BindingChange{}
	}
	if dx.Secrets.Rebound == nil {
		dx.Secrets.Rebound = []BindingChange{}
	}
	cur := map[string]*Server{}
	for _, s := range servers {
		if s.Owner == OwnerFile {
			cur[s.Name] = s
		}
	}
	want := map[string]*Server{}
	for _, s := range d.Servers {
		want[s.Name] = s
		switch c := cur[s.Name]; {
		case c == nil:
			dx.Servers.Added = append(dx.Servers.Added, s.Name)
		case !reflect.DeepEqual(serverRev(c), serverRev(s)):
			dx.Servers.Changed = append(dx.Servers.Changed, s.Name)
		}
	}
	for name := range cur {
		if want[name] == nil {
			dx.Servers.Removed = append(dx.Servers.Removed, name)
		}
	}
	sort.Strings(dx.Servers.Removed)
	curSec := map[string]*Secret{}
	for _, s := range secrets {
		if s.Owner == OwnerFile {
			curSec[s.Name] = s
		}
	}
	wantSec := map[string]bool{}
	for _, s := range d.Secrets {
		wantSec[s.Name] = true
		switch c := curSec[s.Name]; {
		case c == nil:
			dx.Secrets.Added = append(dx.Secrets.Added, s.Name)
		case c.Ref != s.Ref || c.Origin != s.Origin:
			dx.Secrets.Changed = append(dx.Secrets.Changed, s.Name)
		}
	}
	for name := range curSec {
		if !wantSec[name] {
			dx.Secrets.Removed = append(dx.Secrets.Removed, name)
		}
	}
	sort.Strings(dx.Secrets.Removed)
	type key struct{ agent, server, ref, function string }
	have := map[key]Access{}
	for _, a := range access {
		have[key{a.Agent, a.Server, a.Ref, a.Function}] = a
	}
	keep := map[key]bool{}
	for _, a := range d.Access {
		k := key{a.Agent, a.Server, a.Ref, a.Function}
		keep[k] = true
		if c, ok := have[k]; !ok || c.Via != a.Via || c.Approval != a.Approval || c.InShadow != a.InShadow {
			dx.Access.Added = append(dx.Access.Added, a)
		}
	}
	var removed []Access
	after := NewSnapshot(Snapshot{Servers: want})
	for _, a := range access {
		k := key{a.Agent, a.Server, a.Ref, a.Function}
		if a.Owner == OwnerFile && !keep[k] {
			removed = append(removed, a)
			continue
		}
		if a.Owner != OwnerFile && want[a.Server] == nil && cur[a.Server] != nil {
			removed = append(removed, a) // the cascade of a removed server
			continue
		}
		if got, ok := after.Resolve(a.Ref); !ok || got.Name != a.Server {
			leads := ""
			if ok {
				leads = got.Name
			}
			dx.Access.Invalidated = append(dx.Access.Invalidated, Invalidated{Access: a, LeadsTo: leads})
		}
	}
	dx.Access.Removed = append(dx.Access.Removed, removed...)
	if removed == nil {
		removed = []Access{}
	}
	return removed
}

// overThreshold says why an apply without --prune removes too much, "" when it does not.
func overThreshold(servers, access, systems int, res *Result, removedAccess []Access) string {
	rs, rsec, ra := len(res.Diff.Servers.Removed), len(res.Diff.Secrets.Removed), len(removedAccess)
	switch {
	case rs+rsec > 3:
		return fmt.Sprintf("the file removes %d servers and %d secrets", rs, rsec)
	case servers > 0 && rs == servers:
		return "the file removes every server"
	case servers > 0 && rs*2 > servers:
		return fmt.Sprintf("the file removes %d of %d servers", rs, servers)
	case systems > 1 && len(res.Diff.Systems.Removed) == systems:
		return "the file removes every system"
	case ra > 10:
		return fmt.Sprintf("the file removes %d accesses", ra)
	case access > 0 && ra*2 > access:
		return fmt.Sprintf("the file removes %d of %d accesses", ra, access)
	}
	return ""
}

// readDescriptions finds functions to read whose descriptions changed since the last check of a replica.
func readDescriptions(ctx context.Context, tx pgx.Tx, d *Desired, res *Result) error {
	for _, srv := range d.Servers {
		defs := res.checked[srv.Name]
		if len(defs) == 0 {
			continue
		}
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT functions FROM integration_status WHERE kind = 'server' AND name = $1 AND functions IS NOT NULL
			ORDER BY checked_at DESC LIMIT 1`, srv.Name).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var before []StatusFunction
		_ = json.Unmarshal(raw, &before)
		old := map[string]string{}
		for _, f := range before {
			old[f.Ref+"."+f.Name] = f.Description
		}
		for _, df := range defs {
			ref, fn := SplitTool(df.tool)
			if prev, ok := old[df.tool]; ok && srv.IsRead(ref, fn) && hash(prev) != hash(df.description) {
				res.Diff.ReadDescriptionsChanged = append(res.Diff.ReadDescriptionsChanged, df.tool)
			}
		}
	}
	sort.Strings(res.Diff.ReadDescriptionsChanged)
	return nil
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// writeObjects writes the objects of the file and the bindings.
func writeObjects(ctx context.Context, tx pgx.Tx, d *Desired, who Caller, res *Result, plan bindingPlan, opt Options) error {
	names := make([]string, 0, len(d.Servers))
	for _, s := range d.Servers {
		names = append(names, s.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcp_servers WHERE owner = 'file' AND NOT (name = ANY($1))`, names); err != nil {
		return err
	}
	for _, s := range d.Servers {
		auth, _ := json.Marshal(s.Auth)
		read, _ := json.Marshal(s.Read)
		var agents []string
		if !s.AnyAgent {
			agents = append([]string{}, s.Agents...)
		}
		refs := s.Refs
		if refs == nil {
			refs = []string{}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO mcp_servers (name, owner, url, origin, gateway, refs, separator, auth, read, agents, call_timeout_ms,
			                         max_result_bytes, list_ttl_s, updated_by)
			VALUES ($1, 'file', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', url = $2, origin = $3, gateway = $4, refs = $5, separator = $6, auth = $7,
			    read = $8, agents = $9, call_timeout_ms = $10, max_result_bytes = $11, list_ttl_s = $12, updated_by = $13, updated_at = now()`,
			s.Name, s.URL, s.Origin, s.Gateway, refs, s.Separator, auth, read, agents, s.CallTimeout.Milliseconds(), s.MaxResultBytes,
			int64(s.ListTTL.Seconds()), who.Name); err != nil {
			return err
		}
	}
	sourceNames := make([]string, 0, len(d.SkillSources))
	for _, s := range d.SkillSources {
		sourceNames = append(sourceNames, s.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM skill_sources WHERE owner = 'file' AND NOT (name = ANY($1))`, sourceNames); err != nil {
		return err
	}
	for _, s := range d.SkillSources {
		auth, _ := json.Marshal(s.Auth)
		var agents []string
		if !s.AnyAgent {
			agents = append([]string{}, s.Agents...)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO skill_sources (name, owner, url, origin, auth, agents, updated_by) VALUES ($1, 'file', $2, $3, $4, $5, $6)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', url = $2, origin = $3, auth = $4, agents = $5, updated_by = $6, updated_at = now()`,
			s.Name, s.URL, s.Origin, auth, agents, who.Name); err != nil {
			return err
		}
	}
	poolNames := make([]string, 0, len(d.Pools))
	for _, p := range d.Pools {
		poolNames = append(poolNames, p.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM script_pools WHERE owner = 'file' AND NOT (name = ANY($1))`, poolNames); err != nil {
		return err
	}
	for _, p := range d.Pools {
		var agents []string
		if !p.AnyAgent {
			agents = append([]string{}, p.Agents...)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO script_pools (name, owner, agents, updated_by) VALUES ($1, 'file', $2, $3)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', agents = $2, updated_by = $3, updated_at = now()`,
			p.Name, agents, who.Name); err != nil {
			return err
		}
	}
	var owners []byte
	if d.Owners != nil {
		b, err := json.Marshal(d.Owners)
		if err != nil {
			return err
		}
		owners = b
	}
	if _, err := tx.Exec(ctx, `UPDATE integrations_state SET owners = $1, links_for = $2`, owners, d.LinksFor); err != nil {
		return err
	}
	endpointNames := make([]string, 0, len(d.Endpoints))
	for _, e := range d.Endpoints {
		endpointNames = append(endpointNames, e.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM http_endpoints WHERE owner = 'file' AND NOT (name = ANY($1))`, endpointNames); err != nil {
		return err
	}
	for _, e := range d.Endpoints {
		var agents []string
		if !e.AnyAgent {
			agents = append([]string{}, e.Agents...)
		}
		auth, err := json.Marshal(e.Auth)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO http_endpoints (name, owner, url, auth, prefixes, agents, updated_by) VALUES ($1, 'file', $2, $3, $4, $5, $6)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', url = $2, auth = $3, prefixes = $4, agents = $5, updated_by = $6, updated_at = now()`,
			e.Name, e.Origin, auth, e.Prefixes, agents, who.Name); err != nil {
			return err
		}
	}
	if err := writeSystems(ctx, tx, d, who.Name); err != nil {
		return err
	}
	secretNames := make([]string, 0, len(d.Secrets))
	for _, s := range d.Secrets {
		secretNames = append(secretNames, s.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM integration_secrets WHERE owner = 'file' AND NOT (name = ANY($1))`, secretNames); err != nil {
		return err
	}
	for _, s := range d.Secrets {
		if _, err := tx.Exec(ctx, `
			INSERT INTO integration_secrets (name, owner, ref, ref_canonical, origin, updated_by) VALUES ($1, 'file', $2, $3, $4, $5)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', ref = $2, ref_canonical = $3, origin = $4, updated_by = $5, updated_at = now()`,
			s.Name, s.Ref, s.RefCanonical, s.Origin, who.Name); err != nil {
			return err
		}
	}
	keep := make([]string, 0, len(d.Access))
	for _, a := range d.Access {
		keep = append(keep, a.Agent+"\x1f"+a.Server+"\x1f"+a.Ref+"\x1f"+a.Function)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM tool_access WHERE owner = 'file' AND NOT (agent || chr(31) || server || chr(31) || ref || chr(31) || function = ANY($1))`,
		keep); err != nil {
		return err
	}
	for _, a := range d.Access {
		if _, err := tx.Exec(ctx, `
			INSERT INTO tool_access (agent, server, ref, function, via, approval, owner, granted_by, in_shadow) VALUES ($1, $2, $3, $4, $5, $6, 'file', $7, $8)
			ON CONFLICT (agent, server, ref, function, org_id) DO UPDATE SET via = $5, approval = $6, owner = 'file', in_shadow = $8,
			    granted_by = CASE WHEN tool_access.via = $5 AND tool_access.approval = $6 AND tool_access.in_shadow = $8 THEN tool_access.granted_by ELSE $7 END,
			    granted_at = CASE WHEN tool_access.via = $5 AND tool_access.approval = $6 AND tool_access.in_shadow = $8 THEN tool_access.granted_at ELSE now() END`,
			a.Agent, a.Server, a.Ref, a.Function, a.Via, a.Approval, who.Name, a.InShadow); err != nil {
			return err
		}
	}
	for _, b := range plan.bound {
		r, _ := secretRefOf(d, b.Ref)
		if _, err := tx.Exec(ctx, `INSERT INTO secret_bindings (ref, template, origin, bound_by) VALUES ($1, $2, $3, $4)
			ON CONFLICT (ref) DO UPDATE SET origin = $3, template = $2, bound_by = $4, bound_at = now()`, b.Ref, r.Template, b.Origin, who.Name); err != nil {
			return err
		}
	}
	for _, b := range plan.rebound {
		if _, err := tx.Exec(ctx, `UPDATE secret_bindings SET origin = $2, bound_by = $3, bound_at = now() WHERE ref = $1`, b.Ref, b.To, who.Name); err != nil {
			return err
		}
	}
	if opt.Unbind && len(plan.unreferenced) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM secret_bindings WHERE ref = ANY($1)`, plan.unreferenced); err != nil {
			return err
		}
	}
	return nil
}

func secretRefOf(d *Desired, canonical string) (secret.Ref, bool) {
	for _, r := range d.refs {
		if r.Canonical() == canonical {
			return r, true
		}
	}
	return secret.Ref{}, false
}
