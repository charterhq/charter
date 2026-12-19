package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/config"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/secret"
)

// integrationsCmd is agentd integrations apply: the job of a rollout applies the integrations file
// straight into the database, with the rights of the platform, before the replicas start.
func integrationsCmd(ctx context.Context, log *slog.Logger, masker *secret.Set, pool *pgxpool.Pool, args []string) error {
	return integrationsApply(ctx, log, masker, pool, args, os.Stdout, os.Stderr)
}

func integrationsApply(ctx context.Context, log *slog.Logger, masker *secret.Set, pool *pgxpool.Pool, args []string, out, errw io.Writer) error {
	usage := errors.New("usage: agentd integrations apply <file> [--dry-run] [--prune] [--takeover] [--unbind] [--revision r] [--expect r] [--only-if-empty]")
	if len(args) < 2 || args[0] != "apply" {
		return usage
	}
	fs := flag.NewFlagSet("integrations apply", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opt integration.Options
	fs.BoolVar(&opt.DryRun, "dry-run", false, "")
	fs.BoolVar(&opt.Prune, "prune", false, "")
	fs.BoolVar(&opt.Takeover, "takeover", false, "")
	fs.BoolVar(&opt.Unbind, "unbind", false, "")
	fs.BoolVar(&opt.OnlyIfEmpty, "only-if-empty", false, "")
	fs.StringVar(&opt.Revision, "revision", "", "")
	fs.StringVar(&opt.Expect, "expect", "", "")
	file := args[1]
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() > 0 {
		return usage
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if !opt.DryRun && opt.Expect == "" && !opt.OnlyIfEmpty {
		_, _ = fmt.Fprintln(errw, "warning: no --expect: a stale file rolls the registry back (pass --expect from a dry run of the same commit, or --only-if-empty)")
	}
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	store, _, err := secretStore(pool, masker, log)
	if err != nil {
		return err
	}
	step, err := config.StepTimeout()
	if err != nil {
		return err
	}
	res, err := integration.Apply(ctx, pool, body, integration.Caller{Name: "agentd", Platform: true}, opt, integrationEnv(store, masker, log, step))
	var ie *integration.Error
	if errors.As(err, &ie) {
		integration.PrintError(errw, ie)
		return fmt.Errorf("integrations file refused: %s", ie.Code)
	}
	if err != nil {
		return err
	}
	integration.PrintResult(out, res, opt.DryRun)
	return nil
}
