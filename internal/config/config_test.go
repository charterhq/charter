package config

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/drivers/bifrost"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

func TestTokens(t *testing.T) {
	for _, tc := range []struct {
		env, err string
		want     map[string]string
	}{
		{env: "kestra:aaaaaaaaaaaaaaaa,me:bbbbbbbbbbbbbbbb", want: map[string]string{"aaaaaaaaaaaaaaaa": "kestra", "bbbbbbbbbbbbbbbb": "me"}},
		{env: "kestra:aaaaaaaaaaaaaaaa\nme:bbbbbbbbbbbbbbbb\n", want: map[string]string{"aaaaaaaaaaaaaaaa": "kestra", "bbbbbbbbbbbbbbbb": "me"}},
		{env: "kestra:aaaaaaaaaaaaaaaame:bbbbbbbbbbbbbbbb", err: "colon"},
		{env: "kestra:aaaaaaaaaaaaaaaa me:bbbbbbbbbbbbbbbb", err: "colon"},
		{env: "kestra:short", err: "16 characters"},
		{env: "a:aaaaaaaaaaaaaaaa,b:aaaaaaaaaaaaaaaa", err: "twice"},
	} {
		t.Setenv("CHARTER_API_TOKENS", tc.env)
		got, err := Tokens()
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: err %v, want %q", tc.env, err, tc.err)
			}
			continue
		}
		if err != nil || len(got) != len(tc.want) {
			t.Fatalf("%q: %v %v", tc.env, got, err)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%q: %s -> %q, want %q", tc.env, k, got[k], v)
			}
		}
	}
}

// clearDrivers unsets every driver variable so a test sees only its own.
func clearDrivers(t *testing.T) {
	t.Helper()
	for _, n := range []string{"CHARTER_MODEL_URL", "CHARTER_MODEL_KEY", "CHARTER_BIFROST_URL", "CHARTER_BIFROST_KEY",
		"CHARTER_MODEL", "CHARTER_MODEL_CLASSES", "CHARTER_MODEL_PARAMS", "CHARTER_MODEL_PRICES",
		"CHARTER_MM_URL", "CHARTER_MM_TOKEN", "CHARTER_CH_URL", "CHARTER_STEP_TIMEOUT", "CHARTER_MODEL_IDLE_TIMEOUT"} {
		t.Setenv(n, "")
		t.Setenv(n+"_FILE", "")
	}
}

// logLines collects what the drivers log.
type logLines struct{ warn []string }

func (l *logLines) Enabled(context.Context, slog.Level) bool { return true }
func (l *logLines) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		l.warn = append(l.warn, r.Message)
	}
	return nil
}
func (l *logLines) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logLines) WithGroup(string) slog.Handler      { return l }

func TestModelFamilies(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte("k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		env  map[string]string
		err  string
		off  []string
	}{
		{name: "direct", env: map[string]string{"CHARTER_MODEL_URL": "http://p/v1", "CHARTER_MODEL_KEY": "k", "CHARTER_MODEL": "m"}},
		{name: "gateway", env: map[string]string{"CHARTER_BIFROST_URL": "http://g", "CHARTER_BIFROST_KEY": "k",
			"CHARTER_MODEL_CLASSES": `{"fast":"a"}`}},
		{name: "mixed", err: "one family", env: map[string]string{"CHARTER_MODEL_URL": "http://p/v1", "CHARTER_BIFROST_KEY": "k"}},
		{name: "mixed through a file", err: "one family", env: map[string]string{"CHARTER_MODEL_KEY_FILE": file, "CHARTER_BIFROST_URL": "http://g"}},
		{name: "nothing", off: []string{"CHARTER_MODEL_URL", "CHARTER_MODEL_KEY"}},
		{name: "no key", off: []string{"CHARTER_MODEL_KEY"}, env: map[string]string{"CHARTER_MODEL_URL": "http://p/v1"}},
		{name: "no model", err: "CHARTER_MODEL_CLASSES", env: map[string]string{"CHARTER_MODEL_URL": "http://p/v1", "CHARTER_MODEL_KEY": "k"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			clearDrivers(t)
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			set, _, err := Drivers(slog.New(&logLines{}), nil, 20)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			nc, off := driver.NotConfigured("model", set.Model)
			if off != (c.off != nil) || off && strings.Join(nc.Missing, ",") != strings.Join(c.off, ",") {
				t.Fatalf("model %T %v, want missing %v", set.Model, nc, c.off)
			}
		})
	}
}

// CHARTER_MODEL serves every class without CHARTER_MODEL_CLASSES, and the classes it does not name with it.
func TestDefaultModel(t *testing.T) {
	for _, c := range []struct {
		classes string
		want    map[string]string
	}{
		{"", map[string]string{"fast": "m", "balanced": "m"}},
		{`{"fast":"small"}`, map[string]string{"fast": "small", "balanced": "m"}},
	} {
		var got string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			got = body.Model
			_, _ = w.Write([]byte(`{"model":"x","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],"usage":{}}`))
		}))
		clearDrivers(t)
		t.Setenv("CHARTER_MODEL_URL", srv.URL)
		t.Setenv("CHARTER_MODEL_KEY", "k")
		t.Setenv("CHARTER_MODEL", "m")
		t.Setenv("CHARTER_MODEL_CLASSES", c.classes)
		set, _, err := Drivers(slog.New(&logLines{}), nil, 20)
		if err != nil {
			t.Fatal(err)
		}
		for class, want := range c.want {
			if _, err := set.Model.Run(tenant.Background(), driver.StepRequest{ModelClass: class, Input: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("classes %q: class %s went to %q, want %q", c.classes, class, got, want)
			}
		}
		srv.Close()
	}
}

// An installation of old settings (gateway, classes, ClickHouse) gets the same drivers as before.
func TestOldSettings(t *testing.T) {
	clearDrivers(t)
	t.Setenv("CHARTER_BIFROST_URL", "http://g")
	t.Setenv("CHARTER_BIFROST_KEY", "k")
	t.Setenv("CHARTER_MODEL_CLASSES", `{"fast":"a","balanced":"b"}`)
	t.Setenv("CHARTER_CH_URL", "http://ch:8123")
	set, journal, err := Drivers(slog.New(&logLines{}), nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := set.Model.(*bifrost.Model); !ok {
		t.Fatalf("model %T", set.Model)
	}
	if journal == nil || set.Journal == nil {
		t.Fatal("no journal")
	}
}

// Without ClickHouse and a chat the core starts with one warning per driver that is off, and none of the
// drivers is a stub that answers with success. The tools port is not a driver of the set: the core
// builds it over the registry of integrations.
func TestDriversOff(t *testing.T) {
	clearDrivers(t)
	logs := &logLines{}
	set, journal, err := Drivers(slog.New(logs), nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.warn) != 3 {
		t.Fatalf("warnings %q, want one per driver: model, channels, journal", logs.warn)
	}
	if set.Tools != nil {
		t.Fatalf("the driver set builds a tools port: %T", set.Tools)
	}
	if len(set.Channels) != 0 || set.Journal != nil || journal != nil {
		t.Fatalf("channels %v, journal %v", set.Channels, set.Journal)
	}
	if _, off := driver.NotConfigured("tools", set.Tools); !off {
		t.Fatalf("tools %T", set.Tools)
	}
	if _, off := driver.NotConfigured("model", set.Model); !off {
		t.Fatalf("model %T", set.Model)
	}
	for _, d := range []any{set.Model, set.Tools} {
		if strings.Contains(fmt.Sprintf("%T", d), "stub.") {
			t.Fatalf("stub driver %T", d)
		}
	}
	st := driver.StatusOf(set)
	if st.Model.Configured || st.Tools.Configured || st.Channels.Configured || st.Journal.Store != "postgres" {
		t.Fatalf("status %+v", st)
	}
}

func TestRetentionDays(t *testing.T) {
	for _, c := range []struct {
		env  string
		want int
		err  bool
	}{{"", 0, false}, {"0", 0, false}, {"90", 90, false}, {"3650", 3650, false}, {"x", 0, true}, {"-1", 0, true}, {"3651", 0, true}} {
		t.Setenv("CHARTER_JOURNAL_RETENTION_DAYS", c.env)
		got, err := RetentionDays()
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %d %v", c.env, got, err)
		}
	}
}

func TestBodyRetentionDays(t *testing.T) {
	for _, c := range []struct {
		env  string
		want int
		err  bool
	}{{"", 30, false}, {"0", 0, false}, {"7", 7, false}, {"3650", 3650, false}, {"x", 0, true}, {"-1", 0, true}, {"3651", 0, true}} {
		t.Setenv("CHARTER_JOURNAL_BODY_RETENTION_DAYS", c.env)
		got, err := BodyRetentionDays()
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %d %v", c.env, got, err)
		}
	}
}

func TestRegistryAppliers(t *testing.T) {
	t.Setenv("CHARTER_REGISTRY_APPLIERS", " ci-installation ,")
	got, err := RegistryAppliers()
	if err != nil || len(got) != 1 || !got["ci-installation"] {
		t.Fatalf("%v %v", got, err)
	}
}

// CHARTER_PUBLISHERS once gave rights: a core that ignored it would leave CI without the rights it
// expects, silently.
func TestRemoved(t *testing.T) {
	t.Setenv("CHARTER_PUBLISHERS", "")
	if err := Removed(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHARTER_PUBLISHERS", "ci-packages")
	if err := Removed(); err == nil || !strings.Contains(err.Error(), "CHARTER_PUBLISHERS is removed") {
		t.Fatalf("CHARTER_PUBLISHERS set: %v", err)
	}
}

func TestBuilder(t *testing.T) {
	for _, c := range []struct{ env, agent, connection, err string }{
		{"", "", "", ""},
		{" builder/platform ", "builder", "platform", ""},
		{"builder", "", "", "<agent>/<connection>"},
		{"/platform", "", "", "<agent>/<connection>"},
		{"builder/", "", "", "<agent>/<connection>"},
		{"a/b/c", "", "", "<agent>/<connection>"},
	} {
		t.Setenv("CHARTER_BUILDER", c.env)
		agent, conn, err := Builder()
		if agent != c.agent || conn != c.connection || (err != nil) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: %q %q %v", c.env, agent, conn, err)
		}
	}
}

func TestStepTimeout(t *testing.T) {
	for _, c := range []struct {
		env  string
		want time.Duration
		err  bool
	}{{"", 10 * time.Minute, false}, {"30m", 30 * time.Minute, false}, {"1m", time.Minute, false}, {"2h", 2 * time.Hour, false},
		{"5s", 0, true}, {"3h", 0, true}, {"x", 0, true}} {
		t.Setenv("CHARTER_STEP_TIMEOUT", c.env)
		got, err := StepTimeout()
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %s %v", c.env, got, err)
		}
	}
}

func TestWorkers(t *testing.T) {
	for _, c := range []struct {
		env  string
		want int
		err  bool
	}{{"", 20, false}, {"1", 1, false}, {" 100 ", 100, false}, {"500", 500, false},
		{"0", 0, true}, {"-1", 0, true}, {"501", 0, true}, {"x", 0, true}} {
		t.Setenv("CHARTER_WORKERS", c.env)
		got, err := Workers(20, 500)
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %d %v", c.env, got, err)
		}
		if err != nil && !strings.Contains(err.Error(), "CHARTER_WORKERS must be a number from 1 to 500") {
			t.Errorf("%q does not say what is allowed: %v", c.env, err)
		}
	}
}

// The idle limit of the installation reaches the model driver; a bad idle or step limit stops the start.
func TestModelIdleTimeout(t *testing.T) {
	for _, c := range []struct {
		env  string
		want time.Duration
		err  bool
	}{{"", 120 * time.Second, false}, {"10s", 10 * time.Second, false}, {"30m", 30 * time.Minute, false},
		{"5s", 0, true}, {"31m", 0, true}, {"x", 0, true}} {
		t.Setenv("CHARTER_MODEL_IDLE_TIMEOUT", c.env)
		got, err := ModelIdleTimeout()
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %s %v", c.env, got, err)
		}
	}

	clearDrivers(t)
	t.Setenv("CHARTER_MODEL_URL", "http://p/v1")
	t.Setenv("CHARTER_MODEL_KEY", "k")
	t.Setenv("CHARTER_MODEL", "m")
	t.Setenv("CHARTER_MODEL_IDLE_TIMEOUT", "90s")
	m, err := modelDriver(nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := m.(*bifrost.Model)
	if !ok || b.IdleTimeout() != 90*time.Second {
		t.Fatalf("model driver %T, want a 90s idle limit", m)
	}
	t.Setenv("CHARTER_MODEL_IDLE_TIMEOUT", "5s")
	if _, err := modelDriver(nil, 20); err == nil || !strings.Contains(err.Error(), "CHARTER_MODEL_IDLE_TIMEOUT") {
		t.Fatalf("a bad idle limit must stop the start: %v", err)
	}
	t.Setenv("CHARTER_MODEL_IDLE_TIMEOUT", "")
	t.Setenv("CHARTER_STEP_TIMEOUT", "5s")
	if _, err := modelDriver(nil, 20); err == nil || !strings.Contains(err.Error(), "CHARTER_STEP_TIMEOUT") {
		t.Fatalf("a bad step timeout must stop the start: %v", err)
	}
}

func TestRunSourcesMaxBytes(t *testing.T) {
	for _, c := range []struct {
		env  string
		want int
		err  bool
	}{{"", 4 << 20, false}, {"0", 0, false}, {"1048576", 1 << 20, false}, {"-1", 0, true}, {"x", 0, true}, {"999999999", 0, true}} {
		t.Setenv("CHARTER_RUN_SOURCES_MAX_BYTES", c.env)
		got, err := RunSourcesMaxBytes()
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%q: %d %v", c.env, got, err)
		}
	}
}

func TestRunTokens(t *testing.T) {
	for v, want := range map[string]int{"": 0, "1000": 1000, " 250000 ": 250000, "999": -1, "many": -1} {
		t.Setenv("CHARTER_RUN_TOKENS_MAX", v)
		if n, err := RunTokens(); (err != nil) != (want < 0) || err == nil && n != want {
			t.Errorf("%q: %d %v", v, n, err)
		}
	}
}
