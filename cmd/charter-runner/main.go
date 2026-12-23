//go:build linux

// charter-runner runs the scripts of agent packages for a Charter core. It connects to the core with
// the token of its pool, takes one call at a time and runs the script in a sandbox: one unprivileged
// user, no capabilities, a seccomp filter that leaves the script only unix sockets.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/charterhq/charter/internal/runner"
)

// version is set at build time.
var version = "dev"

func main() {
	// the launch stage becomes the script at once; it keeps its /proc to set its own OOM score
	if len(os.Args) > 1 && os.Args[1] == runner.LaunchArg {
		err := runner.Launch(os.Args[2:])
		fmt.Fprintln(os.Stderr, "charter-runner:", err)
		os.Exit(126)
	}
	// first thing of the runner: a script runs as the same user, it must not read the memory,
	// environment or files of the runner through /proc/1
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, "charter-runner: prctl:", err)
		os.Exit(1)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "charter-runner:", err)
		os.Exit(1)
	}
}

func run() error {
	url, token := os.Getenv("CHARTER_RUNNER_URL"), os.Getenv("CHARTER_RUNNER_TOKEN")
	_ = os.Unsetenv("CHARTER_RUNNER_URL")
	_ = os.Unsetenv("CHARTER_RUNNER_TOKEN")
	if url == "" || token == "" {
		return fmt.Errorf("CHARTER_RUNNER_URL and CHARTER_RUNNER_TOKEN are required")
	}
	runtimes, err := parseRuntimes(os.Getenv("CHARTER_RUNNER_RUNTIMES"))
	if err != nil {
		return err
	}
	cfg := runner.Config{Runtimes: runtimes}
	if err := runner.CheckWritable("/work", "/dev/shm", "/dev/mqueue"); err != nil {
		return err
	}
	probe, ok := os.LookupEnv("CHARTER_RUNNER_EGRESS_PROBE")
	if !ok {
		probe = "1.1.1.1:443"
	}
	egress := runner.ProbeEgress(probe)
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	log.Info("runner: starting", "version", version, "runtimes", os.Getenv("CHARTER_RUNNER_RUNTIMES"), "egress", egress)
	if err := cfg.Clean(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	context.AfterFunc(ctx, stop) // the call it does is finished; a second signal ends the runner at once
	c := &runner.Client{URL: url, Token: token, Insecure: os.Getenv("CHARTER_RUNNER_INSECURE") == "1",
		CAFile: os.Getenv("CHARTER_RUNNER_CA"), Version: version, Egress: egress, Config: cfg, Log: log}
	if err := c.Serve(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// parseRuntimes reads "name=/path/to/interpreter" pairs separated by commas.
func parseRuntimes(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		name, p, ok := strings.Cut(pair, "=")
		if !ok || name == "" || !strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("CHARTER_RUNNER_RUNTIMES: each entry is name=/absolute/path, got %q", pair)
		}
		out[name] = p
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("CHARTER_RUNNER_RUNTIMES names no runtime")
	}
	return out, nil
}
