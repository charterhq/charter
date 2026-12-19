package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// tokensCmd shows and changes the agents a service token hands runs to besides the agents of the
// service account (the platform only).
func tokensCmd(args []string, out, errw io.Writer) int {
	usageErr := func() int {
		fmt.Fprintln(errw, "usage: agentctl tokens agents <name> [--add <agent>] [--remove <agent>] | tokens owner <name> <account-id> | --clear")
		return 2
	}
	if len(args) == 3 && args[0] == "owner" {
		return tokenOwner(args[1], args[2], out, errw)
	}
	if len(args) < 2 || args[0] != "agents" {
		return usageErr()
	}
	name := url.PathEscape(args[1])
	type change struct {
		method, agent string
	}
	var changes []change
	for i := 2; i < len(args); i++ {
		if i+1 >= len(args) || args[i] != "--add" && args[i] != "--remove" {
			return usageErr()
		}
		method := http.MethodPut
		if args[i] == "--remove" {
			method = http.MethodDelete
		}
		changes = append(changes, change{method, args[i+1]})
		i++
	}
	c, err := newClient()
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	for _, ch := range changes {
		if err := c.do(ch.method, "/v1/tokens/"+name+"/agents/"+url.PathEscape(ch.agent), nil, nil); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
	}
	var list struct {
		Agents []string `json:"agents"`
	}
	if err := c.do(http.MethodGet, "/v1/tokens/"+name+"/agents", nil, &list); err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	for _, a := range list.Agents {
		fmt.Fprintln(out, a)
	}
	return 0
}

// tokenOwner binds a token to an account by id, or unbinds it with --clear (the platform only).
func tokenOwner(name, ref string, out, errw io.Writer) int {
	c, err := newClient()
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	path := "/v1/tokens/" + url.PathEscape(name) + "/owner"
	if ref == "--clear" {
		if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		fmt.Fprintf(out, "%s has no owner\n", name)
		return 0
	}
	id, err := accountID(ref)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	if err := c.do(http.MethodPut, path, map[string]string{"account": id}, nil); err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	fmt.Fprintf(out, "%s acts as %s\n", name, id)
	return 0
}
