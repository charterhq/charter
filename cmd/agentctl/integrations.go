package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/integration"
)

// integrationsCmd is agentctl integrations apply: the file goes to the core as YAML; the core reads the
// secrets and checks the servers, so the request waits up to 5 minutes.
func integrationsCmd(args []string, out, errw io.Writer) int {
	if len(args) < 2 || args[0] != "apply" {
		fmt.Fprintln(errw, "usage: agentctl integrations apply <file> [--dry-run] [--prune] [--takeover] [--unbind] [--revision r] [--expect r] [--json]")
		return 2
	}
	fs := flag.NewFlagSet("integrations apply", flag.ContinueOnError)
	fs.SetOutput(errw)
	dry := fs.Bool("dry-run", false, "check and show the diff, apply nothing")
	prune := fs.Bool("prune", false, "remove objects the file no longer names past the thresholds")
	takeover := fs.Bool("takeover", false, "take the registry over from another source (platform team)")
	unbind := fs.Bool("unbind", false, "remove bindings no reference names (platform team)")
	revision := fs.String("revision", "", "the revision the registry must have now (none before the first apply)")
	expect := fs.String("expect", "", "the revision the file must give")
	asJSON := fs.Bool("json", false, "print the answer of the core as is")
	file := args[1]
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() > 0 {
		return 2
	}
	body, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	base, token := strings.TrimRight(os.Getenv("CHARTER_URL"), "/"), os.Getenv("CHARTER_TOKEN")
	if base == "" || token == "" {
		fmt.Fprintln(errw, "CHARTER_URL and CHARTER_TOKEN must be set")
		return 2
	}
	q := url.Values{}
	for name, on := range map[string]bool{"dry_run": *dry, "prune": *prune, "takeover": *takeover, "unbind": *unbind} {
		if on {
			q.Set(name, "true")
		}
	}
	if *revision != "" {
		q.Set("revision", *revision)
	}
	if *expect != "" {
		q.Set("expect", *expect)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/integrations/apply?"+q.Encode(), bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/yaml")
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if *asJSON {
		var pretty bytes.Buffer
		if json.Indent(&pretty, raw, "", "  ") == nil {
			raw = pretty.Bytes()
		}
		fmt.Fprintln(out, string(raw))
		if resp.StatusCode >= 300 {
			return 1
		}
		return 0
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error    string                `json:"error"`
			Code     string                `json:"code"`
			Problems []integration.Problem `json:"problems"`
			Removed  any                   `json:"removed"`
			Access   any                   `json:"access_removed"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Code == "" {
			fmt.Fprintf(errw, "HTTP %d: %s\n", resp.StatusCode, raw)
			return 1
		}
		ie := &integration.Error{Code: e.Code, Msg: e.Error, Problems: e.Problems, Extra: map[string]any{}}
		if e.Removed != nil {
			ie.Extra["removed"], ie.Extra["access_removed"] = e.Removed, e.Access
		}
		integration.PrintError(errw, ie)
		return 1
	}
	var res integration.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintln(errw, errors.New("the answer of the core does not decode"), err)
		return 1
	}
	integration.PrintResult(out, &res, *dry)
	return 0
}
