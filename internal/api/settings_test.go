package api_test

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/entitlement"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/publish"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

const setBase = "/v1/agents/ticket-triage/settings"

// settingsEnv is a core with ticket-triage of the examples, an agent of jane.doe; john.roe is another
// person of the organization, cli-token an administrator.
type settingsEnv struct {
	env
	jane, john *browser
	owner      uuid.UUID
	snap       integration.Snapshot
}

// triageFiles are the files of the example, its connection as conn says and its scenario with extra in it.
func triageFiles(t *testing.T, version string, edit func(path, content string) string) []run.PublishFile {
	t.Helper()
	var out []run.PublishFile
	root := os.DirFS("../../examples/ticket-triage")
	for _, p := range []string{"agent.yml", "persona.md", "connections/support.yml", "scenarios/classify/checks.tmpl", "scenarios/classify/input.schema.json",
		"scenarios/classify/instructions.md", "scenarios/classify/output.schema.json", "scenarios/classify/response.md.tmpl", "scenarios/classify/scenario.yml",
		"scenarios/classify/eval/cases/refund.yml"} {
		f, err := root.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		b := new(strings.Builder)
		buf := make([]byte, 1<<16)
		for {
			n, err := f.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		_ = f.Close()
		c := b.String()
		if p == "agent.yml" {
			c = strings.Replace(c, "version: 1.0.0", "version: "+version+"   # the number", 1)
		}
		if edit != nil {
			c = edit(p, c)
		}
		out = append(out, run.PublishFile{Path: p, Content: c})
	}
	return out
}

// activeFiles is an edit of triageFiles: the package asks for the live mode.
func activeFiles(_, c string) string {
	return strings.Replace(c, "\n  status: shadow\n", "\n  status: active\n", 1)
}

func newSettings(t *testing.T) *settingsEnv {
	t.Helper()
	p := newIDP(t)
	e := &settingsEnv{env: withOIDC(t, setup(t, advise), p)}
	e.jane, e.john = login(t, e.env, p, "jane.doe", "/"), login(t, e.env, p, "john.roe", "/")
	if err := e.pool.QueryRow(tenant.Background(), `SELECT id FROM accounts WHERE username = 'jane.doe'`).Scan(&e.owner); err != nil {
		t.Fatal(err)
	}
	e.s.Settings = &publish.Publisher{Pool: e.pool, Registry: func() *integration.Snapshot { return integration.NewSnapshot(e.snap) }}
	return e
}

// apply publishes files as sha: by the platform (its connections are granted) or by the owner.
func (e *settingsEnv) apply(t *testing.T, files []run.PublishFile, sha string, platform bool) {
	t.Helper()
	fsys, err := publish.Files(files)
	if err != nil {
		t.Fatal(err)
	}
	l, problems, err := publish.FromFS(tenant.Background(), fsys, nil, nil, publish.FetchNone)
	if err != nil || problems != nil {
		t.Fatal(problems, err)
	}
	tx, err := e.pool.Begin(tenant.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(tenant.Background()) }()
	m := l.Package.Agent.Metadata
	if _, err := registry.ApplySourceTx(tenant.Background(), tx, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: e.owner}, m.Version, sha, l.Source, l.Stored,
		registry.Origin{Grant: platform, PublishedBy: "x", Files: l.Files}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(tenant.Background()); err != nil {
		t.Fatal(err)
	}
}

func (e *settingsEnv) state(t *testing.T) (version, mode string) {
	t.Helper()
	states, err := run.ConnectionStates(tenant.Background(), e.pool, "ticket-triage")
	if err != nil || len(states) != 1 {
		t.Fatal(states, err)
	}
	return states[0].Version, states[0].Effective
}

func (e *settingsEnv) latest(t *testing.T) string {
	t.Helper()
	c, err := run.CurrentOf(tenant.Background(), e.pool, "ticket-triage")
	if err != nil {
		t.Fatal(err)
	}
	return c.Version
}

func status(base, value string) map[string]any {
	return map[string]any{"base": base, "changes": []map[string]string{{"connection": "support", "field": "status", "value": value}}}
}

func channel(base, value string) map[string]any {
	return map[string]any{"base": base, "changes": []map[string]string{{"connection": "support", "field": "channels.shadow", "value": value}}}
}

func codeOf(v any) string {
	m, _ := v.(map[string]any)
	return fmt.Sprint(m["code"])
}

// save previews the change and saves what the preview showed.
func save(t *testing.T, b *browser, body map[string]any) (int, map[string]any) {
	t.Helper()
	code, plan := b.do(t, "POST", setBase+"/preview", body, true)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, plan)
	}
	body["digest"] = plan["digest"]
	return b.do(t, "POST", setBase, body, true)
}

// The owner turns the agent live and back: each time one place of the package and its number change, every
// other byte stays, the version says where it came from and the log who made it.
func TestSettingsSwitch(t *testing.T) {
	e := newSettings(t)
	ctx := tenant.Background()
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	if v, m := e.state(t); v != "1.0.0" || m != run.EffShadow {
		t.Fatal(v, m)
	}
	code, plan := e.jane.do(t, "POST", setBase+"/preview", status("1.0.0", "active"), true)
	if code != http.StatusOK || plan["version"] != "1.0.1" || plan["problem"] != nil || len(plan["needs"].([]any)) != 0 {
		t.Fatalf("preview: %d %v", code, plan)
	}
	if got := fmt.Sprint(plan["files"]); !strings.Contains(got, "status: active") || !strings.Contains(got, "status: shadow") || !strings.Contains(got, "1.0.1") {
		t.Errorf("files: %s", got)
	}
	if got := fmt.Sprint(plan["effects"]); got != "[map[connection:support from:shadow takes:[] to:active]]" {
		t.Errorf("effects: %s", got)
	}
	if e.latest(t) != "1.0.0" {
		t.Fatal("a preview writes")
	}
	before, _ := run.CurrentOf(ctx, e.pool, "ticket-triage")
	body := status("1.0.0", "active")
	if code, out := e.jane.do(t, "POST", setBase, body, true); code != http.StatusConflict || out["code"] != "digest_mismatch" {
		t.Fatalf("saved without a preview: %d %v", code, out)
	}
	body["digest"] = "sha256:of another look"
	if code, out := e.jane.do(t, "POST", setBase, body, true); code != http.StatusConflict || out["code"] != "digest_mismatch" || e.latest(t) != "1.0.0" {
		t.Fatalf("saved what was not shown: %d %v", code, out)
	}
	if code, out := save(t, e.jane, body); code != http.StatusCreated || out["version"] != "1.0.1" {
		t.Fatalf("save: %d %v", code, out)
	}
	if v, m := e.state(t); v != "1.0.1" || m != run.EffActive {
		t.Fatal(v, m)
	}
	after, _ := run.CurrentOf(ctx, e.pool, "ticket-triage")
	if len(before.Files) != len(after.Files) {
		t.Fatalf("%d files, then %d", len(before.Files), len(after.Files))
	}
	for i, f := range before.Files {
		want := f.Content
		switch f.Path {
		case "agent.yml":
			want = strings.Replace(want, "version: 1.0.0   # the number", "version: 1.0.1   # the number", 1)
			want = strings.Replace(want, "status: shadow", "status: active", 1) // the package may not call itself shadow then
		case "connections/support.yml":
			want = strings.Replace(want, "status: shadow", "status: active", 1)
		}
		if after.Files[i].Content != want {
			t.Errorf("%s changed elsewhere:\n%s", f.Path, after.Files[i].Content)
		}
	}
	var sha, by string
	var redirect bool
	if err := e.pool.QueryRow(ctx, `SELECT v.git_sha, v.published_by, g.reply_redirect FROM agent_versions v JOIN connection_live g ON g.version_id = v.id
		WHERE v.version = '1.0.1'`).Scan(&sha, &by, &redirect); err != nil || sha != "settings:1.0.0" || by != "jane.doe" {
		t.Errorf("origin %q by %q: %v", sha, by, err)
	}
	var rows int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'package.publish' AND actor_account = $1 AND details ->> 'version' = '1.0.1'
		AND details -> 'settings' ->> 0 = 'support.status'`, e.owner).Scan(&rows)
	if rows != 1 {
		t.Errorf("%d rows of the log", rows)
	}

	// and back
	if code, out := e.jane.do(t, "POST", setBase, status("1.0.1", "shadow"), true); code != http.StatusCreated || out["version"] != "1.0.2" {
		t.Fatalf("off: %d %v", code, out)
	}
	if v, m := e.state(t); v != "1.0.2" || m != run.EffShadow {
		t.Fatal(v, m)
	}
	// no publication of the platform brings the live mode back, only the owner
	e.apply(t, triageFiles(t, "2.0.0", activeFiles), "api", true)
	if v, m := e.state(t); v != "2.0.0" || m != run.EffShadow {
		t.Fatalf("a version of the platform turned on what the owner turned off: %s %s", v, m)
	}
	// the package asks for live already: only the grant changes
	if code, out := save(t, e.jane, status("2.0.0", "active")); code != http.StatusOK || out["version"] != nil {
		t.Fatalf("on without a version: %d %v", code, out)
	}
	if v, m := e.state(t); v != "2.0.0" || m != run.EffActive || e.latest(t) != "2.0.0" {
		t.Fatal(v, m)
	}
}

// Who may: the owner and an administrator; for everyone else the agent is not there.
func TestSettingsWho(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	for _, c := range []struct{ method, path string }{{"GET", setBase}, {"POST", setBase + "/preview"}, {"POST", setBase},
		{"POST", "/v1/agents/ticket-triage/channels"}, {"POST", "/v1/agents/ticket-triage/channels/confirm"}} {
		var body any
		if c.method == "POST" {
			body = status("1.0.0", "shadow")
		}
		if code, out := e.john.do(t, c.method, c.path, body, true); code != http.StatusNotFound || out["code"] != "not_found" {
			t.Errorf("%s %s by another: %d %v", c.method, c.path, code, out)
		}
	}
	if code, _ := e.jane.do(t, "PUT", "/v1/organization/settings", map[string]string{"live_by": "owner"}, true); code != http.StatusForbidden {
		t.Errorf("a member changes the organization: %d", code)
	}
	// the organization keeps the decision: the owner turns off, not on
	if code, out := call(t, e.env, "PUT", "/v1/organization/settings", "cli-token", map[string]string{"live_by": "admin"}); code != http.StatusOK {
		t.Fatalf("live_by: %d %v", code, out)
	}
	var rows int
	_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'organization.settings'`).Scan(&rows)
	if rows != 1 {
		t.Errorf("%d rows of the log", rows)
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusForbidden || out["code"] != "live_by_admin" {
		t.Errorf("on by the owner: %d %v", code, out)
	}
	body := status("1.0.0", "active")
	code, plan := call(t, e.env, "POST", setBase+"/preview", "cli-token", body)
	body["digest"] = plan["digest"]
	if code != http.StatusOK || plan["problem"] != nil {
		t.Fatalf("preview of an administrator: %d %v", code, plan)
	}
	if code, out := call(t, e.env, "POST", setBase, "cli-token", body); code != http.StatusCreated {
		t.Fatalf("on by an administrator: %d %v", code, out)
	}
	if code, out := e.jane.do(t, "POST", setBase, status("1.0.1", "shadow"), true); code != http.StatusCreated {
		t.Errorf("off by the owner: %d %v", code, out)
	}
}

// A stop needs nothing of the package: an old base, a repository, a read only organization.
func TestSettingsOffAlways(t *testing.T) {
	for name, c := range map[string]struct {
		sha, base, problem string
		readOnly           bool
	}{
		"old base":     {"api", "0.9.0", "base_changed", false},
		"from git":     {"abcdef1234567", "1.0.0", "source_git", false},
		"organization": {"api", "1.0.0", "entitlement_denied", true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSettings(t)
			e.apply(t, triageFiles(t, "1.0.0", activeFiles), c.sha, true)
			if _, m := e.state(t); m != run.EffActive {
				t.Fatal(m)
			}
			if c.readOnly {
				orgs, err := entitlement.NewOrgs(tenant.Background(), e.pool, nil)
				if err != nil {
					t.Fatal(err)
				}
				go orgs.Run(t.Context())
				e.s.Points = entitlement.NewPoints(entitlement.OSS{}, nil).WithOrgs(orgs)
				e.s.Settings.Points = e.s.Points
				if code, out := call(t, e.env, "PUT", "/v1/organization/state", "cli-token", map[string]string{"state": "read_only", "reason": "audit week"}); code != http.StatusOK {
					t.Fatalf("read only: %d %v", code, out)
				}
			}
			code, out := e.jane.do(t, "POST", setBase, status(c.base, "shadow"), true)
			if code != http.StatusOK || out["version"] != nil || codeOf(out["problem"]) != c.problem {
				t.Errorf("%d %v", code, out)
			}
			if _, m := e.state(t); m != run.EffShadow {
				t.Errorf("still %s", m)
			}
			if e.latest(t) != "1.0.0" {
				t.Error("a version was made")
			}
		})
	}
}

// An agent of a repository: what to change there is shown, no version is made; on alone when the package asks
// for it already.
func TestSettingsOfGit(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "abcdef1234567", true)
	code, plan := e.jane.do(t, "POST", setBase+"/preview", status("1.0.0", "active"), true)
	if code != http.StatusOK || codeOf(plan["problem"]) != "source_git" || plan["version"] != nil {
		t.Fatalf("%d %v", code, plan)
	}
	f := plan["files"].([]any)
	if len(f) != 2 || !strings.Contains(fmt.Sprint(f[1]), "agent.yml") || !strings.Contains(fmt.Sprint(f[1]), "status: active") || f[0].(map[string]any)["path"] != "connections/support.yml" || f[0].(map[string]any)["line"] != float64(13) {
		t.Errorf("what to change: %v", f)
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusConflict || out["code"] != "source_git" {
		t.Errorf("%d %v", code, out)
	}
	_, doc := e.jane.do(t, "GET", setBase, nil, true)
	if codeOf(doc["editable"]) != "source_git" || doc["live_by"] != "owner" {
		t.Errorf("settings: %v", doc)
	}
}

// What the owner may not give is named, by whom to ask; nothing is granted meanwhile.
func TestSettingsNeeds(t *testing.T) {
	acts := func(p, c string) string {
		if strings.HasSuffix(p, "scenario.yml") {
			c = strings.Replace(c, "autonomy: advise", "autonomy: act\n  actions: [{id: act, title: Do it, function: tracker.assign, confirm: none}]", 1)
		}
		if p == "agent.yml" {
			c = strings.Replace(c, "tools: []", "tools:\n    - {ref: tracker, functions: [assign]}", 1)
		}
		return c
	}
	kinds := func(plan map[string]any) string {
		var out []string
		for _, n := range plan["needs"].([]any) {
			m := n.(map[string]any)
			out = append(out, fmt.Sprintf("%s %s", m["kind"], m["name"]))
		}
		return strings.Join(out, ", ")
	}
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", acts), "api", false) // by the owner: nothing is granted
	if _, m := e.state(t); m != run.EffUngranted {
		t.Fatal(m)
	}
	_, plan := e.jane.do(t, "POST", setBase+"/preview", status("1.0.0", "active"), true)
	if got := kinds(plan); got != "function tracker.assign, reply_channel support-triage, shadow_channel support-triage-shadow" || codeOf(plan["problem"]) != "needs_admin" {
		t.Fatalf("needs %q, %v", got, plan["problem"])
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusConflict || out["code"] != "needs_admin" || e.latest(t) != "1.0.0" {
		t.Fatalf("%d %v", code, out)
	}
	// the platform allows the function, but only with a person
	e.snap = integration.Snapshot{Servers: map[string]*integration.Server{"tracker": {Name: "tracker", Refs: []string{"tracker"}, Agents: []string{"ticket-triage"}}}}
	grant := integration.Access{Agent: "ticket-triage", Server: "tracker", Ref: "tracker", Function: "assign", Via: integration.ViaAction, Approval: integration.ApprovalRequired}
	e.snap.Access = []integration.Access{grant}
	_, plan = e.jane.do(t, "POST", setBase+"/preview", status("1.0.0", "active"), true)
	if got := kinds(plan); !strings.HasPrefix(got, "approval tracker.assign") {
		t.Fatalf("needs %q", got)
	}
	grant.Approval = integration.ApprovalAny
	e.snap.Access = []integration.Access{grant}
	for _, ch := range []string{"support-triage", "support-triage-shadow"} {
		prove(t, e, ch)
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusCreated {
		t.Fatalf("all is allowed: %d %v", code, out)
	}
	if v, m := e.state(t); v != "1.0.1" || m != run.EffActive {
		t.Fatal(v, m)
	}
	var redirect bool
	_ = e.pool.QueryRow(tenant.Background(), `SELECT reply_redirect FROM connection_live WHERE agent = 'ticket-triage'`).Scan(&redirect)
	if redirect {
		t.Error("the owner let launches send the answers elsewhere")
	}
}

var sixDigits = regexp.MustCompile(`\b\d{6}\b`)

// prove sends a code to a channel and brings it back.
func prove(t *testing.T, e *settingsEnv, ch string) {
	t.Helper()
	if code, out := e.jane.do(t, "POST", "/v1/agents/ticket-triage/channels", map[string]string{"channel": ch}, true); code != http.StatusAccepted {
		t.Fatalf("send a code: %d %v", code, out)
	}
	m, _ := e.ch.LastPost()
	if m.Target.Channel != ch || len(m.Identities) != 0 {
		t.Fatalf("the code went to %v as %v", m.Target, m.Identities)
	}
	if code, out := e.jane.do(t, "POST", "/v1/agents/ticket-triage/channels/confirm", map[string]string{"channel": ch, "code": sixDigits.FindString(m.Text)}, true); code != http.StatusOK {
		t.Fatalf("confirm: %d %v", code, out)
	}
}

// "@me" is the direct messages with whoever is logged in, never with somebody else, and is proved by a code too.
func TestSettingsDirect(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	code, out := e.jane.do(t, "POST", "/v1/agents/ticket-triage/channels", map[string]string{"channel": "@me"}, true)
	if code != http.StatusAccepted || !strings.HasPrefix(fmt.Sprint(out["channel"]), "dm-jane") {
		t.Fatalf("%d %v", code, out)
	}
	if m, _ := e.ch.LastPost(); m.Target.Channel != out["channel"] || sixDigits.FindString(m.Text) == "" {
		t.Fatalf("the code went to %v", m.Target)
	}
}

// The channel of the shadow: only one the owner proved; it works from the next run on, with a grant and
// without one, and never as an account of the agent.
func TestSettingsShadowChannel(t *testing.T) {
	for _, granted := range []bool{true, false} {
		t.Run(fmt.Sprint("granted ", granted), func(t *testing.T) {
			e := newSettings(t)
			bot := func(p, c string) string {
				if p == "agent.yml" {
					c = strings.Replace(c, "  memory: none\n", "  memory: none\n  identities:\n    - {system: stub, account: triage-bot}\n", 1)
				}
				return c
			}
			e.apply(t, triageFiles(t, "1.0.0", bot), "api", granted)
			_, plan := e.jane.do(t, "POST", setBase+"/preview", channel("1.0.0", "team-shadow"), true)
			if codeOf(plan["problem"]) != "not_confirmed" {
				t.Fatalf("a channel nobody proved: %v", plan)
			}
			if code, out := e.jane.do(t, "POST", "/v1/agents/ticket-triage/channels/confirm", map[string]string{"channel": "team-shadow", "code": "000000"}, true); code != http.StatusGone {
				t.Errorf("a code nobody sent: %d %v", code, out)
			}
			prove(t, e, "team-shadow")
			var rows int
			_ = e.pool.QueryRow(tenant.Background(), `SELECT count(*) FROM audit_log WHERE action = 'channel.confirm'`).Scan(&rows)
			if rows != 1 {
				t.Errorf("%d rows of the log", rows)
			}
			if code, out := save(t, e.jane, channel("1.0.0", "team-shadow")); code != http.StatusCreated {
				t.Fatalf("save: %d %v", code, out)
			}
			want := run.EffUngranted
			if granted {
				want = run.EffShadow
			}
			if v, m := e.state(t); v != "1.0.1" || m != want {
				t.Fatalf("%s runs %s", m, v)
			}
			id, _, err := e.s.Engine.Accept(tenant.Background(), "ticket-triage", "classify", run.Envelope{DeliveryID: "d1", Connection: "support",
				Trigger: run.Trigger{Type: "event", Source: "tickets"}, ReceivedAt: time.Now(), Payload: []byte(`{"id":"T-1","subject":"x","body":"y"}`)})
			if err != nil {
				t.Fatal(err)
			}
			var ch string
			var alone bool
			if err := e.pool.QueryRow(tenant.Background(), `SELECT envelope -> 'reply' ->> 'channel', coalesce((envelope ->> 'ungranted')::boolean, false) FROM runs WHERE id = $1`, id).Scan(&ch, &alone); err != nil {
				t.Fatal(err)
			}
			if ch != "team-shadow" || alone == granted {
				t.Errorf("the run answers in %q, ungranted %v", ch, alone)
			}
		})
	}
}

// A code is worth nothing after five wrong answers; a new one is not sent at once.
func TestSettingsWrongCodes(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	const channels = "/v1/agents/ticket-triage/channels"
	body := map[string]string{"channel": "team"}
	if code, out := e.jane.do(t, "POST", channels, body, true); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := e.jane.do(t, "POST", channels, body, true); code != http.StatusTooManyRequests {
		t.Errorf("a second code at once: %d", code)
	}
	m, _ := e.ch.LastPost()
	right := sixDigits.FindString(m.Text)
	wrong := "111111"
	if right == wrong {
		wrong = "222222"
	}
	for i := range 5 {
		if code, _ := e.jane.do(t, "POST", channels+"/confirm", map[string]string{"channel": "team", "code": wrong}, true); code != http.StatusConflict {
			t.Fatalf("wrong %d: %d", i, code)
		}
	}
	if code, _ := e.jane.do(t, "POST", channels+"/confirm", map[string]string{"channel": "team", "code": right}, true); code != http.StatusGone {
		t.Errorf("the right code after five wrong ones: %d", code)
	}
}

// Someone publishes between the look and the save, or two people save at once: one version is made of what
// was seen, the other is refused.
func TestSettingsRace(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	body := status("1.0.0", "active")
	_, plan := e.jane.do(t, "POST", setBase+"/preview", body, true)
	body["digest"] = plan["digest"]
	codes := make(chan int, 4)
	for range 4 {
		go func() {
			code, _ := e.jane.do(t, "POST", setBase, body, true)
			codes <- code
		}()
	}
	made := 0
	for range 4 {
		switch <-codes {
		case http.StatusCreated:
			made++
		case http.StatusConflict:
		default:
			t.Error("neither saved nor refused")
		}
	}
	if made != 1 || e.latest(t) != "1.0.1" {
		t.Errorf("%d versions made, the latest %s", made, e.latest(t))
	}
}

// A deploy that applies the version of before again leaves the version of the settings current; without
// one an older version applied again is a rollback, as it was.
func TestSettingsAppliedAgain(t *testing.T) {
	e := newSettings(t)
	first := triageFiles(t, "1.0.0", nil)
	e.apply(t, first, "api", true)
	e.apply(t, triageFiles(t, "1.1.0", nil), "api", true)
	e.apply(t, first, "api", true)
	if v := e.latest(t); v != "1.0.0" {
		t.Fatalf("a rollback: %s", v)
	}
	if code, out := save(t, e.jane, status("1.0.0", "active")); code != http.StatusCreated || out["version"] != "1.1.1" {
		t.Fatalf("%d %v", code, out)
	}
	e.apply(t, first, "api", true)
	if v, m := e.state(t); v != "1.1.1" || m != run.EffActive {
		t.Errorf("after the deploy: %s %s", v, m)
	}
	if kept, err := registry.KeptOver(tenant.Background(), e.pool, "ticket-triage", "1.0.0"); err != nil || kept != "1.1.1" {
		t.Errorf("kept %q %v", kept, err)
	}
	// the same version again keeps the switch too
	if code, out := e.jane.do(t, "POST", setBase, status("1.1.1", "shadow"), true); code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	e.apply(t, first, "api", true)
	if _, m := e.state(t); m != run.EffShadow {
		t.Errorf("the deploy turned it on: %s", m)
	}
}

// A version is published while a save that makes none, only a grant, waits for the agent: the grant is not
// given on what nobody has seen.
func TestSettingsGrantOnSeen(t *testing.T) {
	e := newSettings(t)
	ctx := tenant.Background()
	e.apply(t, triageFiles(t, "1.0.0", activeFiles), "api", true)
	if code, out := e.jane.do(t, "POST", setBase, status("1.0.0", "shadow"), true); code != http.StatusCreated {
		t.Fatalf("off: %d %v", code, out)
	}
	e.apply(t, triageFiles(t, "2.0.0", activeFiles), "api", true)
	body := status("2.0.0", "active")
	_, plan := e.jane.do(t, "POST", setBase+"/preview", body, true)
	if plan["version"] != nil || plan["problem"] != nil {
		t.Fatalf("a grant alone: %v", plan)
	}
	body["digest"] = plan["digest"]
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = 'ticket-triage' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() {
		_, out := e.jane.do(t, "POST", setBase, body, true)
		answer <- fmt.Sprint(out["code"])
	}()
	eventually(t, "the save waits for the agent", func() bool {
		var waits bool
		_ = e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_database d ON d.oid = l.database OR l.database IS NULL
			WHERE NOT l.granted AND d.datname = current_database())`).Scan(&waits)
		return waits
	})
	if _, err := tx.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at, has_files)
		SELECT gen_random_uuid(), agent, '3.0.0', 'api', digest, package, clock_timestamp(), true FROM agent_versions WHERE agent = 'ticket-triage' AND version = '2.0.0'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-answer; code != "base_changed" {
		t.Errorf("saved over a version nobody saw: %s", code)
	}
	if _, m := e.state(t); m != run.EffShadow {
		t.Errorf("the connection is %s", m)
	}
}

// A channel is given by a link or a name; whatever keeps it from being found the answer is the same to the byte,
// so nobody learns of a closed channel. A person proves their direct messages once.
func TestSettingsFindChannel(t *testing.T) {
	e := newSettings(t)
	e.apply(t, triageFiles(t, "1.0.0", nil), "api", true)
	const channels = "/v1/agents/ticket-triage/channels"
	ask := func(b *browser, ch string) (int, map[string]any) {
		return b.do(t, "POST", channels, map[string]string{"channel": ch}, true)
	}
	if code, out := ask(e.jane, "#team"); code != http.StatusAccepted || out["channel"] != "team" || out["title"] != "Name of team" {
		t.Fatalf("by its name: %d %v", code, out)
	}
	if code, out := ask(e.jane, "#twins"); code != http.StatusConflict || out["code"] != "channel_ambiguous" {
		t.Errorf("two of the name: %d %v", code, out)
	}
	missing, none := ask(e.jane, "#missing")
	if missing != http.StatusNotFound || none["code"] != "channel_not_found" || none["bot"] != "charter" {
		t.Fatalf("not there: %d %v", missing, none)
	}
	// a token stands for no person: a closed channel is not there for it, though its owner is in one
	if code, out := call(t, e.env, "POST", channels, "cli-token", map[string]string{"channel": "#closed"}); code != missing || fmt.Sprint(out) != fmt.Sprint(none) {
		t.Errorf("a closed channel for a token: %d %v", code, out)
	}
	if code, out := ask(e.jane, "#closed"); code != http.StatusAccepted || out["title"] != "Name of closed" {
		t.Errorf("a closed channel for who is in it: %d %v", code, out)
	}

	// a look sends nothing, and says whether a code is on its way
	look := func(ch string) (int, map[string]any) {
		return e.jane.do(t, "POST", channels, map[string]any{"channel": ch, "check": true}, true)
	}
	sent := e.ch.PostCount()
	if code, out := look("@me"); code != http.StatusOK || out["confirmed"] != false || out["waiting"] != false || out["title"] == "" || e.ch.PostCount() != sent {
		t.Fatalf("a look: %d %v", code, out)
	}
	if code, out := look("#team"); code != http.StatusOK || out["waiting"] != true || e.ch.PostCount() != sent {
		t.Errorf("a look at a channel with a code: %d %v", code, out)
	}
	if code, _ := look("#missing"); code != http.StatusNotFound {
		t.Errorf("a look at nothing: %d", code)
	}
	code, out := ask(e.jane, "@me")
	if code != http.StatusAccepted || out["title"] == "" {
		t.Fatalf("the first time: %d %v", code, out)
	}
	dm := fmt.Sprint(out["channel"])
	m, _ := e.ch.LastPost()
	if code, out := e.jane.do(t, "POST", channels+"/confirm", map[string]string{"channel": dm, "code": sixDigits.FindString(m.Text)}, true); code != http.StatusOK {
		t.Fatalf("confirm: %d %v", code, out)
	}
	posts := e.ch.PostCount()
	if code, out := ask(e.jane, "@me"); code != http.StatusOK || out["confirmed"] != true || out["channel"] != dm || e.ch.PostCount() != posts {
		t.Errorf("proved already: %d %v, %d messages", code, out, e.ch.PostCount()-posts)
	}
}
