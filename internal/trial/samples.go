package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/accesses"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/run"
)

// Bounds of a sample: the first elements of a list, a few kilobytes of text.
const (
	sampleItems = 3
	sampleBytes = 2 << 10
)

// Samples calls the canaries with sample: true of each integration of the files, and of each system they describe and
// read, on the access of the owner of the publication:
// the people who confirm a publication see what the agent will read, built from the operations, who will
// see it, and the first elements of the owner's own data, masked. A canary that does not answer ok refuses
// the publication (trial_failed); so does an integration without a working access (access_missing).
func (r *Runner) Samples(ctx context.Context, files []run.PublishFile, pub run.Publication) ([]run.PublishIntegration, error) {
	owner := pub.Owner
	l, err := r.load(ctx, files)
	if err != nil {
		return nil, &run.PublishError{Code: "invalid", Msg: err.Error()}
	}
	ins := l.Package.Agent.Spec.Integrations
	if len(ins) == 0 && len(readBy(l.Package)) == 0 {
		return nil, nil
	}
	agent := l.Package.Agent.Metadata.Name
	fns := publish.Functions(l.Stored)
	var st pkg.Stored
	_ = json.Unmarshal(l.Stored, &st)
	visible := []string{}
	for name := range st.Connections {
		visible = append(visible, name)
	}
	sort.Strings(visible)
	ctx, cancel := r.bounded(ctx)
	defer cancel()
	left := r.Calls
	if left <= 0 {
		left = DefaultCalls
	}
	out, failed, err := r.systemSamples(ctx, l.Package, pub, visible)
	if err != nil {
		return nil, err
	}
	for _, in := range ins {
		snap := r.Live()
		acc := snap.IntegrationAccessOf(access.AgentOf(ctx, agent), in.Name)
		auth, _ := json.Marshal(in.Auth)
		switch {
		case r.Scripts == nil || snap.GeneratedPool() == nil:
			failed = append(failed, in.Name+": no pool of runners for code a model wrote runs the samples (generated_off)")
			continue
		case acc == nil || owner == uuid.Nil || acc.Owner != owner.String() || !integration.SameAuth(acc.Auth, auth) || acc.State != "ok":
			return nil, &run.PublishError{Code: "access_missing", Msg: "no samples of " + in.Name + " can be shown: the owner enters the access first"}
		case acc.OpsDigest != pkg.OpsDigest(in):
			return nil, &run.PublishError{Code: "needs_consent", Msg: "the owner agrees to what the version reads in " + in.Name + " first"}
		}
		pi := run.PublishIntegration{Name: in.Name, Title: in.Title, Origin: acc.Origin, Domain: accesses.Domain(hostOf(acc.Origin)),
			Rights: []run.PublishRight{}, VisibleTo: visible, Samples: []run.PublishSample{}}
		for _, rt := range accesses.Rights(in, acc.Origin) {
			pi.Rights = append(pi.Rights, run.PublishRight{Host: rt.Host, Path: rt.Path, Text: rt.Text, Label: rt.Label})
		}
		for _, c := range in.Canaries {
			if c.Expect != "" {
				if b := fileOf(l.Files, c.Expect); json.Valid(b) {
					if pi.Expect == nil {
						pi.Expect = map[string]json.RawMessage{}
					}
					pi.Expect[c.Function] = b
				}
			}
			if !c.Sample {
				continue
			}
			i := slices.IndexFunc(fns, func(f driver.ScriptFunction) bool { return f.Name == c.Function && f.Integration == in.Name })
			if i < 0 || left <= 0 {
				failed = append(failed, fmt.Sprintf("%s: %s: no call left for the sample", in.Name, c.Function))
				continue
			}
			left--
			args := c.Args
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			res, err := r.Scripts.Trial(ctx, owner, agent, fns[i], args)
			if err != nil {
				return nil, err
			}
			got, shape := outcome(res, statuses(res.Events, in.Name))
			if got != "ok" {
				failed = append(failed, fmt.Sprintf("%s: %s: %s", in.Name, c.Function, got))
				continue
			}
			data, cut := r.sample(res.Output)
			pi.Samples = append(pi.Samples, run.PublishSample{Function: c.Function, Data: data, Cut: cut, Shape: shape})
		}
		out = append(out, pi)
	}
	if len(failed) > 0 {
		return nil, &run.PublishError{Code: "trial_failed", Msg: "the samples of the integrations did not come", Problems: failed}
	}
	return out, nil
}

// sample is an answer as people see it: the first elements of its lists, masked, within sampleBytes.
func (r *Runner) sample(raw json.RawMessage) (string, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return "", true
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // people read it: an ampersand is an ampersand
	enc.SetIndent("", "  ")
	_ = enc.Encode(first(v))
	s := strings.TrimSpace(out.String())
	if r.Mask != nil {
		s = r.Mask(s)
	}
	if len(s) <= sampleBytes {
		return s, false
	}
	s = s[:sampleBytes]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s, true
}

// first keeps the first elements of a list, and of the lists among the fields of an object.
func first(v any) any {
	switch x := v.(type) {
	case []any:
		return x[:min(len(x), sampleItems)]
	case map[string]any:
		out := map[string]any{}
		for k, el := range x {
			if l, ok := el.([]any); ok {
				el = l[:min(len(l), sampleItems)]
			}
			out[k] = el
		}
		return out
	}
	return v
}

// fileOf is the content of a file of the package, nil when it has none.
func fileOf(files []pkg.SourceFile, path string) []byte {
	for _, f := range files {
		if f.Path == path {
			return f.Content
		}
	}
	return nil
}

// hostOf is the host of an address.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
