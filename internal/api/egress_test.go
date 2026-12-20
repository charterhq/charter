package api_test

import (
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/journal"
)

// localOnly is a transport that lets requests to this machine through and records any other host.
type localOnly struct {
	next  http.RoundTripper
	mu    sync.Mutex
	hosts []string
}

func (l *localOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if ip := net.ParseIP(host); host == "localhost" || ip != nil && ip.IsLoopback() {
		return l.next.RoundTrip(r)
	}
	l.mu.Lock()
	l.hosts = append(l.hosts, host)
	l.mu.Unlock()
	return nil, errors.New("egress: " + host)
}

// FR-052 of spec 021: the open build asks no server outside the installation – no license, no
// telemetry. The resolver of the open build is opened and the main routes are walked with a transport
// that refuses any host but this machine.
func TestOpenBuildDoesNotCallOut(t *testing.T) {
	lo := &localOnly{next: http.DefaultTransport}
	http.DefaultTransport = lo
	t.Cleanup(func() { http.DefaultTransport = lo.next })
	if _, name, err := entitlement.Open(entitlement.Env{Getenv: func(string) string { return "" }}); err != nil || name != "oss" {
		t.Fatalf("the open resolver: %q %v", name, err)
	}
	e, _ := setupObjects(t)
	e.s.Journal = journal.New(e.pool, journal.Options{})
	for _, path := range []string{"/v1/me", "/v1/agents", "/v1/runs", "/v1/waits", "/v1/journal/runs?period=24h",
		"/v1/journal/stats?period=24h", "/v1/search?q=x", "/v1/status"} {
		if code, out := call(t, e, "GET", path, "platform-token", nil); code >= 500 {
			t.Errorf("%s: %d %v", path, code, out)
		}
	}
	lo.mu.Lock()
	defer lo.mu.Unlock()
	if len(lo.hosts) > 0 {
		t.Fatalf("the open build called out: %v", lo.hosts)
	}
}
