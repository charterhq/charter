// Package metrics is what a core tells a monitoring system about itself and the installation, in the format of
// Prometheus. No label names an agent, an organization or a run: the number of series does not grow with them, and
// nothing of a client leaves the core this way.
package metrics

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/charterhq/charter/internal/driver"
)

// Metrics are the numbers of one core. Every method of nil does nothing: an installation without
// CHARTER_METRICS_LISTEN counts nothing.
type Metrics struct {
	reg     *prometheus.Registry
	classes []string

	started, takeovers, shipErrors prometheus.Counter
	finished, calls, changes       *prometheus.CounterVec
	runTime, callTime              *prometheus.HistogramVec
	databaseUp                     prometheus.Gauge

	seen atomic.Pointer[installation]
}

// other is the label of a model class the installation does not name: a package may ask for any.
const other = "other"

// New are the metrics of a core of version that does up to workers steps at once; classes are the classes of
// models the installation names.
func New(version string, workers int, classes []string) *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry(), classes: classes}
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
		m.reg.MustRegister(c)
		return c
	}
	m.started = counter("charter_runs_started_total", "Runs this core began.")
	m.takeovers = counter("charter_takeovers_total", "Jobs this core took over from lost cores.")
	m.shipErrors = counter("charter_journal_ship_errors_total", "Failed attempts of this core to send the journal to its store.")
	m.finished = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "charter_runs_finished_total", Help: "Runs this core ended, by status."}, []string{"status"})
	m.changes = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "charter_run_changes_total",
		Help: "Changes the runs this core ended had to make, by what became of each: done, refused, unknown, rejected, declined, skipped, not_run."}, []string{"state"})
	m.calls = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "charter_model_calls_total",
		Help: "Calls of models in runs, by class and result: ok, rate_limited, timeout, rejected, cancelled, error."}, []string{"class", "result"})
	m.runTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "charter_run_duration_seconds",
		Help: "Time from the start of a run to its end without the wait for people, by status.", Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600}}, []string{"status"})
	m.callTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "charter_model_call_duration_seconds",
		Help: "Time of a call of a model, by class.", Buckets: []float64{1, 2, 5, 10, 20, 40, 80, 160, 320, 640}}, []string{"class"})
	m.databaseUp = prometheus.NewGauge(prometheus.GaugeOpts{Name: "charter_database_up", Help: "1 while this core reaches its database, asked every 15 seconds."})
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "charter_build_info", Help: "1, with the version of this core."}, []string{"version"})
	build.WithLabelValues(version).Set(1)
	limit := prometheus.NewGauge(prometheus.GaugeOpts{Name: "charter_steps_limit", Help: "Steps this core does at once at most (CHARTER_WORKERS)."})
	limit.Set(float64(workers))
	m.reg.MustRegister(m.finished, m.changes, m.calls, m.runTime, m.callTime, m.databaseUp, build, limit, shared{m},
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Gauge adds a number read at every scrape. It must not wait for the database.
func (m *Metrics) Gauge(name, help string, read func() float64) {
	if m != nil {
		m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, read))
	}
}

// Handler answers GET /metrics and nothing else.
func (m *Metrics) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{MaxRequestsInFlight: 4, Timeout: 10 * time.Second}))
	return mux
}

// RunStarted counts a run this core began.
func (m *Metrics) RunStarted() {
	if m != nil {
		m.started.Inc()
	}
}

// RunFinished counts a run that ended with status after took, the wait for people left out.
func (m *Metrics) RunFinished(status string, took time.Duration) {
	if m != nil {
		m.finished.WithLabelValues(status).Inc()
		m.runTime.WithLabelValues(status).Observe(max(took, 0).Seconds())
	}
}

// RunChanges counts n changes of a finished run that ended as state.
func (m *Metrics) RunChanges(state string, n int) {
	if m != nil {
		m.changes.WithLabelValues(state).Add(float64(n))
	}
}

// ModelCall counts a call of a model of class that ended with err after took.
func (m *Metrics) ModelCall(class string, err error, took time.Duration) {
	if m == nil {
		return
	}
	if !slices.Contains(m.classes, class) {
		class = other
	}
	m.calls.WithLabelValues(class, result(err)).Inc()
	m.callTime.WithLabelValues(class).Observe(max(took, 0).Seconds())
}

func result(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, driver.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, driver.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, driver.ErrRejected):
		return "rejected"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return "error"
}

// TakenOver counts n jobs taken over from lost cores.
func (m *Metrics) TakenOver(n int) {
	if m != nil {
		m.takeovers.Add(float64(n))
	}
}

// ShipFailed counts a failed attempt to send the journal to its store.
func (m *Metrics) ShipFailed() {
	if m != nil {
		m.shipErrors.Inc()
	}
}
