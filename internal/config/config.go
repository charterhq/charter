// Package config builds the core configuration and drivers from the environment.
package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charterhq/charter/drivers/alertmanager"
	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/drivers/clickhouse"
	"github.com/charterhq/charter/drivers/mattermost"
	"github.com/charterhq/charter/internal/driver"
)

// Env reads a variable; values may also come from a file named by NAME_FILE (secrets on disk).
func Env(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if f := os.Getenv(name + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err == nil {
			return string(trimNewline(b))
		}
	}
	return ""
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// Tokens reads API tokens from CHARTER_API_TOKENS: "name:token" pairs separated by commas or newlines.
func Tokens() (map[string]string, error) { return tokensFrom("CHARTER_API_TOKENS") }

// tokensFrom reads "name:token" pairs of a variable into token → name.
func tokensFrom(v string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.FieldsFunc(Env(v), func(r rune) bool { return r == ',' || r == '\n' }) {
		name, tok, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if !ok || name == "" || len(tok) < 16 {
			return nil, fmt.Errorf("%s: each entry is name:token, token at least 16 characters", v)
		}
		// two entries glued by a lost separator read as one token with a colon inside: fail at start, not with 401 later
		if strings.ContainsAny(tok, ": \t\r") {
			return nil, fmt.Errorf("%s: token of %q contains a colon or whitespace, entries must be separated by commas or newlines", v, name)
		}
		if _, dup := out[tok]; dup {
			return nil, fmt.Errorf("%s: token of %q is used twice", v, name)
		}
		out[tok] = name
	}
	return out, nil
}

// RetentionDays reads CHARTER_JOURNAL_RETENTION_DAYS: how many days finished runs without an object
// and a conversation are kept. Unset or 0 keeps them forever.
func RetentionDays() (int, error) {
	v := strings.TrimSpace(Env("CHARTER_JOURNAL_RETENTION_DAYS"))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 3650 {
		return 0, fmt.Errorf("CHARTER_JOURNAL_RETENTION_DAYS must be a number of days from 0 (keep forever) to 3650, got %q", v)
	}
	return n, nil
}

// StepTimeout reads CHARTER_STEP_TIMEOUT: how long one step of a run may take – the worker job, and
// with it every call to the model in the step, and, a minute less, a tool call. Unset means 10 minutes.
func StepTimeout() (time.Duration, error) {
	v := strings.TrimSpace(Env("CHARTER_STEP_TIMEOUT"))
	if v == "" {
		return 10 * time.Minute, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Minute || d > 2*time.Hour {
		return 0, fmt.Errorf("CHARTER_STEP_TIMEOUT must be a duration from 1m to 2h, got %q", v)
	}
	return d, nil
}

// Workers reads CHARTER_WORKERS: how many steps of runs the core does at once. Unset means def.
func Workers(def, most int) (int, error) {
	v := strings.TrimSpace(Env("CHARTER_WORKERS"))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > most {
		return 0, fmt.Errorf("CHARTER_WORKERS must be a number from 1 to %d, got %q", most, v)
	}
	return n, nil
}

// RunChanges reads CHARTER_RUN_CHANGES_MAX: how many changes of systems a run makes at most. Unset means def.
func RunChanges(def, most int) (int, error) {
	v := strings.TrimSpace(Env("CHARTER_RUN_CHANGES_MAX"))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > most {
		return 0, fmt.Errorf("CHARTER_RUN_CHANGES_MAX must be a number from 1 to %d, got %q", most, v)
	}
	return n, nil
}

// RunTokens reads CHARTER_RUN_TOKENS_MAX: how many tokens a run of any agent may take, whatever its package says. Unset
// means 0: the package alone decides.
func RunTokens() (int, error) {
	v := strings.TrimSpace(Env("CHARTER_RUN_TOKENS_MAX"))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1000 {
		return 0, fmt.Errorf("CHARTER_RUN_TOKENS_MAX must be a number from 1000, got %q", v)
	}
	return n, nil
}

// Drain reads how a core stops: CHARTER_DRAIN_TIMEOUT is how long it waits for the work it has begun before another
// core takes it (the limit of a step when unset, 0 – not at all), CHARTER_DRAIN_NOTICE the least time from the signal
// to the end of HTTP, for a proxy to see that the core is leaving (0 when unset).
func Drain(step time.Duration) (wait, notice time.Duration, err error) {
	wait = step
	for name, v := range map[string]*time.Duration{"CHARTER_DRAIN_TIMEOUT": &wait, "CHARTER_DRAIN_NOTICE": &notice} {
		s := strings.TrimSpace(Env(name))
		if s == "" {
			continue
		}
		if *v, err = time.ParseDuration(s); err != nil || *v < 0 || *v > 2*time.Hour {
			return 0, 0, fmt.Errorf("%s must be a duration from 0s to 2h, got %q", name, s)
		}
	}
	return wait, notice, nil
}

// ModelIdleTimeout reads CHARTER_MODEL_IDLE_TIMEOUT: how long a streamed answer of the model may go
// without a part before the call is cut as a model timeout. Unset means 120 seconds.
func ModelIdleTimeout() (time.Duration, error) {
	v := strings.TrimSpace(Env("CHARTER_MODEL_IDLE_TIMEOUT"))
	if v == "" {
		return 120 * time.Second, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 10*time.Second || d > 30*time.Minute {
		return 0, fmt.Errorf("CHARTER_MODEL_IDLE_TIMEOUT must be a duration from 10s to 30m, got %q", v)
	}
	return d, nil
}

// RunSourcesMaxBytes reads CHARTER_RUN_SOURCES_MAX_BYTES: how much of what the model read in one run
// the core keeps for the checks of the result and a new attempt. Unset means 4 MiB.
func RunSourcesMaxBytes() (int, error) {
	v := strings.TrimSpace(Env("CHARTER_RUN_SOURCES_MAX_BYTES"))
	if v == "" {
		return 4 << 20, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 64<<20 {
		return 0, fmt.Errorf("CHARTER_RUN_SOURCES_MAX_BYTES must be a number of bytes from 0 to %d, got %q", 64<<20, v)
	}
	return n, nil
}

// BodyRetentionDays reads CHARTER_JOURNAL_BODY_RETENTION_DAYS: how many days the bodies of steps of
// every run are kept. Unset means 30; 0 keeps them forever.
func BodyRetentionDays() (int, error) {
	v := strings.TrimSpace(Env("CHARTER_JOURNAL_BODY_RETENTION_DAYS"))
	if v == "" {
		return 30, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 3650 {
		return 0, fmt.Errorf("CHARTER_JOURNAL_BODY_RETENTION_DAYS must be a number of days from 0 (keep forever) to 3650, got %q", v)
	}
	return n, nil
}

// Platform reads CHARTER_PLATFORM: names of API tokens, separated by commas, that act as the platform:
// they see and change everything and give people the platform role. A person's name here gives
// nothing: people get the role in the core (agentctl accounts platform) or from CHARTER_PLATFORM_GROUP.
func Platform() map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Split(Env("CHARTER_PLATFORM"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	return out
}

// PrivateAddresses reads CHARTER_PRIVATE_ADDRESSES: who may let the core go to an address of a private network for a system
// added in the interface. Empty – whoever runs the installation, and an administrator of its only organization; operator –
// only the first; off – nobody, and what was let before is closed.
func PrivateAddresses() (string, error) {
	switch v := strings.TrimSpace(Env("CHARTER_PRIVATE_ADDRESSES")); v {
	case "", "operator", "off":
		return v, nil
	default:
		return "", fmt.Errorf("CHARTER_PRIVATE_ADDRESSES is operator or off, or left out, got %q", v)
	}
}

// Builder reads CHARTER_BUILDER, "<agent>/<connection>": the agent that writes agents and the
// connection people talk to it through. Empty means the installation has none.
func Builder() (agent, connection string, err error) {
	v := strings.TrimSpace(Env("CHARTER_BUILDER"))
	if v == "" {
		return "", "", nil
	}
	agent, connection, ok := strings.Cut(v, "/")
	if !ok || agent == "" || connection == "" || strings.ContainsAny(connection, "/ ") || strings.Contains(agent, " ") {
		return "", "", fmt.Errorf("CHARTER_BUILDER is <agent>/<connection>, got %q", v)
	}
	return agent, connection, nil
}

// Removed stops the start on a variable the core no longer reads: a setting that once gave rights
// must not be silently ignored.
func Removed() error {
	if Env("CHARTER_PUBLISHERS") != "" {
		return fmt.Errorf("CHARTER_PUBLISHERS is removed: an agent is published by its owner; see the upgrade notes")
	}
	return nil
}

// RegistryAppliers reads CHARTER_REGISTRY_APPLIERS: names of API tokens (CI of the installation
// repository) that apply the integrations file and nothing else.
func RegistryAppliers() (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range strings.Split(Env("CHARTER_REGISTRY_APPLIERS"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	return out, nil
}

// MMBots reads agent bot tokens from CHARTER_MM_BOTS: "account:token" pairs separated by commas or newlines.
func MMBots() (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.FieldsFunc(Env("CHARTER_MM_BOTS"), func(r rune) bool { return r == ',' || r == '\n' }) {
		acc, tok, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if !ok || acc == "" || tok == "" || strings.ContainsAny(tok, ": \t\r") {
			return nil, fmt.Errorf("CHARTER_MM_BOTS: each entry is account:token, entries separated by commas or newlines")
		}
		out[acc] = tok
	}
	return out, nil
}

// Drivers builds the driver set without the tools port: the core builds that over the registry of
// integrations. A driver whose settings are missing is left out with one warning: a model driver that
// fails every call with the missing settings, no channels, no journal store besides Postgres.
func Drivers(log *slog.Logger, mask func(string) string, workers int) (driver.Set, *clickhouse.Journal, error) {
	var set driver.Set
	var journal *clickhouse.Journal

	model, err := modelDriver(mask, workers)
	if err != nil {
		return set, nil, err
	}
	set.Model = model
	if e, off := driver.NotConfigured("model", model); off {
		log.Warn("model driver is off: runs fail until the model is configured", "missing", e.Missing)
	}

	if url, token := Env("CHARTER_MM_URL"), Env("CHARTER_MM_TOKEN"); url != "" && token != "" {
		secret := Env("CHARTER_APPROVAL_SECRET")
		if secret == "" {
			return set, nil, fmt.Errorf("CHARTER_APPROVAL_SECRET is required with the Mattermost driver")
		}
		bots, err := MMBots()
		if err != nil {
			return set, nil, err
		}
		system := Env("CHARTER_MM_SYSTEM")
		if system == "" {
			system = mattermost.DefaultSystem
		}
		set.Channels = map[string]driver.Channel{system: mattermost.New(mattermost.Config{
			URL: url, Token: token, CallbackURL: Env("CHARTER_PUBLIC_URL"), System: system,
			Secret: []byte(secret),
			Bots:   bots, Refusal: Env("CHARTER_MM_REFUSAL"), Log: log,
			ApproveLabel: Env("CHARTER_MM_APPROVE_LABEL"), RejectLabel: Env("CHARTER_MM_REJECT_LABEL"),
			ApprovalNote: Env("CHARTER_MM_APPROVAL_NOTE"),
			ApprovedText: Env("CHARTER_MM_APPROVED_TEXT"), RejectedText: Env("CHARTER_MM_REJECTED_TEXT"),
			ClosedText: Env("CHARTER_MM_CLOSED_TEXT"), ChangedText: Env("CHARTER_MM_CHANGED_TEXT"),
			SameApproverText: Env("CHARTER_MM_SAME_APPROVER_TEXT"), SuspendedText: Env("CHARTER_MM_SUSPENDED_TEXT"),
			NotYoursText: Env("CHARTER_MM_NOT_YOURS_TEXT")})}
		set.DefaultChannels = map[string]string{system: Env("CHARTER_MM_DEFAULT_CHANNEL")}
	} else {
		log.Warn("channel driver is off: CHARTER_MM_URL or CHARTER_MM_TOKEN is not set, answers to a chat fail")
		set.Channels = map[string]driver.Channel{}
	}
	set.Formats = map[string]driver.Format{}
	for _, f := range []driver.Format{alertmanager.Format{}} {
		set.Formats[f.Name()] = f
	}

	if url := Env("CHARTER_CH_URL"); url != "" {
		db := Env("CHARTER_CH_DATABASE")
		if db == "" {
			db = "default"
		}
		journal = clickhouse.New(clickhouse.Config{URL: url, User: Env("CHARTER_CH_USER"), Password: Env("CHARTER_CH_PASSWORD"), Database: db})
		set.Journal = journal
	} else {
		log.Warn("journal store is Postgres only: CHARTER_CH_URL is not set, run records are not shipped to ClickHouse")
	}
	return set, journal, nil
}

// model settings of the two families: a provider called directly, or a Bifrost gateway.
var (
	directModel  = []string{"CHARTER_MODEL_URL", "CHARTER_MODEL_KEY"}
	gatewayModel = []string{"CHARTER_BIFROST_URL", "CHARTER_BIFROST_KEY"}
)

// modelDriver builds the model driver from one family of settings. Settings of both families stop the
// start; without a URL or key the driver fails every step and names what is missing.
func modelDriver(mask func(string) string, workers int) (driver.ModelStep, error) {
	set := func(names []string) (vals []string, has bool, missing []string) {
		for _, n := range names {
			v := Env(n)
			vals = append(vals, v)
			if v == "" {
				missing = append(missing, n)
			} else {
				has = true
			}
		}
		return vals, has, missing
	}
	direct, anyDirect, missDirect := set(directModel)
	gateway, anyGateway, missGateway := set(gatewayModel)
	vals, missing, isDirect := direct, missDirect, true
	switch {
	case anyDirect && anyGateway:
		return nil, fmt.Errorf("set one family of model settings: CHARTER_MODEL_URL and CHARTER_MODEL_KEY, or CHARTER_BIFROST_URL and CHARTER_BIFROST_KEY")
	case anyGateway:
		vals, missing, isDirect = gateway, missGateway, false
	case !anyDirect:
		missing = directModel
	}
	if len(missing) > 0 {
		return driver.NotConfiguredModel{Missing: missing}, nil
	}

	// the step limit bounds every model call through the step's context; a bad value stops the start here
	if _, err := StepTimeout(); err != nil {
		return nil, err
	}
	idle, err := ModelIdleTimeout()
	if err != nil {
		return nil, err
	}
	def := strings.TrimSpace(Env("CHARTER_MODEL"))
	var classes map[string]string
	if c := Env("CHARTER_MODEL_CLASSES"); c != "" || def == "" {
		if err := json.Unmarshal([]byte(c), &classes); err != nil {
			return nil, fmt.Errorf("CHARTER_MODEL_CLASSES must be a JSON map of class to model (or set CHARTER_MODEL for every class): %w", err)
		}
	}
	var params map[string]map[string]any
	if p := Env("CHARTER_MODEL_PARAMS"); p != "" {
		if err := json.Unmarshal([]byte(p), &params); err != nil {
			return nil, fmt.Errorf("CHARTER_MODEL_PARAMS: %w", err)
		}
	}
	var prices map[string]bifrost.Price
	if p := Env("CHARTER_MODEL_PRICES"); p != "" {
		if err := json.Unmarshal([]byte(p), &prices); err != nil {
			return nil, fmt.Errorf("CHARTER_MODEL_PRICES must map provider[/model] or model to {input, cached_input, output} USD per 1M tokens: %w", err)
		}
	}
	return bifrost.New(bifrost.Config{URL: vals[0], Key: vals[1], Direct: isDirect, Classes: classes, Default: def,
		Params: params, Prices: prices, Mask: mask, IdleTimeout: idle, Parallel: workers}), nil
}

// leastWindow is the smallest context window CHARTER_MODEL_WINDOWS takes: a smaller number is a mistake, thousands left out.
const leastWindow = 4000

// ModelWindows reads CHARTER_MODEL_WINDOWS: the context window of the model of each class, in tokens; "*" is for the classes it
// does not name.
func ModelWindows() (map[string]int, error) {
	v := strings.TrimSpace(Env("CHARTER_MODEL_WINDOWS"))
	if v == "" {
		return nil, nil
	}
	var m map[string]int
	if err := json.Unmarshal([]byte(v), &m); err != nil {
		return nil, fmt.Errorf("CHARTER_MODEL_WINDOWS must be a JSON map of class to tokens: %w", err)
	}
	for c, n := range m {
		if n < leastWindow {
			return nil, fmt.Errorf("CHARTER_MODEL_WINDOWS: the window of %q is %d tokens, at least %d expected", c, n, leastWindow)
		}
	}
	return m, nil
}

// ModelClasses lists the model classes the installation maps (CHARTER_MODEL_CLASSES) and whether a
// default model serves every other class (CHARTER_MODEL). Only names: never the models behind them.
func ModelClasses() (classes []string, any bool) {
	var m map[string]string
	_ = json.Unmarshal([]byte(Env("CHARTER_MODEL_CLASSES")), &m)
	for c := range m {
		classes = append(classes, c)
	}
	sort.Strings(classes)
	return classes, strings.TrimSpace(Env("CHARTER_MODEL")) != ""
}
