// Command agentd is the Charter core service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	_ "time/tzdata" // CRON_TZ and CHARTER_SCHEDULE_TZ work in images without a zone database

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/budget"
	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/metrics"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/releases"
	"github.com/charterhq/charter/internal/replica"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/scripts"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/skills"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/tools"
	"github.com/charterhq/charter/internal/trial"
	"github.com/charterhq/charter/migrations"
)

var version = "dev"

func main() {
	// the log of the core is masked from its first line: settings that are secrets are known now, the
	// values of secrets join the set as the core reads them
	secrets, serr := config.Secrets()
	masker := secret.NewSet(secrets)
	log := slog.New(slog.NewJSONHandler(secret.NewWriter(os.Stderr, masker), nil))
	if serr != nil {
		log.Error("agentd failed", "err", serr)
		os.Exit(1)
	}
	if err := runMain(log, masker, os.Args[1:]); err != nil {
		log.Error("agentd failed", "err", err)
		os.Exit(1)
	}
}

func runMain(log *slog.Logger, masker *secret.Set, args []string) error {
	// first, for any command: a core that ignored these would leave agents without tools silently
	if err := legacyTools(); err != nil {
		return err
	}
	if err := config.Removed(); err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("usage: agentd migrate | serve | check | apply <package-dir> [git-sha] | integrations apply <file> [flags]")
	}
	url := config.Env("CHARTER_DATABASE_URL")
	if url == "" {
		return errors.New("CHARTER_DATABASE_URL is not set")
	}
	// ctx is the life of the process. Until the core works, and for every other command, a signal ends it at once
	sigs, unwatch := watchSignals()
	defer unwatch()
	ctx, end := context.WithCancel(context.Background())
	defer end()
	endless := context.AfterFunc(sigs.first, end)

	// the workers and the API share the pool; package scripts listen on one more connection
	workers := run.DefaultWorkers
	if args[0] == "serve" {
		var err error
		if workers, err = config.Workers(run.DefaultWorkers, run.MaxWorkers); err != nil {
			return err
		}
	}
	link := new(db.Link)
	pool, err := link.Open(ctx, url, run.PoolSize(workers))
	if err != nil {
		return err
	}
	defer pool.Close()
	defer end() // before the pool closes: it waits for the loops that hold its connections

	// the resolver of entitlements: a name no package of this build provides stops the start
	var resolver entitlement.Resolver
	if args[0] == "serve" || args[0] == "apply" {
		r, name, err := entitlement.Open(entitlement.Env{Getenv: config.Env, Log: log})
		if err != nil {
			return err
		}
		resolver = r
		log.Info("entitlements", "resolver", name)
	}
	points := entitlement.NewPoints(resolver, log)
	if args[0] == "serve" {
		subs, err := entitlement.OpenSubscribers(entitlement.Env{Getenv: config.Env, Log: log})
		if err != nil {
			return err
		}
		points.WithSubscribers(subs)
	}

	switch args[0] {
	case "migrate":
		return migrate(ctx, pool, url, nil)
	case "apply":
		orgArg, rest := orgFlag(args[1:])
		if len(rest) < 1 {
			return errors.New("usage: agentd apply <package-dir> [git-sha] [--org <slug or id>]")
		}
		sha := "local"
		if len(rest) > 1 {
			sha = rest[1]
		}
		if err := migrate(ctx, pool, url, nil); err != nil {
			return err
		}
		org, err := orgOf(ctx, pool, orgArg)
		if err != nil {
			return err
		}
		ctx := tenant.With(ctx, org) // the agent is of this organization
		if err := loadOrgs(ctx, pool, points, log); err != nil {
			return err
		}
		fsys := os.DirFS(rest[0])
		store, _, err := secretStore(pool, masker, log)
		if err != nil {
			return err
		}
		l, problems, err := publish.FromFS(ctx, fsys, nil, &skills.Resolver{Pool: pool, Store: store, By: "agentd"}, publish.FetchKeep)
		if problems != nil {
			return fmt.Errorf("package has problems:\n%w", problems)
		}
		if err != nil {
			return err
		}
		p, stored, src := l.Package, l.Stored, l.Source
		m := p.Agent.Metadata
		maxChanges, err := config.RunChanges(run.DefaultMaxChanges, run.MaxChangesLimit)
		if err != nil {
			return err
		}
		if err := publish.CheckActionsIn(ctx, pool, stored, access.AgentOf(ctx, m.Name), nil, maxChanges); err != nil {
			return err
		}
		id, err := registry.ApplySourceWith(ctx, pool, points, registry.Agent{Name: m.Name, Team: m.Team}, m.Version, sha, src, stored, l.Files...)
		if err != nil {
			return err
		}
		log.Info("package applied", "agent", m.Name, "version", m.Version, "version_id", id)
		if kept, err := registry.KeptOver(ctx, pool, m.Name, m.Version); err != nil {
			return err
		} else if kept != "" {
			log.Warn("another version stays current: it was made in the settings of the agent after this one", "agent", m.Name, "applied", m.Version, "current", kept)
		}
		return nil
	case "check":
		// read by the release that is to come on the schema of the one at work: no migration here
		maxTokens, err := config.RunTokens()
		if err != nil {
			return err
		}
		r, err := run.CheckUpdate(ctx, pool, publish.ProblemsOf, int64(maxTokens))
		if err != nil {
			return err
		}
		return r.Write(os.Stdout)
	case "integrations":
		return integrationsCmd(ctx, log, masker, pool, args[1:])
	case "serve":
		// a token from an example or a broken list stops the start before anything runs
		tokens, err := config.Tokens()
		if err != nil {
			return err
		}
		names := map[string]bool{}
		for _, n := range tokens {
			names[n] = true
		}
		for n := range config.Platform() {
			if !names[n] {
				log.Warn("CHARTER_PLATFORM names no API token: a person gets the platform role with agentctl accounts platform", "name", n)
			}
		}
		step, err := config.StepTimeout()
		if err != nil {
			return err
		}
		drain, notice, err := config.Drain(step)
		if err != nil {
			return err
		}
		// the port opens before the migrations: whoever watches the core sees that it lives and is not ready
		listen := config.Env("CHARTER_LISTEN")
		if listen == "" {
			listen = ":8080"
		}
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			return err
		}
		var ready atomic.Bool // the port of the API has the handler of a core at work
		var numbers *metrics.Metrics
		if at := config.Env("CHARTER_METRICS_LISTEN"); at != "" {
			classes, _ := config.ModelClasses()
			numbers = metrics.New(version, workers, classes)
			mln, err := net.Listen("tcp", at)
			if err != nil {
				return fmt.Errorf("CHARTER_METRICS_LISTEN: %w", err)
			}
			msrv := &http.Server{Handler: numbers.Handler(), ReadHeaderTimeout: 10 * time.Second}
			defer func() { _ = msrv.Close() }()
			go func() { _ = msrv.Serve(mln) }()
		}
		gate := &replica.Gate{}
		srv := &http.Server{Handler: gate, ReadHeaderTimeout: 10 * time.Second}
		defer func() { _ = srv.Close() }()
		errc := make(chan error, 1)
		go func() { errc <- srv.Serve(ln) }()
		id := integration.ReplicaID() // one name of this core wherever it writes one
		// the beat has a connection of its own, and what looks after the cores two: the steps may hold every other one
		beats, err := link.OpenSmall(ctx, url, 1)
		if err != nil {
			return err
		}
		defer beats.Close()
		care, err := link.OpenSmall(ctx, url, 2)
		if err != nil {
			return err
		}
		defer care.Close()
		core := &replica.Core{ID: id, Version: version, Schema: migrations.Last(), Pool: beats, Spare: pool, Log: log}
		numbers.Gauge("charter_core_ready", "1 while this core takes work; 0 while it starts and once it is told to stop.", func() float64 {
			if ready.Load() && core.Why() == "" {
				return 1
			}
			return 0
		})
		if err := migrate(ctx, pool, url, core.Join); err != nil {
			return err
		}
		beat, silence := context.WithCancel(ctx)
		core.Keep(beat)
		defer core.Leave() // also a core that does not get to work: another release would wait for it
		defer silence()
		if err := loadOrgs(ctx, pool, points, log); err != nil {
			return err
		}
		go points.Orgs().Run(ctx)
		drv, store, err := config.Drivers(log, masker.String, workers)
		if err != nil {
			return err
		}
		appliers, err := config.RegistryAppliers()
		if err != nil {
			return err
		}
		vault, values, err := secretStore(pool, masker, log)
		if err != nil {
			return err
		}
		live, err := integration.NewLive(ctx, pool, vault, log)
		if err != nil {
			return err
		}
		// the only tools port of the core: the engine holds it, a model driver gets a scoped handle per step
		calls := budget.New(pool, id, accessRate(), log)
		private, err := config.PrivateAddresses()
		if err != nil {
			return err
		}
		askReleases, err := config.ReleaseCheck()
		if err != nil {
			return err
		}
		dial := systemBackend(func() integration.Owners { return live.Snapshot().Owners }, private)
		systems := &accesses.Systems{Pool: pool, Values: values, Store: vault, Live: live.Snapshot, Dial: dial, Mask: func(ctx context.Context, s string) string { return masker.In(ctx).String(s) }, Sync: live.Sync, PrivateAddresses: private, PublicURL: config.Env("CHARTER_PUBLIC_URL"), Log: log}
		guard := tools.New(tools.Config{Points: points, Live: live, Store: vault, Masker: masker, Backends: backends, Started: tools.PGStarted{Pool: pool}, Log: log,
			Systems: dial, Connections: systems, Budget: calls})
		drv.Tools = guard
		// package scripts: a queue of calls and the listener of runners, when the installation has one
		scriptCfg, err := config.ScriptsSettings()
		if err != nil {
			return err
		}
		var scriptSvc *scripts.Service
		if scriptCfg.Listen != "" {
			scriptSvc = scripts.New(pool, scriptCfg, live.Snapshot, log)
			scriptSvc.Core = id
			// the proxy of endpoints puts their keys and refuses a URL that carries a secret
			scriptSvc.Keys, scriptSvc.Masker = vault, masker
			scriptSvc.Budget = calls
			guard.SetScripts(scriptSvc)
			scriptSvc.Start(ctx)
			runners := scriptSvc.Server()
			go func() {
				if err := runners.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Error("runner listener stopped", "err", err)
				}
			}()
			defer func() { _ = runners.Close() }()
			log.Info("runner listener started", "listen", scriptCfg.Listen, "pools", len(scriptCfg.Runners))
		}
		// Where the platform owns the journal schema (migrations elsewhere), set CHARTER_CH_ENSURE_SCHEMA=false.
		if store != nil && config.Env("CHARTER_CH_ENSURE_SCHEMA") != "false" {
			if err := store.EnsureSchema(ctx); err != nil {
				return err
			}
		}
		tel, err := telemetry.Setup(ctx, "charter-agentd", version)
		if err != nil {
			return err
		}
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = tel.Shutdown(sctx)
		}()
		loc := time.UTC
		if tz := config.Env("CHARTER_SCHEDULE_TZ"); tz != "" {
			if loc, err = time.LoadLocation(tz); err != nil {
				return fmt.Errorf("CHARTER_SCHEDULE_TZ: %w", err)
			}
		}
		retention, err := config.RetentionDays()
		if err != nil {
			return err
		}
		sourcesMax, err := config.RunSourcesMaxBytes()
		if err != nil {
			return err
		}
		bodyRetention, err := config.BodyRetentionDays()
		if err != nil {
			return err
		}
		jcfg, err := config.JournalSettings()
		if err != nil {
			return err
		}
		scriptRules := &publish.ScriptRules{Listen: scriptCfg.Listen != "", QueueWait: scriptCfg.QueueWait, StepTimeout: step,
			Max: driver.ScriptLimits{TimeoutMS: scriptCfg.Max.Timeout.Milliseconds(), CPUMS: scriptCfg.Max.CPU.Milliseconds(),
				MemoryBytes: scriptCfg.Max.Memory, OutputBytes: scriptCfg.Max.Output}}
		trialCalls, trialTimeout, err := trialSettings(step)
		if err != nil {
			return err
		}
		builder, _, err := config.Builder()
		if err != nil {
			return err
		}
		readsLinks := func(agent string) bool { return live.Snapshot().ReadsLinks(agent, builder) }
		pub := publisher(pool, points, drv, live, vault, scriptRules, scriptSvc)
		pub.ReadsLinks = readsLinks
		windows, err := config.ModelWindows()
		if err != nil {
			return err
		}
		maxChanges, err := config.RunChanges(run.DefaultMaxChanges, run.MaxChangesLimit)
		if err != nil {
			return err
		}
		pub.MaxChanges = maxChanges
		maxTokens, err := config.RunTokens()
		if err != nil {
			return err
		}
		eng, err := run.New(pool, drv, run.Config{ID: id, ModelWindows: windows, MaxChanges: maxChanges, MaxTokens: maxTokens, Workers: workers, Metrics: numbers, Points: points, Logger: log, Telemetry: tel, ScheduleLocation: loc, RetentionDays: retention, StepTimeout: step, SourcesMaxBytes: sourcesMax,
			BodyRetentionDays: bodyRetention, MaxBody: jcfg.MaxBody, MaxRunBodies: jcfg.MaxRunBodies, BodiesOff: jcfg.BodiesOff,
			Masker: masker, Packages: pub, PublicURL: config.Env("CHARTER_PUBLIC_URL"), Catalog: catalogBase(drv, scriptCfg.Listen != "")})
		if err != nil {
			return err
		}
		// @trial: an agent that writes packages tries the read functions of its draft on the owner's access
		canaryFails, canaryEvery, canaryTimeout, err := canarySettings(step)
		if err != nil {
			return err
		}
		trials := &trial.Runner{Drafts: eng, Systems: guard, Live: live.Snapshot, Formats: pub.Formats, Calls: trialCalls, Timeout: trialTimeout, Mask: masker.String,
			Pool: pool, CanaryFails: canaryFails, CanaryEvery: canaryEvery, CanaryTimeout: canaryTimeout, Log: log}
		if scriptSvc != nil {
			trials.Scripts = scriptSvc
		}
		eng.SetTrials(trials)
		eng.SetSystems(systems)
		systems.Tell = eng.TellOwner
		go systems.RunSignIns(ctx, log)
		eng.SetLinks(systems, readsLinks)
		guard.SetEvents(eng)
		if !endless() {
			return nil // told to stop before it began
		}
		if err := eng.Start(ctx); err != nil {
			return err
		}
		go live.Run(ctx)
		go calls.Run(ctx)
		go guard.Sweep(ctx)
		go eng.KeepPlaces(ctx)
		go vault.Run(ctx, nil)
		checks := &integration.Checks{Live: live, Store: vault, Pool: pool, Check: checkServer, Replica: id,
			Mask: masker.String, Log: log}
		go checks.Run(ctx)
		// Channel drivers that receive messages listen as the agents' bots; drivers with callbacks
		// (chat buttons) get a path under /v1/drivers/.
		var callbacks []driver.Callbacks
		for sys, ch := range drv.Channels {
			if rcv, ok := ch.(driver.Receiver); ok {
				go func() {
					if err := rcv.Receive(ctx, eng); err != nil {
						log.Error("channel driver stopped receiving", "system", sys, "err", err)
					}
				}()
			}
			if cb, ok := ch.(driver.Callbacks); ok {
				callbacks = append(callbacks, cb)
			}
		}
		journalPool, err := link.OpenJournal(ctx, url)
		if err != nil {
			return err
		}
		defer journalPool.Close()
		learn, err := config.LearnMedia()
		if err != nil {
			return err
		}
		apiSrv := &api.Server{PublicURL: config.Env("CHARTER_PUBLIC_URL"), LearnMedia: learn, Points: points, Pool: pool, Engine: eng, Tokens: tokens, Values: values, Skills: &skills.Resolver{Pool: pool, Store: vault},
			Journal: journal.New(journalPool, journal.Options{RescueAfter: eng.RescueAfter(), RetentionDays: retention,
				Masker: masker, MaxBody: jcfg.MaxBody}),
			Platform: config.Platform(), Formats: drv.Formats, Callbacks: callbacks,
			Appliers: appliers, ToolKeys: toolKeys(live, vault), Integrations: integrationEnv(vault, masker, log, step), Live: live,
			JudgeClass: config.Env("CHARTER_EVAL_JUDGE_CLASS"), PlatformGroup: config.Env("CHARTER_PLATFORM_GROUP"),
			Version: version, Status: func() driver.Status { return driver.StatusOf(drv) }, RetentionDays: retention, Log: log}
		apiSrv.Accesses = &accesses.Service{Pool: pool, Values: values, Live: live.Snapshot, Sync: live.Sync, CheckTimeout: accessCheckTimeout()}
		apiSrv.Systems = systems
		apiSrv.Releases, apiSrv.Folder = releases.New(version, askReleases, log), config.Folder()
		go apiSrv.Releases.Run(ctx)
		if agent, conn, err := config.Builder(); err != nil {
			return err
		} else if agent != "" {
			apiSrv.Builder = &api.Builder{Agent: agent, Connection: conn}
		}
		apiSrv.ScriptRules, apiSrv.Settings = scriptRules, pub
		if scriptSvc != nil {
			apiSrv.Scripts = scriptSvc
		}
		// the UI login: CHARTER_PUBLIC_URL is where the browser reaches the core, e.g. https://host/charter/
		if pub := config.Env("CHARTER_PUBLIC_URL"); pub != "" {
			apiSrv.OIDC = &api.OIDC{Issuer: config.Env("CHARTER_OIDC_ISSUER"), ClientID: config.Env("CHARTER_OIDC_CLIENT_ID"),
				ClientSecret: config.Env("CHARTER_OIDC_CLIENT_SECRET"), RedirectURL: strings.TrimSuffix(pub, "/") + "/v1/auth/callback",
				CookiePath: config.Env("CHARTER_COOKIE_PATH")}
			if err := apiSrv.OIDC.Validate(); err != nil {
				return err
			}
			if apiSrv.OIDC.Issuer == "" {
				log.Warn("OIDC is off: only platform tokens log in", "public_url", pub)
			} else {
				log.Info("browser login", "public_url", pub, "oidc_issuer", apiSrv.OIDC.Issuer)
			}
		} else if config.Env("CHARTER_OIDC_ISSUER") != "" {
			return fmt.Errorf("CHARTER_OIDC_ISSUER needs CHARTER_PUBLIC_URL, where the browser reaches the core")
		} else {
			log.Warn("browser login is off: set CHARTER_PUBLIC_URL")
		}
		var script time.Duration
		if scriptSvc != nil {
			script = scriptCfg.Max.Timeout
		}
		core.Count(func() int { return eng.Running() + apiSrv.Evals() })
		apiSrv.Leaving, apiSrv.Probe = core.Why, care
		looks, err := link.OpenSmall(ctx, url, 1)
		if err != nil {
			return err
		}
		defer looks.Close()
		go link.Watch(ctx, looks, log)
		go core.Watch(ctx, func(ctx context.Context, lost []string) {
			n, err := eng.TakeOver(ctx, care, id, lost)
			if err != nil && ctx.Err() == nil {
				log.Warn("the work of lost cores not taken over", "err", err)
			}
			if n > 0 {
				log.Warn("the work of lost cores taken over", "cores", lost, "jobs", n)
			}
			if n, err = eng.TakeOrphans(ctx, care, id); err != nil && ctx.Err() == nil {
				log.Warn("jobs nobody does not put back", "err", err)
			} else if n > 0 {
				log.Warn("jobs of this core nobody did are back in the queue", "jobs", n)
			}
		}, func(ctx context.Context) { eng.CutTaken(ctx, care) })
		srv.RegisterOnShutdown(apiSrv.StopStreams) // event streams would hold Shutdown for its whole timeout
		numbers.Gauge("charter_steps_running", "Jobs this core does now: steps of runs and other work of the queue.", func() float64 { return float64(eng.Running()) })
		numbers.Gauge("charter_database_connections_in_use", "Connections of the main pool this core uses now.", func() float64 { return float64(pool.Stat().AcquiredConns()) })
		numbers.Gauge("charter_database_connections_limit", "The most connections the main pool of this core opens.", func() float64 { return float64(pool.Stat().MaxConns()) })
		go numbers.Watch(ctx, care, drv.Journal != nil, log)
		gate.Open(apiSrv.Handler())
		ready.Store(true)
		log.Info("agentd started", "listen", listen, "core", id, "workers", workers, "database_connections", pool.Config().MaxConns, "drain_timeout", drain.String(),
			"stop_grace_period_at_least", (notice + drain + lastCall(live.Snapshot(), script)).String())
		select {
		case <-sigs.first.Done():
		case err := <-errc:
			return err
		}

		// The core leaves: it takes no more work, ends what it has begun, and gives the rest away when the time is
		// over or another signal says so. Until then it answers as before: a message goes to the queue, for whichever
		// core is there.
		until := time.Now().Add(drain)
		log.Info("agentd stops", "running", eng.Running()+apiSrv.Evals(), "until", until)
		core.Drain(ctx, until)
		told := time.After(notice)
		soft, expire := context.WithDeadline(context.Background(), until)
		defer expire()
		defer context.AfterFunc(sigs.second, expire)()
		// a call that has left is waited for after that, and nothing holds the process longer
		hard, cut := context.WithCancel(ctx)
		defer cut()
		grace := lastCall(live.Snapshot(), script)
		context.AfterFunc(soft, func() { time.AfterFunc(grace, cut) })
		if scriptSvc != nil {
			// runners take no more calls when the time is over: one taken at the end would hold the core or be cut
			defer context.AfterFunc(soft, func() { scriptSvc.Rest(hard) })()
		}
		stopped := eng.Drain(hard, soft)
		if scriptSvc != nil {
			scriptSvc.Rest(hard)
		}
		for apiSrv.Evals() > 0 && soft.Err() == nil {
			select {
			case <-soft.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		select {
		case <-told:
		case <-sigs.second.Done():
		}
		sctx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = srv.Shutdown(sctx)
		end()
		log.Info("agentd stopped", "err", stopped)
		return stopped
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// publisher publishes packages made of an object's files: the formats of the installation, the names a
// new agent may not take (agents with access, names in agents of a server, an own key by template)
// and the public address.
func publisher(pool *pgxpool.Pool, points *entitlement.Points, drv driver.Set, live *integration.Live, store *secret.Store, rules *publish.ScriptRules,
	svc *scripts.Service) *publish.Publisher {
	formats := map[string]bool{}
	for name := range drv.Formats {
		formats[name] = true
	}
	return &publish.Publisher{Pool: pool, Points: points, Formats: formats, URL: config.Env("CHARTER_PUBLIC_URL"), Scripts: rules,
		Skills:   &skills.Resolver{Pool: pool, Store: store, By: "@publish"},
		ToolKeys: toolKeys(live, store),
		Registry: live.Snapshot,
		Runners: func(ctx context.Context) map[string][]string {
			if svc == nil {
				return nil
			}
			st, err := svc.Status(ctx)
			if err != nil {
				return nil
			}
			return st.RuntimesByPool()
		},
		Warnings: func(agent access.AgentKey, stored []byte) []string {
			a, err := integration.DecodeAgent(agent.Name, "", stored)
			if err != nil {
				return nil
			}
			var p run.Package
			_ = json.Unmarshal(stored, &p)
			return live.Snapshot().With(p.Systems).PackageWarnings(agent, a.Scenarios)
		}}
}

// toolKeys says whether the registry of integrations knows a name already (access, agents of a
// server, an own key by template): a new agent may not take it.
func toolKeys(live *integration.Live, store *secret.Store) registry.ToolKeys {
	return func(ctx context.Context, name string) (bool, error) { return live.Snapshot().HasKeys(ctx, store, name) }
}

// legacyTools refuses the settings of the tool gateway this core no longer reads.
func legacyTools() error {
	var set []string
	for _, n := range []string{"CHARTER_MCP_URL", "CHARTER_MCP_KEYS", "CHARTER_MCP_TOOL_SEPARATOR"} {
		for _, v := range []string{n, n + "_FILE"} {
			if os.Getenv(v) != "" {
				set = append(set, v)
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	verb := "is"
	if len(set) > 1 {
		verb = "are"
	}
	return fmt.Errorf("%s %s not read since %s: describe the gateway in an integrations file (refs: \"*\"), see Upgrade in the release notes",
		strings.Join(set, ", "), verb, version)
}

// secretStore reads secrets of the env, file, vault and db backends; values is the db backend, nil
// without CHARTER_SECRETS_KEY.
func secretStore(pool *pgxpool.Pool, masker *secret.Set, log *slog.Logger) (*secret.Store, *secret.Values, error) {
	dir, err := config.SecretsDir()
	if err != nil {
		return nil, nil, err
	}
	vault, err := config.Vault()
	if err != nil {
		return nil, nil, err
	}
	key, old, err := config.SecretsKeys()
	if err != nil {
		return nil, nil, err
	}
	values, err := secret.NewValues(pool, key, old)
	if err != nil {
		return nil, nil, err
	}
	store, err := secret.NewStore(secret.StoreConfig{Dir: dir, Masker: masker, Log: log, Vault: vault, Values: values})
	return store, values, err
}

// backends builds the MCP client of a server of the registry.
func backends(srv *integration.Server, header integration.HeaderFunc) (tools.Backend, error) {
	return mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, MaxResultBytes: mcp.HardResultLimit, Header: header, Version: version})
}

// systemBackend builds the clients of systems, each for one connection: of the MCP server of the system, or of the
// system itself when the installation describes its requests.
func systemBackend(owners func() integration.Owners, private string) tools.SystemFactory {
	return func(y *integration.System, address string, headers map[string]string) (tools.Backend, error) {
		if y.URL == "" {
			o := owners()
			if !connector.Reachable(y, o, address) {
				return nil, errors.New("the installation does not let owners have this address")
			}
			return connector.New(y, address, headers, connector.PolicyOf(y, o, address).Client(0, nil))
		}
		return mcpSystem(y, headers, private)
	}
}

func mcpSystem(y *integration.System, headers map[string]string, private string) (tools.Backend, error) {
	client, err := accesses.ServerClient(y, private)
	if err != nil {
		return nil, err
	}
	return mcp.NewBackend(mcp.BackendConfig{HTTP: client, URL: y.URL, MaxResultBytes: mcp.HardResultLimit, Headers: headers, Origin: y.Origin, Version: version})
}

// checkServer lists a server with a key, for apply and the checks of replicas.
func checkServer(ctx context.Context, srv *integration.Server, header integration.HeaderFunc) ([]driver.ToolDef, error) {
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Header: header, Version: version})
	if err != nil {
		return nil, err
	}
	defer func() { _ = b.Close() }()
	return b.List(ctx, "")
}

// integrationEnv is what an apply needs from the installation.
// A tool call is bounded by step, the step timeout of the installation.
func integrationEnv(store *secret.Store, masker *secret.Set, log *slog.Logger, step time.Duration) integration.Env {
	dir, _ := config.SecretsDir()
	return integration.Env{Store: store, Check: checkServer, StepTimeout: step, SecretsDir: dir, Mask: masker.String, Log: log}
}

// catalogBase is what the catalog of the installation takes from its settings: names, never addresses.
func catalogBase(drv driver.Set, scripts bool) run.CatalogBase {
	b := run.CatalogBase{Scripts: scripts}
	for name := range drv.Formats {
		b.Receivers = append(b.Receivers, name)
	}
	for name := range drv.Channels {
		b.Channels = append(b.Channels, name)
	}
	sort.Strings(b.Receivers)
	sort.Strings(b.Channels)
	b.ModelClasses, b.AnyModel = config.ModelClasses()
	return b
}

// loadOrgs reads the organizations, their states and overrides, into the points: an action learns
// them from memory, and a replica rereads them within a second of a change.
func loadOrgs(ctx context.Context, pool *pgxpool.Pool, points *entitlement.Points, log *slog.Logger) error {
	orgs, err := entitlement.NewOrgs(ctx, pool, log)
	if err != nil {
		return fmt.Errorf("organizations: %w", err)
	}
	points.WithOrgs(orgs)
	return nil
}

// migrate brings the schema up before the core works (spec 022). With CHARTER_MIGRATE_DATABASE_URL the
// owner of the schema migrates through a short pool of its own and gives the role of url (the core)
// what it needs; the core never owns the tables, so the policies of organizations hold it. Without it
// the role of url migrates, as before 022, when it owns the schema; a role that does not and finds a
// migration pending stops the start. A build that does not fit the database, or the cores at work, changes nothing
// (db.Enter). join writes the row of a core, nil for a command that ends.
func migrate(ctx context.Context, pool *pgxpool.Pool, url string, join db.Join) error {
	if owner := config.Env("CHARTER_MIGRATE_DATABASE_URL"); owner != "" {
		app, err := pgxpool.ParseConfig(url)
		if err != nil {
			return fmt.Errorf("CHARTER_DATABASE_URL: %w", err)
		}
		op, err := db.Open(ctx, owner, 0)
		if err != nil {
			return fmt.Errorf("CHARTER_MIGRATE_DATABASE_URL: %w", err)
		}
		defer op.Close()
		if err := db.Enter(ctx, op, join); err != nil {
			return err
		}
		return db.Grant(ctx, op, app.ConnConfig.User)
	}
	owns, err := db.OwnsSchema(ctx, pool)
	if err != nil {
		return err
	}
	if owns {
		return db.Enter(ctx, pool, join)
	}
	pending, err := db.Pending(ctx, pool)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("the role of CHARTER_DATABASE_URL does not own the schema and migrations are pending: " +
			"set CHARTER_MIGRATE_DATABASE_URL to the owner of the schema (README, Roles of the database)")
	}
	return db.EnterOnly(ctx, pool, join)
}

// orgFlag takes --org <value> (or --org=<value>) out of args: the organization a command acts in.
func orgFlag(args []string) (string, []string) {
	var org string
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--org" && i+1 < len(args):
			org = args[i+1]
			i++
		case strings.HasPrefix(a, "--org="):
			org = strings.TrimPrefix(a, "--org=")
		default:
			rest = append(rest, a)
		}
	}
	return org, rest
}

// orgOf is the organization named by its slug or id; empty – the default organization (spec 022).
func orgOf(ctx context.Context, pool *pgxpool.Pool, name string) (uuid.UUID, error) {
	if name == "" {
		return tenant.DefaultOrg, nil
	}
	var id uuid.UUID
	err := pool.QueryRow(tenant.System(ctx, tenant.Installation),
		`SELECT id FROM organizations WHERE slug = $1 OR id::text = $1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("--org %s: no such organization", name)
	}
	return id, err
}
