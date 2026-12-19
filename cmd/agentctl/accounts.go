package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
)

// client calls the API of the core with CHARTER_URL and CHARTER_TOKEN.
type client struct{ base, token string }

func newClient() (client, error) {
	c := client{strings.TrimRight(os.Getenv("CHARTER_URL"), "/"), os.Getenv("CHARTER_TOKEN")}
	if c.base == "" || c.token == "" {
		return c, fmt.Errorf("CHARTER_URL and CHARTER_TOKEN must be set")
	}
	return c, nil
}

// do sends a request; a status of 300 and above comes back as an error with the code and text of the core.
func (c client) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
		}
		return fmt.Errorf("%d %s: %s", resp.StatusCode, e.Code, e.Error)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type accountRow struct {
	ID             string     `json:"id"`
	Username       string     `json:"username"`
	Name           string     `json:"name"`
	Email          string     `json:"email"`
	LastLoginAt    *time.Time `json:"last_login_at"`
	IdleDays       *int       `json:"idle_days"`
	Agents         int        `json:"agents"`
	Service        bool       `json:"service"`
	Platform       bool       `json:"platform"`
	PlatformSource string     `json:"platform_source"`
}

// idleMark is from how many days without a login the list marks an account.
const idleMark = 30

func (c client) accounts() ([]accountRow, error) {
	var out struct {
		Accounts []accountRow `json:"accounts"`
	}
	err := c.do(http.MethodGet, "/v1/accounts", nil, &out)
	return out.Accounts, err
}

// resolveAccount turns an account id or a username into the id. A name of two accounts (two
// issuers) is refused: the id says which.
func (c client) resolveAccount(ref string) (string, error) {
	if _, err := uuid.Parse(ref); err == nil {
		return ref, nil
	}
	list, err := c.accounts()
	if err != nil {
		return "", err
	}
	var ids []string
	for _, a := range list {
		if a.Username == ref {
			ids = append(ids, a.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no account named %q (agentctl accounts list)", ref)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%d accounts are named %q: give the id (agentctl accounts list)", len(ids), ref)
}

// accountID takes only an id where an account gets rights (the platform role, an agent, a token): a
// username may be taken by someone else at the provider.
func accountID(ref string) (string, error) {
	if _, err := uuid.Parse(ref); err != nil {
		return "", fmt.Errorf("%q is not an account id: give the id (agentctl accounts list), a username may be someone else's", ref)
	}
	return ref, nil
}

// accountsCmd lists accounts and gives or takes the platform role.
func accountsCmd(args []string, out, errw io.Writer) int {
	usageErr := func() int {
		fmt.Fprintln(errw, "usage: agentctl accounts list | accounts platform <account-id> [--revoke]")
		return 2
	}
	if len(args) == 0 {
		return usageErr()
	}
	c, err := newClient()
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(errw, err)
		return 1
	}
	switch {
	case args[0] == "list" && len(args) == 1:
		list, err := c.accounts()
		if err != nil {
			return fail(err)
		}
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tUSERNAME\tNAME\tEMAIL\tPLATFORM\tAGENTS\tLAST LOGIN")
		for _, a := range list {
			role := "-"
			switch {
			case a.Service:
				role = "service"
			case a.Platform:
				role = a.PlatformSource
			}
			last := "-"
			if a.LastLoginAt != nil {
				last = a.LastLoginAt.Local().Format("2006-01-02")
				if a.IdleDays != nil && *a.IdleDays >= idleMark {
					last += fmt.Sprintf(" (idle %d days)", *a.IdleDays)
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", a.ID, a.Username, a.Name, a.Email, role, a.Agents, last)
		}
		_ = tw.Flush()
		return 0
	case args[0] == "platform" && (len(args) == 2 || len(args) == 3 && args[2] == "--revoke"):
		id, err := accountID(args[1])
		if err != nil {
			return fail(err)
		}
		method, done := http.MethodPut, "gave the platform role to"
		if len(args) == 3 {
			method, done = http.MethodDelete, "took the platform role from"
		}
		if err := c.do(method, "/v1/accounts/"+id+"/platform", nil, nil); err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "%s %s\n", done, id)
		return 0
	}
	return usageErr()
}

// agentsCmd lists agents and hands one to another account.
func agentsCmd(args []string, out, errw io.Writer) int {
	usageErr := func() int {
		fmt.Fprintln(errw, "usage: agentctl agents [list] [--owner <account>] [--pending] | agents transfer <agent> <account-id>\n"+
			"       agentctl agents live <agent> <connection> --version <v> [--mode live|shadow] [--reply-redirect] | --revoke")
		return 2
	}
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}
	c, err := newClient()
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(errw, err)
		return 1
	}
	if len(args) > 0 && args[0] == "live" {
		return agentsLive(c, args[1:], out, errw, usageErr)
	}
	pending := false
	if i := slices.Index(args, "--pending"); i >= 0 {
		pending, args = true, slices.Delete(slices.Clone(args), i, i+1)
	}
	switch {
	case len(args) == 0 || len(args) == 2 && args[0] == "--owner":
		path := "/v1/agents"
		if len(args) == 2 {
			id, err := c.resolveAccount(args[1])
			if err != nil {
				return fail(err)
			}
			path += "?owner=" + id
		}
		var doc json.RawMessage
		if err := c.do(http.MethodGet, path, nil, &doc); err != nil {
			return fail(err)
		}
		if pending {
			doc = waiting(doc)
		}
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, doc, "", "  ")
		fmt.Fprintln(out, pretty.String())
		return 0
	case len(args) == 3 && args[0] == "transfer":
		id, err := accountID(args[2])
		if err != nil {
			return fail(err)
		}
		if err := c.do(http.MethodPost, "/v1/agents/"+args[1]+"/transfer", map[string]string{"account": id}, nil); err != nil {
			return fail(err)
		}
		fmt.Fprintf(out, "handed %s to %s\n", args[1], id)
		return 0
	}
	return usageErr()
}

// waiting keeps the agents with a connection that waits for a grant.
func waiting(doc json.RawMessage) json.RawMessage {
	var list struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.Unmarshal(doc, &list); err != nil {
		return doc
	}
	kept := []map[string]any{}
	for _, a := range list.Agents {
		conns, _ := a["connections"].([]any)
		for _, cn := range conns {
			if p, _ := cn.(map[string]any)["pending"].([]any); len(p) > 0 {
				kept = append(kept, a)
				break
			}
		}
	}
	b, _ := json.Marshal(map[string]any{"agents": kept})
	return b
}

// agentsLive grants a connection on the version that waits, or takes the grant away (the platform).
func agentsLive(c client, args []string, out, errw io.Writer, usageErr func() int) int {
	if len(args) < 3 {
		return usageErr()
	}
	path := "/v1/agents/" + url.PathEscape(args[0]) + "/connections/" + url.PathEscape(args[1]) + "/live"
	if len(args) == 3 && args[2] == "--revoke" {
		var res map[string]any
		if err := c.do(http.MethodDelete, path, nil, &res); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		fmt.Fprintf(out, "revoked %s/%s, closed %v waits\n", args[0], args[1], res["cancelled_waits"])
		return 0
	}
	req := map[string]any{"mode": "live", "reply_redirect": false}
	for i := 2; i < len(args); i++ {
		switch {
		case args[i] == "--version" && i+1 < len(args):
			i++
			req["version"] = args[i]
		case args[i] == "--mode" && i+1 < len(args):
			i++
			req["mode"] = args[i]
		case args[i] == "--reply-redirect":
			req["reply_redirect"] = true
		default:
			return usageErr()
		}
	}
	if req["version"] == nil {
		return usageErr()
	}
	var res map[string]any
	if err := c.do(http.MethodPut, path, req, &res); err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	fmt.Fprintf(out, "granted %s/%s on %v: %v, pending %v\n", args[0], args[1], req["version"], res["effective"], res["pending"])
	return 0
}
