package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/metrics"
	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/telemetry"
	"github.com/charterhq/charter/internal/tenant"
)

// Config tunes the engine. Zero values mean production defaults – Workers DefaultWorkers, StepTimeout
// 10m, RescueAfter StepTimeout + 5m, ShipInterval 10s, ScheduleInterval 1m, ScheduleLookback 10m,
// ScheduleLocation UTC, RetentionBudget 4m, the retry policy of River – except Masker: nil masks
// nothing, which only tests do.
type Config struct {
	// Points are the action points of entitlements (spec 021); nil allows everything.
	Points            *entitlement.Points
	Workers           int
	FetchPollInterval time.Duration
	FetchCooldown     time.Duration
	StepTimeout       time.Duration
	// SourcesMaxBytes bounds the text of what the model read in one run that the core keeps for the
	// checks of the result and a new attempt; 0 means DefaultSourcesMaxBytes.
	SourcesMaxBytes int
	// ModelWindows is how many tokens the model of a class takes at once ("*" – of every other class): the history of a
	// conversation is cut by it. A class not named gets a careful guess.
	ModelWindows map[string]int
	ShipInterval time.Duration
	// RescueAfter returns jobs of a crashed process to the queue.
	RescueAfter time.Duration
	Logger      *slog.Logger
	// Telemetry exports run traces; nil switches them off.
	Telemetry *telemetry.Exporter
	// ScheduleInterval is how often schedule triggers are checked (1m); negative switches the scheduler off.
	ScheduleInterval time.Duration
	// OrgStopInterval is how often the leader cuts what runs in a stopped organization (OrgStopInterval);
	// negative switches the pass off (tests that stop by hand: the first pass comes when the leader is
	// elected, at any moment of a test).
	OrgStopInterval time.Duration
	// ScheduleLookback is how far back a tick looks for missed occurrences (10m): a restart within it loses nothing.
	ScheduleLookback time.Duration
	// ScheduleLocation is the time zone of crons without CRON_TZ (UTC).
	ScheduleLocation *time.Location
	// RetentionDays deletes finished runs without an object and a conversation older than that; 0 keeps
	// them. BodyRetentionDays deletes bodies of steps of every run older than that; 0 keeps them (the
	// installation default of 30 days comes from config.BodyRetentionDays).
	RetentionDays     int
	BodyRetentionDays int
	// MaxBody limits the input and the output of a step body, in bytes after masking (256 KiB);
	// MaxRunBodies limits all bodies of a run (50 MiB). BodiesOff writes no new bodies.
	MaxBody      int
	MaxRunBodies int
	BodiesOff    bool
	// RetentionBudget is how long one retention job deletes before it waits its turn again (4m).
	RetentionBudget time.Duration
	// Masker masks the secrets of the installation in errors of steps and runs and in journal events.
	Masker *secret.Set
	// PublicURL is the address of the core for people (CHARTER_PUBLIC_URL), for links to its UI; "" – no links.
	PublicURL string
	// Packages publishes packages made of an object's files (@publish); nil switches the action off.
	Packages Packages
	// Catalog is what the catalog of the installation takes from its settings.
	Catalog CatalogBase
	// RetryPolicy is when River repeats a failed step; nil is the policy of River.
	RetryPolicy river.ClientRetryPolicy
	// Metrics counts runs and calls of models; nil counts nothing.
	Metrics *metrics.Metrics
	// ID names this core in the queue; "" – River makes one.
	ID string
	// MaxChanges is how many changes a run makes at most (DefaultMaxChanges).
	MaxChanges int
	// MaxTokens is how many tokens a run of any agent may take, 0 – as many as its package says.
	MaxTokens int
}

// DefaultMaxChanges is how many changes a run makes at most, MaxChangesLimit the most an installation may set
// (CHARTER_RUN_CHANGES_MAX).
const (
	DefaultMaxChanges = 50
	MaxChangesLimit   = 500
)

// DefaultWorkers is how many steps run at once by default, MaxWorkers the most an installation may set
// (CHARTER_WORKERS).
const (
	DefaultWorkers = 20
	MaxWorkers     = 500
)

// PoolSize is how many connections the main pool of the database needs for workers steps at once. A step
// holds none while the model answers, so past the default one connection serves ten more steps.
func PoolSize(workers int) int {
	return DefaultWorkers + 6 + max(0, workers-DefaultWorkers+9)/10
}

// queueConns is the size of the pool of River: fetching, completing and the leader, not the steps.
const queueConns = 4

// Engine owns runs: it accepts launches, drives the state machine and resolves waits.
type Engine struct {
	points *entitlement.Points
	pool   *pgxpool.Pool
	drv    driver.Set
	// placesCheck is the last pass over the addresses of the chat (KeepPlaces)
	placesCheck atomic.Pointer[PlacesCheck]
	client      *river.Client[pgx.Tx]
	// queue is the pool of River: its tables belong to no organization, so its connections carry no
	// label; a job goes in through a transaction of pool (InsertTx)
	queue *pgxpool.Pool
	log   *slog.Logger
	tel   *telemetry.Exporter
	now   func() time.Time

	lookback time.Duration
	loc      *time.Location
	// systems tells the connections of agents to systems; nil – none here
	systems SystemConnections
	// links reads the addresses people give, for the agents linksFor names; nil – nobody does
	links    Links
	linksFor func(agent string) bool

	retentionDays     int
	bodyRetentionDays int
	retainBudget      time.Duration

	maxBody      int
	maxRunBodies int64
	bodiesOff    bool
	rescueAfter  time.Duration

	mask       *secret.Set
	sourcesMax int
	windows    map[string]int
	maxTokens  int
	pkgs       Packages
	publicURL  string
	trials     Trials
	catalog    CatalogBase
	begun      *begun

	// hooks of tests (export_test.go); nil in production
	stepWriteHook func(context.Context) error
	callCloseHook func()
	pauseHook     func(state, point string)
	maxChanges    int
	metrics       *metrics.Metrics
}

// ErrNoVersion means the agent has no applied package version.
var ErrNoVersion = errors.New("agent has no applied version")

// Decision errors are shared with channel drivers, which turn them into words for people.
var (
	ErrWaitClosed   = driver.ErrWaitClosed
	ErrFingerprint  = driver.ErrFingerprint
	ErrSameApprover = driver.ErrSameApprover
	ErrSuspended    = driver.ErrSuspended
	// ErrAgentClosed means the person may no longer talk to the agent: they reject what waits for them and approve nothing.
	ErrAgentClosed = errors.New("the owner of the agent closed it: the action can only be rejected")
	// ErrNotApprover means the person has no role on the object that lets them answer the wait,
	// or the wait is not about an object (those are answered in their chat).
	ErrNotApprover = errors.New("only a person with an approving role on the object answers this wait")
)

// ErrNoConnection means the agent's current version does not declare the connection.
var ErrNoConnection = errors.New("connection is not declared in the agent package")

// ErrNotEnabled means the connection does not run the scenario.
var ErrNotEnabled = errors.New("scenario is not enabled in the connection")

// ErrPaused means the connection is paused and takes no launches.
var ErrPaused = errors.New("connection is paused")

// errStale means another worker already moved the run; the job has nothing to do.
var errStale = errors.New("run state changed concurrently")

// New builds an engine with a River client on the same database.
func New(pool *pgxpool.Pool, drv driver.Set, cfg Config) (*Engine, error) {
	if cfg.Workers == 0 {
		cfg.Workers = DefaultWorkers
	}
	if cfg.StepTimeout == 0 {
		cfg.StepTimeout = 10 * time.Minute
	}
	if cfg.RescueAfter == 0 {
		cfg.RescueAfter = cfg.StepTimeout + 5*time.Minute
	}
	if cfg.ShipInterval == 0 {
		cfg.ShipInterval = 10 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.ScheduleInterval == 0 {
		cfg.ScheduleInterval = time.Minute
	}
	if cfg.ScheduleLookback == 0 {
		cfg.ScheduleLookback = 10 * time.Minute
	}
	if cfg.ScheduleLocation == nil {
		cfg.ScheduleLocation = time.UTC
	}
	if cfg.RetentionBudget == 0 {
		cfg.RetentionBudget = defaultRetainTime
	}
	if cfg.MaxChanges == 0 {
		cfg.MaxChanges = DefaultMaxChanges
	}
	if cfg.MaxBody == 0 {
		cfg.MaxBody = 262144
	}
	if cfg.MaxRunBodies == 0 {
		cfg.MaxRunBodies = 52428800
	}
	e := &Engine{points: cfg.Points, pool: pool, drv: drv, log: cfg.Logger, now: time.Now, tel: cfg.Telemetry,
		lookback: cfg.ScheduleLookback, loc: cfg.ScheduleLocation, retentionDays: cfg.RetentionDays, retainBudget: cfg.RetentionBudget,
		metrics: cfg.Metrics, rescueAfter: cfg.RescueAfter, mask: cfg.Masker, pkgs: cfg.Packages, publicURL: cfg.PublicURL, catalog: cfg.Catalog, bodyRetentionDays: cfg.BodyRetentionDays, maxChanges: cfg.MaxChanges,
		maxBody: cfg.MaxBody, maxRunBodies: int64(cfg.MaxRunBodies), bodiesOff: cfg.BodiesOff, windows: cfg.ModelWindows, maxTokens: cfg.MaxTokens, sourcesMax: cfg.SourcesMaxBytes, begun: newBegun()}
	if e.sourcesMax <= 0 {
		e.sourcesMax = DefaultSourcesMaxBytes
	}

	workers := river.NewWorkers()
	river.AddWorker(workers, &stepWorker{e: e})
	river.AddWorker(workers, &deadlineWorker{e: e})
	river.AddWorker(workers, &scheduleWorker{e: e})
	river.AddWorker(workers, &objectCleanupWorker{e: e})
	river.AddWorker(workers, &webhookWorker{e: e})
	river.AddWorker(workers, &trialWorker{e: e})
	river.AddWorker(workers, &canaryTickWorker{e: e})
	river.AddWorker(workers, &canaryWorker{e: e})
	river.AddWorker(workers, &memoryWorker{e: e})

	periodic := []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return objectCleanupArgs{}, nil }, nil),
		// canaries of integrations: the tick does nothing until SetTrials
		river.NewPeriodicJob(river.PeriodicInterval(canaryInterval),
			func() (river.JobArgs, *river.InsertOpts) { return canaryTickArgs{}, nil }, nil),
	}
	// run records go to a journal store besides Postgres only when there is one
	if drv.Journal != nil {
		river.AddWorker(workers, &shipWorker{e: e})
		periodic = append(periodic, river.NewPeriodicJob(river.PeriodicInterval(cfg.ShipInterval),
			func() (river.JobArgs, *river.InsertOpts) { return shipArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true}))
	}
	// the events of actions go to subscribers only when there are some (spec 021)
	if cfg.Points.Subscribed() {
		river.AddWorker(workers, &dispatchWorker{e: e})
		periodic = append(periodic, river.NewPeriodicJob(river.PeriodicInterval(DispatchInterval),
			func() (river.JobArgs, *river.InsertOpts) { return dispatchArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true}))
	}
	// retention runs at start too: a core that restarts more often than every 6 hours still cleans. It is
	// always on: events of webhooks go after two weeks even where runs are kept for ever
	river.AddWorker(workers, &retentionWorker{e: e})
	periodic = append(periodic, river.NewPeriodicJob(river.PeriodicInterval(retentionInterval),
		func() (river.JobArgs, *river.InsertOpts) { return retentionArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true}))
	// a stopped organization: what still asks the model is cut and its waits closed (spec 021)
	if cfg.OrgStopInterval == 0 {
		cfg.OrgStopInterval = OrgStopInterval
	}
	if cfg.Points != nil && cfg.OrgStopInterval > 0 {
		river.AddWorker(workers, &orgStopWorker{e: e})
		periodic = append(periodic, river.NewPeriodicJob(river.PeriodicInterval(cfg.OrgStopInterval),
			func() (river.JobArgs, *river.InsertOpts) { return orgStopArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true}))
	}
	// Periodic jobs run on the River leader only: with several cores one of them schedules.
	if cfg.ScheduleInterval > 0 {
		periodic = append(periodic, river.NewPeriodicJob(river.PeriodicInterval(cfg.ScheduleInterval),
			func() (river.JobArgs, *river.InsertOpts) { return scheduleArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true}))
	}

	qcfg := pool.Config().Copy()
	qcfg.PrepareConn = nil // as db.Unlabel
	qcfg.MaxConns, qcfg.MinConns = queueConns, 0
	queue, err := pgxpool.NewWithConfig(context.Background(), qcfg)
	if err != nil {
		return nil, fmt.Errorf("queue pool: %w", err)
	}
	e.queue = queue
	client, err := river.NewClient(riverpgxv5.New(queue), &river.Config{
		ID:                   cfg.ID,
		Middleware:           []rivertype.Middleware{jobWatch{b: e.begun}},
		Queues:               map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: cfg.Workers}, memoryQueue: {MaxWorkers: memoryWorkers}},
		Workers:              workers,
		FetchPollInterval:    cfg.FetchPollInterval,
		FetchCooldown:        cfg.FetchCooldown,
		JobTimeout:           cfg.StepTimeout,
		RescueStuckJobsAfter: cfg.RescueAfter,
		// River reports every poll at INFO; the core keeps only its warnings and errors.
		Logger:       slog.New(minLevel{h: cfg.Logger.Handler(), min: slog.LevelWarn}),
		PeriodicJobs: periodic,
		RetryPolicy:  cfg.RetryPolicy,
	})
	if err != nil {
		queue.Close()
		return nil, fmt.Errorf("river client: %w", err)
	}
	e.client = client
	return e, nil
}

// Start starts the workers. Without a journal store besides Postgres the outbox of an earlier
// configuration is dropped: nothing ships it, and a store connected later gets no history.
func (e *Engine) Start(ctx context.Context) error {
	// cursors of subscribers no longer configured hold nothing back; without any the outbox goes
	sys := tenant.System(ctx, tenant.Cleanup) // of every organization
	if err := entitlement.Prune(sys, e.pool, e.points.Subscribers()); err != nil {
		return err
	}
	if e.drv.Journal == nil {
		tag, err := e.pool.Exec(sys, `DELETE FROM journal_outbox`)
		if err != nil {
			return err
		}
		if n := tag.RowsAffected(); n > 0 {
			e.log.Info("journal outbox dropped: CHARTER_CH_URL is not set", "records", n)
		}
	}
	return e.client.Start(ctx)
}

// RescueAfter is how long a step of a crashed process stays taken before River returns it to the
// queue: a run open longer than that is stuck.
func (e *Engine) RescueAfter() time.Duration { return e.rescueAfter }

// Stop waits for running steps to finish.
func (e *Engine) Stop(ctx context.Context) error {
	err := e.client.Stop(ctx)
	e.queue.Close()
	return err
}

// StopAndCancel cancels running steps; they are retried by the next engine.
func (e *Engine) StopAndCancel(ctx context.Context) error {
	err := e.client.StopAndCancel(ctx)
	e.queue.Close()
	return err
}

// Accept creates a run for a launch. A repeated delivery returns the existing run, to a caller that
// sees it. A launch through the API (env.Intake) is checked before anything of the agent is read.
func (e *Engine) Accept(ctx context.Context, agent, scenario string, env Envelope) (runID string, duplicate bool, err error) {
	keyOK := usableObjectKey(env.Object.Key) // before the mask: its round trip through JSON mends broken UTF-8
	env = e.maskEnvelope(ctx, env)
	if env.ReceivedAt.IsZero() {
		env.ReceivedAt = e.now()
	}
	if env.Trace.TraceID == "" {
		env.Trace = telemetry.New("")
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := checkIntake(ctx, tx, env.Intake, agent); err != nil {
		return "", false, err
	}

	cv, err := ConnectionVersion(ctx, tx, agent, env.Connection)
	if err != nil {
		return "", false, err
	}
	versionID := cv.VersionID
	if _, ok := cv.Package.Scenarios[scenario]; !ok {
		return "", false, fmt.Errorf("%s has no scenario %q", agent, scenario)
	}
	if err := applyConnection(cv, agent, scenario, &env); err != nil {
		return "", false, err
	}
	byKey := ByObjectKey(cv.Package.Scenarios[scenario], env)
	if byKey && !keyOK {
		return "", false, fmt.Errorf("%s/%s: %w", agent, scenario, ErrNoObjectKey)
	}
	// runs.start: a caller of the API gets the refusal; a launch without one (a schedule, a message)
	// is kept and ends suspended, so the refusal is in the journal and a schedule does not retry it
	if d, err := e.startAllowed(ctx, tx, agent); err != nil {
		return "", false, err
	} else if d != nil {
		if env.Intake != nil || env.Webhook != "" {
			return "", false, d
		}
		env.Denied = &Refusal{Entitlement: d.Entitlement, Reason: d.Reason}
	}
	if env.Conversation != nil && takesKeys(cv.Package) {
		// a key pasted into a conversation with an agent that writes integrations: neither the model nor
		// the history of the conversation keeps it (spec 019)
		c := *env.Conversation
		c.Text, _ = hideKeys(c.Text)
		env.Conversation = &c
		env.Payload = withText(env.Payload, c.Text) // the same words as they came
	}
	if byKey && env.Denied == nil {
		if err := keyObject(ctx, tx, cv, agent, &env); err != nil {
			return "", false, err
		}
	}
	envJSON, err := json.Marshal(env)
	if err != nil {
		return "", false, err
	}
	if env.open != nil {
		if err := env.open(ctx, tx); err != nil {
			return "", false, err
		}
	}

	id := uuid.New()
	org, err := insertRun(ctx, tx, newRun{ID: id, VersionID: versionID, Agent: agent, Scenario: scenario, Env: env,
		EnvJSON: envJSON, IdemKey: idempotencyKey(agent, scenario, env), ObjectID: objectID(env)})
	if err != nil {
		return "", false, err
	}
	if env.Denied == nil {
		if err := e.emitRunStart(ctx, tx, id, agent, objectID(env)); err != nil {
			return "", false, err
		}
	}
	if oid := objectID(env); oid != nil && byKey {
		if err := runEvent(ctx, tx, objectStream(*oid), id, "", scenario, "accepted", "", ""); err != nil {
			return "", false, err
		}
	}
	if env.DeliveryID != "" {
		tag, err := tx.Exec(ctx, `
			INSERT INTO deliveries (agent, connection, source, delivery_id, run_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`, agent, env.Connection, env.Trigger.Source, env.DeliveryID, id)
		if err != nil {
			return "", false, err
		}
		if tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			var existing uuid.UUID
			if err := e.pool.QueryRow(ctx, `SELECT run_id FROM deliveries WHERE agent = $1 AND connection = $2 AND source = $3 AND delivery_id = $4`,
				agent, env.Connection, env.Trigger.Source, env.DeliveryID).Scan(&existing); err != nil {
				return "", false, err
			}
			// the run of a delivery is told only to whom it is visible (FR-029)
			if seen, err := duplicateSeen(ctx, e.pool, env.Intake, existing); err != nil {
				return "", false, err
			} else if !seen {
				return "", false, ErrDuplicateUnseen
			}
			return existing.String(), true, nil
		}
	}
	if env.Conversation != nil {
		about, err := saveUserMessage(ctx, tx, agent, env, id)
		if err != nil {
			return "", false, err
		}
		if to, ok := streamOf(env); ok {
			if err := nameConversation(ctx, tx, to, env.Conversation.ID, e.mask.In(ctx).String(about), true); err != nil {
				return "", false, err
			}
		}
	}
	if _, err := e.client.InsertTx(ctx, tx, stepArgs{RunID: id.String(), Org: org}, nil); err != nil {
		return "", false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, err
	}
	return id.String(), false, nil
}

// ErrNoObjectKey refuses an event or a call to a scenario that works on the object its key names when
// the key is missing or unusable: without it the state the scenario writes would be lost.
var ErrNoObjectKey = fmt.Errorf("the scenario works on the object the event names: X-Charter-Object-Key is required, at most %d bytes of UTF-8", maxObjectKey)

const maxObjectKey = 512

func usableObjectKey(key string) bool {
	return key != "" && len(key) <= maxObjectKey && utf8.ValidString(key)
}

// ByObjectKey says whether a run of the scenario from env works on the object the key of the event
// names (spec 017): the scenario declares spec.object and an event or a call starts it.
func ByObjectKey(scn Scenario, env Envelope) bool {
	return scn.Object != nil && env.Conversation == nil && (env.Trigger.Type == "event" || env.Trigger.Type == "call" || env.Trigger.Type == TriggerRun)
}

// CheckObjectKeys refuses a batch of launches before any of them is accepted when one of them goes to a
// scenario that works on the object its key names and has no usable key: a refusal after the first
// runs would leave the rest of the batch unrun on every retry.
func (e *Engine) CheckObjectKeys(ctx context.Context, agent, connection string, scenarios []string, envs []Envelope) error {
	cv, err := ConnectionVersion(ctx, e.pool, agent, connection)
	if err != nil {
		return err
	}
	for _, s := range scenarios {
		for _, env := range envs {
			if ByObjectKey(cv.Package.Scenarios[s], env) && !usableObjectKey(env.Object.Key) {
				return fmt.Errorf("%s/%s: %w", agent, s, ErrNoObjectKey)
			}
		}
	}
	return nil
}

// keyObject finds or makes the object the key of an event names in the agent and the connection, and
// takes it out of the archive: an archive by idleness is a cleanup, not a decision; a pause stops events.
// One statement for two events with a new key at once; the old archived_at comes back as the update
// leaves it, and the row is locked for the rest of the transaction.
func keyObject(ctx context.Context, tx pgx.Tx, cv ConnVersion, agent string, env *Envelope) error {
	spec := cv.Package.Object
	if spec == nil {
		return fmt.Errorf("%s: %w", agent, ErrNoObjectSpec)
	}
	stage := ""
	if len(spec.Stages) > 0 {
		stage = spec.Stages[0].ID
	}
	by := env.Initiator.ID
	if by == "" {
		by = env.Trigger.Source
	}
	id := uuid.New()
	var got uuid.UUID
	var archived *time.Time
	if err := tx.QueryRow(ctx, `
		INSERT INTO objects (id, agent, connection, key, title, agent_version_id, stage, created_by)
		VALUES ($1, $2, $3, $4, $4, $5, $6, $7)
		ON CONFLICT ON CONSTRAINT objects_agent_connection_key_org DO UPDATE SET updated_at = now()
		RETURNING id, archived_at`, id, agent, env.Connection, env.Object.Key, cv.VersionID, stage, by).Scan(&got, &archived); err != nil {
		return err
	}
	if got == id {
		if _, err := appendEvent(ctx, tx, id, "object", map[string]any{"title": env.Object.Key, "attrs": map[string]any{}, "created_by": by}); err != nil {
			return err
		}
	}
	if archived != nil {
		if _, err := tx.Exec(ctx, `UPDATE objects SET archived_at = NULL WHERE id = $1`, got); err != nil {
			return err
		}
		if _, err := appendEvent(ctx, tx, got, "object", map[string]any{"archived": false}); err != nil {
			return err
		}
	}
	env.Object.ID = got.String()
	return nil
}

// applyConnection checks that the connection takes this launch and sets where the answer goes, by
// the mode ConnectionVersion gives: without a grant the journal, and the shadow channel its owner proved; in shadow the shadow channel,
// if any; live the place of the launch, else the reply channel of the connection. A launch through
// the API names another place only when the grant lets it (reply_redirect).
func applyConnection(cv ConnVersion, agent, scenario string, env *Envelope) error {
	pkg := cv.Package
	if len(pkg.Connections) == 0 {
		return nil // package from before connections were stored
	}
	c, ok := pkg.Connections[env.Connection]
	switch {
	case !ok:
		return fmt.Errorf("%s/%s: %w", agent, env.Connection, ErrNoConnection)
	case !c.enables(scenario):
		return fmt.Errorf("%s/%s, scenario %s: %w", agent, env.Connection, scenario, ErrNotEnabled)
	case cv.Mode == EffPaused:
		return fmt.Errorf("%s/%s: %w", agent, env.Connection, ErrPaused)
	}
	if env.Intake != nil && env.Reply != nil && (cv.Grant == nil || !cv.Grant.ReplyRedirect) {
		env.Reply = nil
	}
	switch cv.Mode {
	case EffUngranted:
		env.Shadow, env.Ungranted, env.Reply = true, true, cv.Place
	case EffShadow:
		env.Shadow, env.Reply = true, nil
		if ch := c.Channels["shadow"]; ch != "" {
			env.Reply = &driver.Target{Channel: ch}
		}
	default:
		if env.Reply == nil && c.Channels["reply"] != "" {
			env.Reply = &driver.Target{Channel: c.Channels["reply"]}
		}
	}
	if env.Talk {
		env.Reply = nil // what a person says in the UI is not told in the chat of the team
	}
	return nil
}

// Route lists the scenarios of a connection that a source of the given trigger type launches,
// with the connection's settings for the source. A source the connection does not bind launches nothing.
func (e *Engine) Route(ctx context.Context, agent, connection, triggerType, source string) ([]string, ConnectionTrigger, error) {
	cv, err := ConnectionVersion(ctx, e.pool, agent, connection)
	if err != nil {
		return nil, ConnectionTrigger{}, err
	}
	pkg := cv.Package
	c, ok := pkg.Connections[connection]
	if !ok {
		return nil, ConnectionTrigger{}, fmt.Errorf("%s/%s: %w", agent, connection, ErrNoConnection)
	}
	ct, bound := c.Triggers[source]
	if !bound {
		return nil, ct, nil
	}
	var out []string
	for _, s := range c.Scenarios {
		for _, t := range pkg.Scenarios[s].Triggers {
			if t.Type == triggerType && t.Source == source {
				out = append(out, s)
				break
			}
		}
	}
	return out, ct, nil
}

// Listeners lists who hears messages: for every agent identity, the connections that bind a message
// source of an enabled scenario. Channel drivers listen as these accounts.
func (e *Engine) Listeners(ctx context.Context) ([]driver.Listener, error) {
	var out []driver.Listener
	err := e.eachOrg(ctx, func(ctx context.Context, agents []string) error {
		conns, err := connectionVersionsOf(ctx, e.pool, agents, e.log.Warn)
		if err != nil {
			return err
		}
		for _, agent := range sortedNames(conns) {
			for _, c := range conns[agent] {
				out = append(out, listenersOf(c.connVersion, tenant.Org(ctx))...)
			}
		}
		return nil
	})
	return out, err
}

// listenersOf are the listeners of a connection of an agent of org.
func listenersOf(cc connVersion, org uuid.UUID) []driver.Listener {
	var out []driver.Listener
	// a connection without a grant listens to no chat: only its owner talks to it, in the UI
	if cc.cv.Mode == EffPaused || cc.cv.Mode == EffUngranted {
		return nil
	}
	a := struct {
		agent string
		pkg   Package
	}{cc.agent, cc.only()}
	for cname, c := range a.pkg.Connections {
		for src, ct := range c.Triggers {
			if !hasTrigger(a.pkg, c, "message", src) || ct.Receiver == ReceiverWeb {
				continue // the core API receives web sources, channel drivers do not listen for them
			}
			for _, id := range a.pkg.Agent.Spec.Identities {
				out = append(out, driver.Listener{System: id.System, Account: id.Account,
					Agent: a.agent, Connection: cname, Source: src, Places: ct.Channels, Org: org.String()})
			}
		}
	}
	return out
}

func hasTrigger(p Package, c Connection, typ, source string) bool {
	for _, s := range c.Scenarios {
		for _, t := range p.Scenarios[s].Triggers {
			if t.Type == typ && t.Source == source {
				return true
			}
		}
	}
	return false
}

// Converse takes a message for an agent: the connection must bind the source, the author must be
// allowed, the source must start exactly one scenario.
func (e *Engine) Converse(ctx context.Context, m driver.Incoming) (string, bool, error) {
	id, dup, err := e.converseIn(ctx, m)
	if outage.Down(err) {
		err = fmt.Errorf("%w: %w", driver.ErrAway, err)
	}
	return id, dup, err
}

func (e *Engine) converseIn(ctx context.Context, m driver.Incoming) (string, bool, error) {
	if org, err := uuid.Parse(m.Org); err == nil {
		ctx = tenant.With(ctx, org) // the listener said whose agent it is
	}
	ctx, err := e.inAgentOrg(ctx, m.Agent, m.Connection)
	if err != nil {
		return "", false, err
	}
	run, dup, err := e.converse(ctx, nil, m, Object{}, shown{})
	if errors.Is(err, driver.ErrForbidden) && m.MessageID != "" {
		// every core hears the message: one of them tells the person
		tag, werr := e.pool.Exec(ctx, `INSERT INTO chat_refusals (agent, source, message_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, m.Agent, m.Source, m.MessageID)
		if werr != nil {
			e.log.Warn("who tells of a refusal is not known", "agent", m.Agent, "err", werr)
		}
		dup = werr == nil && tag.RowsAffected() == 0
	}
	return run, dup, err
}

// shown is what a message of the UI has beside its text: an answer of the published agent, or what the person has
// just connected.
type shown struct {
	quote     *Quote
	connected []ConnectedItem
}

// converse takes a message; obj is the business object a conversation is about, or nothing: then
// the conversation is the object (a chat thread). with is what the message shows beside its text.
func (e *Engine) converse(ctx context.Context, in *Intake, m driver.Incoming, obj Object, with shown) (string, bool, error) {
	scenarios, ct, err := e.Route(ctx, m.Agent, m.Connection, "message", m.Source)
	if err != nil {
		return "", false, err
	}
	switch {
	case len(scenarios) == 0:
		return "", false, fmt.Errorf("%s/%s binds no message source %s: %w", m.Agent, m.Connection, m.Source, ErrNotEnabled)
	case len(scenarios) > 1:
		return "", false, fmt.Errorf("message source %s starts several scenarios: %w", m.Source, ErrNotEnabled)
	case obj.ID != "": // of the UI, about an object: MayTalk was asked
	case ct.Receiver == ReceiverWeb:
		// whom a system names is a person like any other: a name does not make them the owner
		seenBy, err := seenByOf(ctx, e.pool, m.Agent)
		if err != nil {
			return "", false, err
		}
		if !ct.webAllows(seenBy, m.Author, m.Groups, false) {
			return "", false, driver.ErrForbidden
		}
	case !ct.allows(m.Author, m.Groups):
		return "", false, driver.ErrForbidden
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return "", false, err
	}
	delivery := m.MessageID
	if obj.ID == "" {
		// a conversation of the UI is not continued through a channel, whoever knows its id
		if ours, err := e.uiConversation(ctx, m.Conversation); err != nil {
			return "", false, err
		} else if ours {
			return "", false, ErrAgentNotFound
		}
		obj = Object{Key: m.Conversation}
	} else {
		delivery = m.Conversation + ":" + m.MessageID // a client's message ID is unique within its conversation
	}
	env := Envelope{
		DeliveryID:   delivery,
		Trigger:      Trigger{Type: "message", Source: m.Source},
		Connection:   m.Connection,
		Object:       obj,
		Initiator:    Initiator{Kind: "human", ID: m.Author, Account: m.Account, Token: m.Token},
		Conversation: &Conversation{ID: m.Conversation, MessageID: m.MessageID, Author: m.Author, Text: m.Text, Files: m.Files, Links: m.Links, Quote: with.quote, Connected: with.connected},
		Payload:      payload,
		Trace:        telemetry.New(""),
		Intake:       in,
	}
	if m.Reply.Channel != "" {
		reply := m.Reply
		env.Reply = &reply
	}
	return e.Accept(ctx, m.Agent, scenarios[0], env)
}

// ErrNotCallable means the scenario has no call trigger.
var ErrNotCallable = errors.New("scenario has no call trigger")

// CallSource returns the source of the scenario's call trigger. A call names the scenario itself,
// so the connection does not bind it; Accept still checks that the connection enables the scenario.
func (e *Engine) CallSource(ctx context.Context, agent, connection, scenario string) (string, error) {
	cv, err := ConnectionVersion(ctx, e.pool, agent, connection)
	if err != nil {
		return "", err
	}
	pkg := cv.Package
	scn, ok := pkg.Scenarios[scenario]
	if !ok {
		return "", fmt.Errorf("%s has no scenario %q", agent, scenario)
	}
	for _, t := range scn.Triggers {
		if t.Type == "call" {
			return t.Source, nil
		}
	}
	return "", fmt.Errorf("%s/%s: %w", agent, scenario, ErrNotCallable)
}

// idempotencyKey: connection, scenario, object and input fingerprint.
// Messages are deduplicated by message ID only: the same words twice in a conversation are two turns.
func idempotencyKey(agent, scenario string, env Envelope) string {
	if env.Object.Key == "" || env.Conversation != nil || env.Webhook != "" {
		return ""
	}
	h := sha256.Sum256(env.Payload)
	return agent + "/" + env.Connection + "/" + scenario + "/" + env.Object.Key + "/" + hex.EncodeToString(h[:8])
}

// Fingerprint is the SHA-256 of an action's canonical JSON parameters.
func Fingerprint(action json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(action, &v); err != nil {
		return "", err
	}
	canon, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(canon)
	return hex.EncodeToString(h[:]), nil
}

// Resolve answers an approval wait. approve=false rejects the draft.
//
// A channel driver calls it when a person presses a button: the channel vouches for the person.
// A publication of a package is not confirmed from a chat: who confirms and the summary are checked
// only in the UI and the API.
func (e *Engine) Resolve(ctx context.Context, waitID string, by driver.Person, fingerprint string, approve bool) error {
	return e.pressed(ctx, waitID, by, fingerprint, approve, nil)
}

// pressed answers a wait by a press in a chat; steps are the changes agreed to, nil – all of them.
func (e *Engine) pressed(ctx context.Context, waitID string, by driver.Person, fingerprint string, approve bool, steps []string) error {
	ctx, err := e.inWaitOrg(ctx, waitID)
	if err != nil {
		return err
	}
	if approve {
		builtin, err := e.waitBuiltin(ctx, waitID)
		if err != nil {
			return err
		}
		if builtin == ActionPublish {
			return &PublishError{Code: "chat_refused", Msg: "a publication of a package is confirmed in the interface or the API, not in a chat"}
		}
	}
	var system bool
	if err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM waits w JOIN drafts d ON d.id = w.draft_id WHERE w.id = $1 AND d.access_id IS NOT NULL)`,
		waitID).Scan(&system); err != nil {
		return err
	}
	if system {
		// the key is of the owner: a press counts when the chat says that it is them and nobody else
		owner, theirs, err := e.pressedByOwner(ctx, waitID, by)
		if err != nil || !theirs {
			e.log.Warn("a change with the key of an owner is answered in a chat by somebody else", "wait", waitID, "err", err)
			return &PublishError{Code: "chat_refused", Msg: "a change with the key of the owner is confirmed by them, in the interface or in their direct messages"}
		}
		return e.resolve(ctx, waitID, Approver{Name: by.Login, Account: owner, Steps: steps}, fingerprint, approve, false, approvedByPerson)
	}
	return e.resolve(ctx, waitID, Approver{Name: by.Login, Steps: steps}, fingerprint, approve, false, approvedByPerson)
}

// Approver is who answers a wait: the name, the account (uuid.Nil without one) and whether as the
// platform. A publication without a creator of its object belongs to the account of who approved.
type Approver struct {
	Name     string
	Account  uuid.UUID
	Platform bool
	// Groups, Token and Login are as of a Person: whether they may still talk to the agent.
	Groups []string
	Token  string
	Login  string
	// Steps are the ticked steps of a question about several changes; nil – all of them, empty – none, which is a no.
	Steps []string
}

// ResolveAsSystem answers a wait for a token of the core: the draft counts as approved by a system,
// which an access with approval: required does not take.
func (e *Engine) ResolveAsSystem(ctx context.Context, waitID, by, fingerprint string, approve bool) error {
	return e.ResolveAsToken(ctx, waitID, Approver{Name: by}, fingerprint, approve, true)
}

// ResolveAsToken is ResolveAsSystem for a token of the API: its account and platform role go with
// the approval. any is a token that answers any wait of the agent (the platform, a token of its
// owner); any other token answers as the role of its account on the object, as a person does.
func (e *Engine) ResolveAsToken(ctx context.Context, waitID string, a Approver, fingerprint string, approve, any bool) error {
	return e.resolve(ctx, waitID, a, fingerprint, approve, !any, approvedBySystem)
}

// ResolveAsOwner answers a wait for a person logged in to the UI: an approver by account on the
// object the run is about (an owner by default), checked in the same transaction that answers. any
// is a person who answers any wait of the agent: its owner or the platform; the rule of the package
// that the approver is not the initiator holds for them too.
func (e *Engine) ResolveAsOwner(ctx context.Context, waitID string, who audit.Actor, fingerprint string, approve, any bool) error {
	return e.ResolveAsPerson(ctx, waitID, Approver{Name: who.Name, Account: who.Account}, fingerprint, approve, any)
}

// ResolveAsPerson is ResolveAsOwner with the platform role of the person.
func (e *Engine) ResolveAsPerson(ctx context.Context, waitID string, a Approver, fingerprint string, approve, any bool) error {
	return e.resolve(ctx, waitID, a, fingerprint, approve, !any, approvedByPerson)
}

func (e *Engine) resolve(ctx context.Context, waitID string, a Approver, fingerprint string, approve, owner bool, kind string) error {
	by, account := a.Name, a.Account
	approve = approve && (a.Steps == nil || len(a.Steps) > 0)
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var runID uuid.UUID
	var agent, connection, draftFP, initiator, initiatorAccount string
	var distinct, isOwner, system, holds, list bool
	// a person answers as a role on the object: the approvers of the scenario, an owner by default
	err = tx.QueryRow(ctx, `
		SELECT w.run_id, r.agent, r.connection, coalesce(w.fingerprint, d.fingerprint), d.initiator, coalesce(r.envelope -> 'initiator' ->> 'account', ''),
		       coalesce((v.package -> 'scenarios' -> r.scenario -> 'approval' ->> 'distinct_approver')::bool,
		                (v.package -> 'scenarios' -> r.scenario -> 'question' ->> 'distinct_approver')::bool, false),
		       `+approverRole("$2")+`, d.access_id IS NOT NULL, `+mayAnswer("$2", "true")+`, w.fingerprint IS NOT NULL
		FROM waits w
		JOIN drafts d ON d.id = w.draft_id
		JOIN runs r ON r.id = w.run_id
		JOIN agent_versions v ON v.id = r.agent_version_id
		WHERE w.id = $1 AND w.state = 'open'
		FOR UPDATE OF w`, waitID, nullAccount(account)).Scan(&runID, &agent, &connection, &draftFP, &initiator, &initiatorAccount, &distinct, &isOwner, &system, &holds, &list)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWaitClosed
	}
	if err != nil {
		return err
	}
	if system {
		// the key is of the owner of the agent: a person logged in as them answers, nobody for them
		if !holds || kind != approvedByPerson || account == uuid.Nil {
			return ErrNotApprover
		}
	} else if owner && !isOwner {
		return ErrNotApprover
	} else if owner && approve {
		// they answer by a role on the object or as the person of the talk: once the agent is closed to them they
		// take the action back and start none. An agent nobody talks to in the UI is not closed so
		err := mayTalk(ctx, tx, agent, connection, Person{Actor: audit.Actor{Name: a.Name, Account: account, Token: a.Token}, Groups: a.Groups, Login: a.Login})
		if errors.Is(err, driver.ErrForbidden) {
			return ErrAgentClosed
		}
		if err != nil && !errors.Is(err, ErrNoWebSource) && !errors.Is(err, ErrNoConnection) { // a connection that is gone: grantLost, below
			return err
		}
	}
	if approve && fingerprint != draftFP {
		return ErrFingerprint
	}
	// the same person: by accounts when both have one, by names otherwise (a chat knows names only)
	same := initiator != "" && by == initiator
	if account != uuid.Nil && initiatorAccount != "" {
		same = account.String() == initiatorAccount
	}
	if approve && distinct && same {
		return ErrSameApprover
	}
	if approve {
		off, err := e.held(ctx, tx, agent, connection, true)
		if err != nil {
			return err
		}
		if off == "" {
			// a wait opens only in a live run: its connection must still be live to act
			if lost, err := grantLost(ctx, tx, agent, connection, false); err != nil {
				return err
			} else if lost {
				off = "the connection is no longer live"
			}
		}
		if off != "" {
			if err := e.cancelWait(ctx, tx, waitID, runID, by, "agent switched off before approval: "+off); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			return ErrSuspended
		}
	}

	state, next, status := "rejected", Responding, StatusCancelled
	if approve {
		state, next, status = "approved", Executing, ""
	}
	if _, err := tx.Exec(ctx, `UPDATE waits SET state = $2, resolved_by = $3, resolved_at = now() WHERE id = $1`,
		waitID, state, by); err != nil {
		return err
	}
	switch {
	case list && approve:
		if err := answerRest(ctx, tx, runID, a.Steps, by, kind, nullAccount(account), a.Platform); err != nil {
			return err
		}
	case list:
		if err := rejectRest(ctx, tx, runID); err != nil {
			return err
		}
	case approve:
		if _, err := tx.Exec(ctx, `UPDATE drafts d SET approved_by = $2, approved_kind = $3, approved_account = $4, approved_platform = $5
			FROM waits w WHERE w.id = $1 AND d.id = w.draft_id`,
			waitID, by, kind, nullAccount(account), a.Platform); err != nil {
			return err
		}
	}
	if list {
		answer := "no"
		if approve {
			answer = "yes"
		}
		if err := auditAnswer(ctx, tx, audit.Actor{Name: by, Account: account}, waitID, runID, answer); err != nil {
			return err
		}
	}
	if err := e.transition(ctx, tx, runID, Approving, next, status, "", e.now(), 1); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// cancelWait closes an open wait of a switched-off agent in tx: the run ends suspended and the
// place it answers in hears that nothing was done.
func (e *Engine) cancelWait(ctx context.Context, tx pgx.Tx, waitID string, runID uuid.UUID, by, why string) error {
	if err := closeWait(ctx, tx, waitID, by); err != nil {
		return err
	}
	return e.transition(ctx, tx, runID, Approving, Recording, StatusSuspended, why, e.now(), 1)
}

// CancelRunning cuts the runs of a stopped agent, or of one connection, that are asking the model now:
// a loop of the model with tools goes on for minutes, and the gate before the model stops only the next
// call. What waits in the queue ends at that gate with no call; what acts or answers finishes (015).
// A run that moved past the cut meanwhile is skipped. It returns how many were cut.
func (e *Engine) CancelRunning(ctx context.Context, agent, connection string, who audit.Actor, reason string) (int, error) {
	return e.cancelRunning(ctx, []string{agent}, connection, who, "agent stopped: "+reason, false)
}

// cancelRunning is CancelRunning for a set of agents in one query, nil – for the organization of ctx whole; why is the reason in the journal. live
// leaves the runs in shadow alone: a talk of an owner may be in shadow over a live connection.
func (e *Engine) cancelRunning(ctx context.Context, agents []string, connection string, who audit.Actor, why string, live bool) (int, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT r.id FROM runs r
		WHERE (r.agent = ANY($1) OR ($1::text[] IS NULL AND r.org_id = charter_org())) AND ($2 = '' OR r.connection = $2) AND r.state = $3
		  AND (NOT $4 OR (r.envelope->>'shadow')::boolean IS NOT TRUE)
		  AND EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'charter_run_step' AND j.state = 'running'
		              AND j.args @> jsonb_build_object('run_id', r.id::text))`, agents, connection, string(Modeling), live)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		res, err := e.CancelAs(ctx, id, who, why)
		switch {
		case errors.Is(err, ErrRunFinished), errors.Is(err, ErrRunActing), errors.Is(err, errStale), errors.Is(err, ErrRunNotFound):
			continue
		case err != nil:
			return n, err
		}
		if !res.Already {
			n++
		}
	}
	return n, nil
}

// CancelWaits closes the open waits of an agent, or of one connection, after it is switched off.
// It returns how many were closed.
func (e *Engine) CancelWaits(ctx context.Context, agent, connection, by string) (int, error) {
	return e.cancelWaits(ctx, []string{agent}, connection, by, "agent switched off while waiting for approval")
}

// CancelSystemWaits closes the open waits of the changes an agent would make in a system by the connection its
// owner took back.
func (e *Engine) CancelSystemWaits(ctx context.Context, agent, system, by string) (int, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT w.id::text, d.id, w.fingerprint IS NOT NULL FROM waits w JOIN runs r ON r.id = w.run_id JOIN drafts d ON (d.id = w.draft_id AND w.fingerprint IS NULL OR d.wait_id = w.id)
		WHERE w.state = 'open' AND r.agent = $1 AND d.access_id IS NOT NULL AND d.bound ->> 'system' = $2`, agent, system)
	if err != nil {
		return 0, err
	}
	return e.closeChanges(ctx, rows, by, "the owner took the connection to "+system+" back")
}

// CancelConnectionWaits closes the open waits of the changes that would go by the connections: their key is another one
// now, or gone.
func (e *Engine) CancelConnectionWaits(ctx context.Context, connections []string, by string) (int, error) {
	rows, err := e.pool.Query(ctx, `SELECT w.id::text, d.id, w.fingerprint IS NOT NULL FROM waits w JOIN drafts d ON (d.id = w.draft_id AND w.fingerprint IS NULL OR d.wait_id = w.id) WHERE w.state = 'open' AND d.access_id = ANY($1::uuid[])`, connections)
	if err != nil {
		return 0, err
	}
	return e.closeChanges(ctx, rows, by, "the key of the connection was changed or taken away")
}

// CancelFunctionWaits closes the open waits of the changes that would go by functions of a system that are off now: for the
// agents of owner, or of everybody in the organization of ctx when it is uuid.Nil.
func (e *Engine) CancelFunctionWaits(ctx context.Context, owner uuid.UUID, system string, functions []string, by string) (int, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT w.id::text, d.id, w.fingerprint IS NOT NULL FROM waits w JOIN drafts d ON (d.id = w.draft_id AND w.fingerprint IS NULL OR d.wait_id = w.id) JOIN system_connections c ON c.id = d.access_id
		WHERE w.state = 'open' AND c.org_id = charter_org() AND ($1 = '00000000-0000-0000-0000-000000000000'::uuid OR c.owner_account = $1)
			AND c.system = $2 AND d.bound ->> 'function' = ANY($3)`, owner, system, functions)
	if err != nil {
		return 0, err
	}
	return e.closeChanges(ctx, rows, by, "the function was switched off")
}

// CancelLeaverWaits closes the open waits of the changes the agents of owner would make with keys that were erased when
// owner was removed from the organization of ctx.
func (e *Engine) CancelLeaverWaits(ctx context.Context, owner uuid.UUID, by string) (int, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT w.id::text, d.id, w.fingerprint IS NOT NULL FROM waits w JOIN runs r ON r.id = w.run_id JOIN drafts d ON (d.id = w.draft_id AND w.fingerprint IS NULL OR d.wait_id = w.id)
			JOIN system_connections c ON c.org_id = r.org_id AND c.agent = r.agent AND c.system = d.bound ->> 'system'
		WHERE w.state = 'open' AND d.access_id IS NOT NULL AND r.org_id = charter_org()
			AND c.owner_account = $1 AND c.object_id IS NULL AND c.check_reason = $2`, owner, integration.OwnerLeft)
	if err != nil {
		return 0, err
	}
	return e.closeChanges(ctx, rows, by, "the owner of the agent was removed from the organization")
}

// cancelWaits is CancelWaits for a set of agents in one query, nil – for the organization of ctx whole; why is the reason in the journal.
func (e *Engine) cancelWaits(ctx context.Context, agents []string, connection, by, why string) (int, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT w.id::text FROM waits w JOIN runs r ON r.id = w.run_id
		WHERE w.state = 'open' AND (r.agent = ANY($1) OR ($1::text[] IS NULL AND r.org_id = charter_org())) AND ($2 = '' OR r.connection = $2)`, agents, connection)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	return e.closeWaits(ctx, ids, by, why)
}

// closeChanges ends what waits for people and cannot go any more, by rows of a question, a draft of it and whether it is
// about several changes: such a question loses only its steps, any other is closed.
func (e *Engine) closeChanges(ctx context.Context, rows pgx.Rows, by, why string) (int, error) {
	var single []string
	steps := map[string][]uuid.UUID{}
	var wait string
	var draft uuid.UUID
	var list bool
	if _, err := pgx.ForEachRow(rows, []any{&wait, &draft, &list}, func() error {
		if list {
			steps[wait] = append(steps[wait], draft)
		} else {
			single = append(single, wait)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	n, err := e.closeWaits(ctx, single, by, why)
	if err != nil {
		return n, err
	}
	m, err := e.refuseWaiting(ctx, steps, by, why)
	return n + m, err
}

func (e *Engine) closeWaits(ctx context.Context, ids []string, by, why string) (int, error) {
	n := 0
	for _, id := range ids {
		closed, err := e.cancelOne(ctx, id, by, why)
		if err != nil {
			return n, err
		}
		if closed {
			n++
		}
	}
	return n, nil
}

func (e *Engine) cancelOne(ctx context.Context, waitID, by, why string) (bool, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var runID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT run_id FROM waits WHERE id = $1 AND state = 'open' FOR UPDATE`, waitID).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // resolved meanwhile
	}
	if err != nil {
		return false, err
	}
	if err := e.cancelWait(ctx, tx, waitID, runID, by, why); err != nil {
		if errors.Is(err, errStale) {
			return false, nil
		}
		return false, err
	}
	return true, tx.Commit(ctx)
}

// transition moves a run from one state to the next in tx and enqueues the next step.
func (e *Engine) transition(ctx context.Context, tx pgx.Tx, runID uuid.UUID, from, to State,
	status, errText string, started time.Time, attempt int) error {
	errText = e.mask.In(ctx).String(errText)
	stage := stageStatus(from, to, status, errText)
	stageErr := ""
	if stage != stepOK {
		stageErr = errText
	}
	// run_steps first, then runs: the same order as a late write of a call
	// one statement closes what is open and opens the next stage (not after done): the closed rows
	// and the new one are of different stages, and entry counts the closed ones. The query reads closed to
	// its end: EXISTS would take one row, and the next stage would open before the rest is closed
	var closed bool
	err := tx.QueryRow(ctx, `
		WITH closed AS (
			UPDATE run_steps
			SET status = CASE WHEN kind = 'stage' THEN $2 ELSE 'interrupted' END,
			    outcome = CASE WHEN kind = 'stage' THEN $3 END,
			    error = CASE WHEN kind = 'stage' AND $4 <> '' THEN $4 ELSE error END,
			    finished_at = now(), updated_at = now()
			WHERE run_id = $1 AND status = 'running' RETURNING 1),
		next AS (
			INSERT INTO run_steps (run_id, state, attempt, job_attempt, entry, status, started_at, finished_at)
			SELECT $1, $3, 1, 1, coalesce(max(entry), 0) + 1, 'running', now(), NULL
			FROM run_steps WHERE run_id = $1 AND kind = 'stage' AND state = $3 AND $3 <> 'done'
			HAVING $3 <> 'done')
		SELECT count(*) > 0 FROM closed`, runID, stage, string(to), stageErr).Scan(&closed)
	if err != nil {
		return err
	}
	var org uuid.UUID
	err = tx.QueryRow(ctx, `
		UPDATE runs
		SET state = $3,
		    status = CASE WHEN $4 <> '' THEN $4 ELSE status END,
		    error = CASE WHEN $5 <> '' THEN $5 ELSE error END,
		    wait_ms = wait_ms + CASE WHEN $2 = 'approving' THEN coalesce((
		        SELECT (extract(epoch FROM coalesce(w.resolved_at, now()) - w.created_at) * 1000)::bigint
		        FROM waits w WHERE w.run_id = $1 AND w.kind = 'approval' ORDER BY w.created_at DESC LIMIT 1), 0) ELSE 0 END,
		    state_changed_at = now(),
		    updated_at = now()
		WHERE id = $1 AND state = $2
		RETURNING org_id`, runID, from, to, status, errText).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return errStale
	}
	if err != nil {
		return err
	}
	if from == Approving {
		if err := waitClosedEvent(ctx, tx, runID); err != nil {
			return err
		}
	}
	if !closed {
		// a run in flight across the upgrade has no open row: its stage is recorded closed, as before
		if _, err := tx.Exec(ctx, `
			INSERT INTO run_steps (run_id, state, attempt, outcome, status, error, started_at, finished_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())`,
			runID, from, attempt, string(to), stage, stageErr, started); err != nil {
			return err
		}
	}
	if err := e.runStateEvent(ctx, tx, runID, to); err != nil {
		return err
	}
	if to == Done {
		return e.emitRunDone(ctx, tx, runID)
	}
	_, err = e.client.InsertTx(ctx, tx, stepArgs{RunID: runID.String(), Org: org}, nil)
	return err
}

// Statuses of a row of run_steps.
const (
	stepRunning     = "running"
	stepOK          = "ok"
	stepFailed      = "failed"
	stepInterrupted = "interrupted"
)

// stageStatus is how the stage the run leaves ended: failed when the run fails or the answer goes
// back to the model after validation, interrupted when the run is cancelled. The record that ends the
// run is done whatever the status it writes: a stopped or failed run was recorded all the same.
func stageStatus(from, to State, status, errText string) string {
	switch {
	case from == Recording && to == Done:
		return stepOK
	case status == StatusFailed || status == StatusInvalid || status == StatusBudgetExceeded:
		return stepFailed
	case from == Validating && to == Modeling && errText != "":
		return stepFailed
	case status == StatusCancelled:
		return stepInterrupted
	}
	return stepOK
}

// newRun is a run to insert, with the first row of its journal.
type newRun struct {
	ID, VersionID   uuid.UUID
	Agent, Scenario string
	Env             Envelope
	EnvJSON         []byte
	IdemKey         string
	ObjectID        *uuid.UUID
}

// insertRun inserts a run in accepted with the open row of that stage. Its results are declared when
// the scenario of its version names any.
// insertRun writes the run and its first stage and says its organization: the one of the work.
func insertRun(ctx context.Context, tx pgx.Tx, n newRun) (uuid.UUID, error) {
	var org uuid.UUID
	if err := tx.QueryRow(ctx, `
		INSERT INTO runs (id, agent_version_id, agent, scenario, connection, envelope, object_key, idempotency_key,
		                  state, received_at, object_id, trigger_type, shadow, accepted_token, accepted_account,
		                  steps, state_changed_at, outcomes_declared, trace_id, conversation_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, 0, now(),
		        coalesce((SELECT jsonb_array_length(package -> 'scenarios' -> $4::text -> 'outcomes') > 0
		                  FROM agent_versions WHERE id = $2 AND jsonb_typeof(package -> 'scenarios' -> $4::text -> 'outcomes') = 'array'), false), $16, $17)
		RETURNING org_id`,
		n.ID, n.VersionID, n.Agent, n.Scenario, n.Env.Connection, n.EnvJSON, n.Env.Object.Key, n.IdemKey,
		Accepted, n.Env.ReceivedAt, n.ObjectID, n.Env.Trigger.Type, n.Env.Shadow, acceptedToken(n.Env.Intake), acceptedAccount(n.Env.Intake),
		n.Env.Trace.TraceID, talkID(n.Env)).Scan(&org); err != nil {
		return uuid.Nil, err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO run_steps (run_id, state, attempt, job_attempt, entry, status, started_at, finished_at)
		VALUES ($1, $2, 1, 1, 1, 'running', now(), NULL)`, n.ID, Accepted)
	return org, err
}

// objectID is the run's business object of the core, if any.
func objectID(env Envelope) *uuid.UUID {
	if env.Object.ID == "" {
		return nil
	}
	id, err := uuid.Parse(env.Object.ID)
	if err != nil {
		return nil
	}
	return &id
}

// runStateEvent tells the stream of the object or the talk that a run of it is working, waits for people or is done.
func (e *Engine) runStateEvent(ctx context.Context, tx pgx.Tx, runID uuid.UUID, to State) error {
	state := map[State]string{Preparing: "running", Approving: "waiting", Done: "done"}[to]
	if state == "" {
		return nil
	}
	var obj, talk *uuid.UUID
	var status, errText string
	var env []byte
	var runScenario string
	if err := tx.QueryRow(ctx, `SELECT object_id, conversation_id, status, error, envelope, scenario FROM runs WHERE id = $1`, runID).
		Scan(&obj, &talk, &status, &errText, &env, &runScenario); err != nil {
		return err
	}
	var follow stream
	switch {
	case obj != nil:
		follow = objectStream(*obj)
	case talk != nil:
		follow = stream{id: *talk, talk: true}
	default:
		return nil
	}
	conv, scenario := "", ""
	var en Envelope
	if json.Unmarshal(env, &en) == nil && en.Conversation != nil {
		conv = en.Conversation.ID
	}
	if en.Conversation == nil {
		scenario = runScenario // a run started over the object or by an event with its key
	}
	if state != "done" {
		status, errText = "", ""
	} else if err := closeAnswer(ctx, tx, follow, runID, status); err != nil {
		return err
	} else if en.StartedBy != "" {
		if err := startEnded(ctx, tx, follow, en.StartedBy, runID.String(), status, errText); err != nil {
			return err
		}
	}
	if err := runEvent(ctx, tx, follow, runID, conv, scenario, state, status, errText); err != nil {
		return err
	}
	if state == "done" && obj != nil && en.Prepare != nil {
		return e.stepEnded(ctx, tx, *obj, runID.String(), en, status, errText)
	}
	return nil
}

// minLevel drops records below a level.
type minLevel struct {
	h   slog.Handler
	min slog.Level
}

func (m minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= m.min && m.h.Enabled(ctx, l)
}
func (m minLevel) Handle(ctx context.Context, r slog.Record) error { return m.h.Handle(ctx, r) }
func (m minLevel) WithAttrs(a []slog.Attr) slog.Handler {
	return minLevel{h: m.h.WithAttrs(a), min: m.min}
}
func (m minLevel) WithGroup(n string) slog.Handler { return minLevel{h: m.h.WithGroup(n), min: m.min} }

// ErrWaitNotFound means there is no such wait.
var ErrWaitNotFound = errors.New("wait not found")

// WaitOf is what a wait belongs to: who may see it is decided by them, before its state.
type WaitOf struct {
	Agent string
	// Object is the object the run is about, nil without one; Author the person of its talk, uuid.Nil without.
	Object *string
	Author uuid.UUID
}

// WaitTarget is what wait waitID belongs to.
func (e *Engine) WaitTarget(ctx context.Context, waitID string) (WaitOf, error) {
	var w WaitOf
	if _, err := uuid.Parse(waitID); err != nil {
		return w, ErrWaitNotFound
	}
	var author *uuid.UUID
	err := e.pool.QueryRow(ctx, `SELECT r.agent, r.object_id::text, c.account_id FROM waits w JOIN runs r ON r.id = w.run_id
		LEFT JOIN conversations c ON c.id = r.conversation_id WHERE w.id = $1`, waitID).Scan(&w.Agent, &w.Object, &author)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrWaitNotFound
	}
	if author != nil {
		w.Author = *author
	}
	return w, err
}
