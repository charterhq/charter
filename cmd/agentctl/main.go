// Command agentctl is the Charter CLI.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/render"
)

var version = "dev"

const usage = `usage:
  agentctl validate <package-dir> [--json]          check an agent package
  agentctl eval <package-dir> [--scenario s] [--case id] [--connection c] [-j N] [--json]
                                                     run the evaluation set through the core, no publish
  agentctl fields                                    what this core does with each field of the format
  agentctl publish <package-dir> [git-sha] [--dry-run] [--owner <account-id>]
                                                     validate and publish a package to the core; --dry-run
                                                     checks it and fetches its skills, stores nothing;
                                                     --owner names the owner of a new agent (a platform token)
  agentctl skills forget <source> <path> <version>   forget a snapshot of a skill: the next publication fetches it again
  agentctl render <package-dir> <scenario> <output.json> [--failed error]
                                                     show the message a run would post; the parts of
                                                     its thread follow under --- thread N ---
  agentctl pause <agent> <reason> [connection]       new runs do not start, begun ones finish
  agentctl stop <agent> <reason> [connection]        new runs do not start, waits close, runs asking the model are cut
  agentctl resume <agent> <reason> [connection]      lift a pause or a stop
  agentctl cancel <run-id> <reason>                  stop a run before its action (the platform only)
  agentctl agents [list] [--owner <account>]         list agents with their owners and switches
  agentctl agents [list] [--pending]                 --pending: agents with a connection waiting for a grant
  agentctl agents transfer <agent> <account-id>      hand an agent to another account (the platform only)
  agentctl agents live <agent> <connection> --version <v> [--mode live|shadow] [--reply-redirect] | --revoke
                                                     grant a connection on the version that waits, or take the
                                                     grant away (the platform only)
  agentctl runs [agent] [status]                     list recent runs
  agentctl run <id>                                  show a run with its steps
  agentctl approve|reject <wait-id> <fingerprint>    answer an approval
  agentctl say <agent> <connection> <source> <conversation> <text...>
                                                     send a message to an agent as the token's caller
  agentctl call <agent> <scenario> <connection> <input.json|-> [wait]
                                                     launch a scenario with a call trigger, wait up to 5m for the output
  agentctl integrations apply <file> [--dry-run] [--prune] [--takeover] [--unbind] [--revision r] [--expect r] [--json]
                                                     apply an integrations file: all objects or none
  agentctl systems stop|resume <name> [--everywhere] [reason...]
                                                     stop a system for the agents of the organization, or of the
                                                     whole installation (the platform only), and start it again
  agentctl secrets set <name>                        store a db secret, the value is read from stdin
  agentctl secrets delete <name>                     delete the value of a db secret
  agentctl secrets rekey                             re-encrypt db secrets with the current master key
  agentctl accounts list                             accounts with their platform role and last login (the platform only)
  agentctl accounts platform <account-id> [--revoke] give or take the platform role
  agentctl tokens owner <name> <account-id> | --clear
                                                     a token acts as the account (the platform only)
  agentctl tokens agents <name> [--add <agent>] [--remove <agent>]
                                                     agents a service token hands runs to besides those
                                                     of the service account (the platform only)
  agentctl status                                    the installation: its cores, drivers and runners (the platform only)
  agentctl ready [url]                               whether a core takes requests, for the check of a container: the
                                                     core of this machine (CHARTER_LISTEN) without a url
  agentctl version

API commands use CHARTER_URL and CHARTER_TOKEN.`

func main() {
	// the core writes what agentctl changed as the CLI in its audit log
	http.DefaultTransport = userAgent{http.DefaultTransport}
	os.Exit(run(os.Args[1:]))
}

// userAgent names agentctl in every request it sends.
type userAgent struct{ next http.RoundTripper }

func (u userAgent) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("User-Agent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", "agentctl")
	}
	return u.next.RoundTrip(r)
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	switch cmd := args[0]; cmd {
	case "version":
		fmt.Println("agentctl", version)
		return 0
	case "status":
		return apiCall("GET", "/v1/status", nil)
	case "ready":
		return readyCmd(args[1:])
	case "eval":
		return evalCmd(args[1:])
	case "integrations":
		return integrationsCmd(args[1:], os.Stdout, os.Stderr)
	case "systems":
		if len(args) < 3 || args[1] != "stop" && args[1] != "resume" {
			break
		}
		everywhere, why := false, []string{}
		for _, a := range args[3:] {
			if a == "--everywhere" {
				everywhere = true
			} else {
				why = append(why, a)
			}
		}
		return apiCall("POST", "/v1/systems/"+url.PathEscape(args[2])+"/"+args[1], map[string]any{"reason": strings.Join(why, " "), "everywhere": everywhere})
	case "accounts":
		return accountsCmd(args[1:], os.Stdout, os.Stderr)
	case "tokens":
		return tokensCmd(args[1:], os.Stdout, os.Stderr)
	case "secrets":
		return secretsCmd(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "fields":
		fmt.Print(pkg.SupportTable())
		return 0
	case "validate":
		if len(args) < 2 {
			break
		}
		return validate(args[1], len(args) > 2 && args[2] == "--json")
	case "publish":
		if len(args) < 2 {
			break
		}
		sha, owner, dry := "", "", false
		for i := 2; i < len(args); i++ {
			switch {
			case args[i] == "--dry-run":
				dry = true
			case args[i] == "--owner" && i+1 < len(args):
				i++
				id, err := accountID(args[i])
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 2
				}
				owner = id
			default:
				sha = args[i]
			}
		}
		return publish(args[1], sha, owner, dry)
	case "skills":
		if len(args) == 5 && args[1] == "forget" {
			q := url.Values{"source": {args[2]}, "path": {args[3]}, "version": {args[4]}}
			return apiCall(http.MethodDelete, "/v1/skills/snapshots?"+q.Encode(), nil)
		}
	case "render":
		if len(args) < 4 {
			break
		}
		failed := ""
		if len(args) > 5 && args[4] == "--failed" {
			failed = args[5]
		}
		return renderCmd(args[1], args[2], args[3], failed)
	case "pause", "stop", "resume":
		if len(args) < 3 {
			break
		}
		conn := ""
		if len(args) > 3 {
			conn = args[3]
		}
		return apiCall("POST", "/v1/agents/"+args[1]+"/"+cmd, map[string]string{"reason": args[2], "connection": conn})
	case "cancel":
		if len(args) < 3 {
			break
		}
		return apiCall("POST", "/v1/runs/"+args[1]+"/cancel", map[string]string{"reason": strings.Join(args[2:], " ")})
	case "agents":
		return agentsCmd(args[1:], os.Stdout, os.Stderr)
	case "runs":
		q := "?limit=50"
		if len(args) > 1 {
			q += "&agent=" + args[1]
		}
		if len(args) > 2 {
			q += "&status=" + args[2]
		}
		return apiCall("GET", "/v1/runs"+q, nil)
	case "run":
		if len(args) < 2 {
			break
		}
		return apiCall("GET", "/v1/runs/"+args[1], nil)
	case "say":
		if len(args) < 6 {
			break
		}
		who := os.Getenv("USER")
		if who == "" {
			who = "agentctl"
		}
		return apiCall("POST", "/v1/conversations/"+args[1]+"/"+args[2]+"/"+args[3], map[string]string{
			"conversation": args[4], "message_id": fmt.Sprintf("agentctl-%d", time.Now().UnixNano()),
			"author": who, "text": strings.Join(args[5:], " ")})
	case "call":
		if len(args) < 5 {
			break
		}
		var in []byte
		var err error
		if args[4] == "-" {
			in, err = io.ReadAll(os.Stdin)
		} else {
			in, err = os.ReadFile(args[4])
		}
		if err != nil || !json.Valid(in) {
			fmt.Fprintln(os.Stderr, "input must be a JSON file or - for stdin")
			return 2
		}
		q := "?connection=" + url.QueryEscape(args[3])
		if len(args) > 5 {
			q += "&wait=" + url.QueryEscape(args[5])
		}
		return apiCall("POST", "/v1/agents/"+args[1]+"/scenarios/"+args[2]+"/call"+q, json.RawMessage(in))
	case "approve", "reject":
		if len(args) < 3 {
			break
		}
		return apiCall("POST", "/v1/waits/"+args[1]+"/resolve", map[string]string{"decision": cmd, "fingerprint": args[2]})
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

// readyCmd asks GET /readyz of the core at the url of args, else at the port this machine listens on.
func readyCmd(args []string) int {
	base := ""
	if len(args) > 0 {
		base = strings.TrimRight(args[0], "/")
	} else {
		listen := os.Getenv("CHARTER_LISTEN")
		if listen == "" {
			listen = ":8080"
		}
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			fmt.Fprintln(os.Stderr, "CHARTER_LISTEN:", err)
			return 2
		}
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		base = "http://" + net.JoinHostPort(host, port)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(base + "/readyz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	why, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	fmt.Println(strings.TrimSpace(string(why)))
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func validate(dir string, asJSON bool) int {
	p, problems := pkg.Load(os.DirFS(dir))
	switch {
	case asJSON:
		out := map[string]any{"valid": problems == nil, "problems": problems}
		if p != nil {
			out["agent"] = p.Agent.Metadata
			out["warnings"] = p.Warnings
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
	case problems != nil:
		for _, pr := range problems {
			fmt.Println(pr)
		}
		if p != nil {
			printWarnings(os.Stdout, p.Warnings)
		}
	default:
		printWarnings(os.Stdout, p.Warnings)
		fmt.Printf("%s %s: ok, %d scenario(s), %d connection(s), %d warning(s)\n",
			p.Agent.Metadata.Name, p.Agent.Metadata.Version, len(p.Scenarios), len(p.Connections), len(p.Warnings))
	}
	if problems != nil {
		return 1
	}
	return 0
}

func printWarnings(w io.Writer, ws pkg.Problems) {
	for _, pr := range ws {
		fmt.Fprintln(w, "warning:", pr)
	}
}

func apiCall(method, path string, body any) int {
	base, token := strings.TrimRight(os.Getenv("CHARTER_URL"), "/"), os.Getenv("CHARTER_TOKEN")
	if base == "" || token == "" {
		fmt.Fprintln(os.Stderr, "CHARTER_URL and CHARTER_TOKEN must be set")
		return 2
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		raw = pretty.Bytes()
	}
	fmt.Println(string(raw))
	if resp.StatusCode >= 300 {
		return 1
	}
	return 0
}

// renderCmd renders a scenario's response template over a saved output, without a run.
func renderCmd(dir, scenario, outputFile, failed string) int {
	p, problems := pkg.Load(os.DirFS(dir))
	if problems != nil {
		for _, pr := range problems {
			fmt.Fprintln(os.Stderr, pr)
		}
		return 1
	}
	s, ok := p.Scenarios[scenario]
	if !ok || s.Template == "" {
		fmt.Fprintf(os.Stderr, "scenario %q has no response template\n", scenario)
		return 1
	}
	out, err := os.ReadFile(outputFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r := render.Run{ID: "00000000-0000-0000-0000-000000000000", ShortID: "00000000", Agent: p.Agent.Metadata.Name,
		Version: p.Agent.Metadata.Version, Scenario: scenario, Autonomy: s.Spec.Autonomy, Status: "ok", Seconds: 42}
	var msg string
	if failed != "" {
		r.Status, r.Error = "failed", failed
		var has bool
		msg, has, err = render.Failed(s.Template, r, nil)
		if err == nil && !has {
			err = fmt.Errorf("template has no %q block", render.FailedBlock)
		}
	} else {
		var parts []string
		parts, _, err = render.Parts(s.Template, "", r, nil, out, nil)
		msg = threadText(parts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(msg)
	return 0
}

// threadText prints an answer cut by {{thread}}: the main message, then each part of its thread
// under a separator line.
func threadText(parts []string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			fmt.Fprintf(&b, "\n--- thread %d ---\n", i)
		}
		b.WriteString(p)
	}
	return b.String()
}

// publish checks the package locally first (same loader as the core), then sends it as tar.gz.
func publish(dir, sha, owner string, dry bool) int {
	p, problems := pkg.Load(os.DirFS(dir))
	if problems != nil {
		fmt.Fprintf(os.Stderr, "package has problems:\n%v\n", problems)
		return 1
	}
	printWarnings(os.Stderr, p.Warnings)
	b, err := pkg.Pack(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	base, token := strings.TrimRight(os.Getenv("CHARTER_URL"), "/"), os.Getenv("CHARTER_TOKEN")
	if base == "" || token == "" {
		fmt.Fprintln(os.Stderr, "CHARTER_URL and CHARTER_TOKEN must be set")
		return 2
	}
	q := url.Values{"git_sha": {sha}}
	if owner != "" {
		q.Set("owner", owner)
	}
	if dry {
		q.Set("dry_run", "true")
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/packages?"+q.Encode(), bytes.NewReader(b))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	fmt.Println(strings.TrimSpace(string(raw)))
	if resp.StatusCode >= 300 {
		return 1
	}
	return 0
}
