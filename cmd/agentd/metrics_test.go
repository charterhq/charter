package main

import (
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/testdb"
)

// The numbers have an address of their own: the API does not tell them, and the address tells nothing else. A core
// that is told to stop says so there.
func TestMetricsListen(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a process")
	}
	pool := testdb.New(t)
	model, _ := slowModel(t, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := ln.Addr().String()
	_ = ln.Close()
	core := startCore(t, buildCore(t), append(coreEnv(pool, model), "CHARTER_METRICS_LISTEN="+at, "CHARTER_DRAIN_NOTICE=3s")...)
	get := func(url string) (int, string) {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url)
		if err != nil {
			return 0, ""
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	var text string
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(text, "charter_installation_cores{state=\"running\"} 1") && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		_, text = get("http://" + at + "/metrics")
	}
	for _, l := range []string{"charter_core_ready 1", "charter_steps_limit 20", "charter_database_up 1", "charter_database_connections_limit 26", "charter_installation_cores{state=\"running\"} 1"} {
		if !strings.Contains(text, "\n"+l+"\n") {
			t.Errorf("no line %q in\n%s\n%s", l, text, core.text())
		}
	}
	if !strings.Contains(text, "process_resident_memory_bytes") && !strings.Contains(text, "go_memstats") {
		t.Error("the memory of the process is not told")
	}
	if code, _ := get(core.url + "/metrics"); code == http.StatusOK {
		t.Error("the API tells the numbers")
	}
	if code, _ := get("http://" + at + "/v1/status"); code != http.StatusNotFound {
		t.Errorf("the address of the numbers answers %d to a path of the API", code)
	}
	_ = core.cmd.Process.Signal(syscall.SIGTERM)
	for deadline := time.Now().Add(3 * time.Second); !strings.Contains(text, "\ncharter_core_ready 0\n"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a core that stops says it takes work")
		}
		if _, next := get("http://" + at + "/metrics"); next != "" {
			text = next
		}
	}
}
