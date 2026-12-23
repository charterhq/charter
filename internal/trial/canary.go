package trial

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/schema"
)

// Defaults of the canaries of published integrations (spec 019, S3).
const (
	// DefaultCanaryFails is how many runs in a row fail before an integration is broken.
	DefaultCanaryFails = 3
	// DefaultCanaryEvery is how often the canaries of an integration run.
	DefaultCanaryEvery = 15 * time.Minute
)

// Problem is what a canary found, without values: the function, why, where in the answer.
type Problem struct {
	Canary string `json:"canary"`
	Reason string `json:"reason"`
	Path   string `json:"path,omitempty"`
}

// Baseline is what a canary compares an answer with: the shape people confirmed in the sample and the
// schema the package expects.
type Baseline struct {
	Shape  json.RawMessage `json:"shape,omitempty"`
	Expect json.RawMessage `json:"expect,omitempty"`
}

// inconclusive outcomes say nothing of the system: the installation ran nothing.
var inconclusive = []string{"no_runner", "busy", "generated_off", "scripts_off"}

// Canary runs the canaries of an integration of the published version of an agent on the access of its
// owner and writes the result: fails in a row, broken past Fails, an access refused on 401 and 403. A
// change of broken or of the access raises the generation, so every replica sees it.
func (r *Runner) Canary(ctx context.Context, agent, name string) error {
	var base map[string]Baseline
	var fails int
	var broken bool
	err := r.Pool.QueryRow(ctx, `SELECT baseline, fails, broken FROM integration_canaries WHERE agent = $1 AND integration = $2`,
		agent, name).Scan(&base, &fails, &broken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var version string
	var stored []byte
	err = r.Pool.QueryRow(ctx, `SELECT version, package FROM agent_versions WHERE agent = $1 AND applied_at IS NOT NULL
		ORDER BY applied_at DESC LIMIT 1`, agent).Scan(&version, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var st pkg.Stored
	_ = json.Unmarshal(stored, &st)
	i := slices.IndexFunc(st.Agent.Spec.Integrations, func(in pkg.Integration) bool { return in.Name == name })
	if i < 0 {
		// the version reads the system no more: nothing to watch
		_, err := r.Pool.Exec(ctx, `DELETE FROM integration_canaries WHERE agent = $1 AND integration = $2`, agent, name)
		return err
	}
	in := st.Agent.Spec.Integrations[i]
	problems, refused, unknown := r.canaries(ctx, agent, version, in, publish.Functions(stored), base)
	if ctx.Err() != nil {
		return ctx.Err() // cut halfway, it says nothing of the system: the canaries run at their next time
	}
	return r.record(ctx, agent, name, problems, refused, unknown, fails, broken)
}

// canaries calls the canaries of in: the problems, the reason of a refused key, whether the installation
// ran nothing (then the run says nothing of the system).
func (r *Runner) canaries(ctx context.Context, agent, version string, in pkg.Integration, fns []driver.ScriptFunction,
	base map[string]Baseline) (problems []Problem, refused string, unknown bool) {
	problems = []Problem{}
	if r.Scripts == nil {
		return problems, "", true
	}
	timeout := r.CanaryTimeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, c := range in.Canaries {
		i := slices.IndexFunc(fns, func(f driver.ScriptFunction) bool { return f.Name == c.Function && f.Integration == in.Name })
		if i < 0 {
			problems = append(problems, Problem{Canary: c.Function, Reason: "no_function"})
			continue
		}
		args := c.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		res, err := r.Scripts.Canary(ctx, agent, version, fns[i], args)
		if err != nil {
			return problems, refused, true
		}
		got := statuses(res.Events, in.Name)
		for _, s := range got {
			switch s {
			case 401:
				refused = "status_401"
			case 403:
				refused = "status_403"
			}
		}
		out, shape := outcome(res, got)
		switch {
		case slices.Contains(inconclusive, out):
			unknown = true
			continue
		case out != "ok":
			problems = append(problems, Problem{Canary: c.Function, Reason: out})
			continue
		}
		b := base[c.Function]
		if len(b.Shape) > 0 {
			for _, p := range CompareShape(b.Shape, shape) {
				p.Canary = c.Function
				problems = append(problems, p)
			}
		}
		if len(b.Expect) > 0 {
			for _, l := range schema.Check(b.Expect, res.Output) {
				loc, _, _ := strings.Cut(l, ": ")
				problems = append(problems, Problem{Canary: c.Function, Reason: "expect", Path: loc})
			}
		}
	}
	return problems, refused, unknown
}

// record writes a run of the canaries. A run the installation could not make moves only the next time.
func (r *Runner) record(ctx context.Context, agent, name string, problems []Problem, refused string, unknown bool, fails int, broken bool) error {
	every := r.CanaryEvery
	if every <= 0 {
		every = DefaultCanaryEvery
	}
	limit := r.CanaryFails
	if limit <= 0 {
		limit = DefaultCanaryFails
	}
	ok := len(problems) == 0 && refused == ""
	if unknown && ok {
		_, err := r.Pool.Exec(ctx, `UPDATE integration_canaries SET next_at = now() + $3 * interval '1 second' WHERE agent = $1 AND integration = $2`,
			agent, name, int64(every/time.Second))
		return err
	}
	if ok {
		fails = 0
	} else {
		fails++
	}
	nowBroken := fails >= limit
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	b, _ := json.Marshal(problems)
	if _, err := tx.Exec(ctx, `UPDATE integration_canaries SET ok = $3, problems = $4, fails = $5, broken = $6, checked_at = now(),
		next_at = now() + $7 * interval '1 second' WHERE agent = $1 AND integration = $2`, agent, name, ok, b, fails, nowBroken, int64(every/time.Second)); err != nil {
		return err
	}
	changed := nowBroken != broken
	if refused != "" {
		tag, err := tx.Exec(ctx, `UPDATE integration_accesses SET state = 'refused', check_reason = $3, checked_at = now()
			WHERE agent = $1 AND integration = $2 AND state = 'ok'`, agent, name, refused)
		if err != nil {
			return err
		}
		changed = changed || tag.RowsAffected() > 0
	}
	if changed {
		if _, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if r.Log != nil && (changed || !ok) {
		r.Log.Info("integration canary", "agent", agent, "integration", name, "ok", ok, "fails", fails, "broken", nowBroken,
			"refused", refused, "problems", len(problems))
	}
	return nil
}

// published is the last run of the canaries of the published version of agent for an integration.
func (r *Runner) published(ctx context.Context, agent, name string) (*Published, error) {
	if r.Pool == nil {
		return nil, nil
	}
	p := &Published{Problems: []Problem{}}
	var ok *bool
	var broken bool
	var checked *time.Time
	err := r.Pool.QueryRow(ctx, `SELECT version, ok, fails, broken, problems, checked_at FROM integration_canaries
		WHERE agent = $1 AND integration = $2`, agent, name).Scan(&p.Version, &ok, &p.Fails, &broken, &p.Problems, &checked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch {
	case broken:
		p.State = "broken"
	case ok == nil:
		p.State = "unchecked"
	case !*ok:
		p.State = "failing"
	default:
		p.State = "ok"
	}
	if checked != nil {
		p.CheckedAt = checked.UTC().Format(time.RFC3339)
	}
	return p, nil
}

// CompareShape says where an answer left the shape of the baseline: a key gone, a type changed. New keys,
// null on either side, a key that was null left out and an integer where a number was are no change.
func CompareShape(base, now json.RawMessage) []Problem {
	var b, n map[string]any
	if json.Unmarshal(base, &b) != nil || json.Unmarshal(now, &n) != nil {
		return nil
	}
	var out []Problem
	compare(b, n, "", &out)
	return out
}

func compare(b, n map[string]any, path string, out *[]Problem) {
	bt, _ := b["type"].(string)
	nt, _ := n["type"].(string)
	if bt == "" || nt == "" || bt == "null" || nt == "null" {
		return
	}
	if bt != nt && !(isNumber(bt) && isNumber(nt)) {
		*out = append(*out, Problem{Reason: "type", Path: pathOr(path)})
		return
	}
	switch bt {
	case "object":
		bp, _ := b["properties"].(map[string]any)
		np, _ := n["properties"].(map[string]any)
		more, _ := n["x-charter-more-keys"].(bool)
		keys := make([]string, 0, len(bp))
		for k := range bp {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			bs, _ := bp[k].(map[string]any)
			ns, there := np[k].(map[string]any)
			if !there {
				// a key that was null may be left out: many systems drop empty fields
				if t, _ := bs["type"].(string); !more && t != "null" {
					*out = append(*out, Problem{Reason: "missing", Path: path + "/" + k})
				}
				continue
			}
			compare(bs, ns, path+"/"+k, out)
		}
	case "array":
		bi, _ := b["items"].(map[string]any)
		ni, _ := n["items"].(map[string]any)
		if bi == nil || ni == nil || bi["anyOf"] != nil || ni["anyOf"] != nil {
			return
		}
		compare(bi, ni, path+"/[]", out)
	}
}

func isNumber(t string) bool { return t == "integer" || t == "number" }

func pathOr(p string) string {
	if p == "" {
		return "/"
	}
	return p
}
