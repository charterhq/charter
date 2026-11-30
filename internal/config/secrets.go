package config

import (
	"fmt"
	"net/url"
	"strings"
)

// Secrets are the values of the settings the core masks in what the journal stores: keys, tokens and
// passwords. A user name is not a secret: short common names would mask ordinary words.
func Secrets() ([]string, error) {
	var out []string
	for _, name := range []string{"CHARTER_MODEL_KEY", "CHARTER_BIFROST_KEY", "CHARTER_MM_TOKEN",
		"CHARTER_APPROVAL_SECRET", "CHARTER_OIDC_CLIENT_SECRET", "CHARTER_CH_PASSWORD"} {
		if v := Env(name); v != "" {
			out = append(out, v)
		}
	}
	tokens, err := Tokens()
	if err != nil {
		return nil, err
	}
	for tok := range tokens {
		out = append(out, tok)
	}
	bots, err := MMBots()
	if err != nil {
		return nil, err
	}
	for _, tok := range bots {
		out = append(out, tok)
	}
	if Env("CHARTER_MCP_KEYS") != "" { // MCPKeys fails on an empty value
		keys, err := MCPKeys()
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			out = append(out, k)
		}
	}
	for _, name := range []string{"CHARTER_DATABASE_URL", "CHARTER_CH_URL"} {
		v := Env(name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if u.User == nil {
			continue
		}
		if p, ok := u.User.Password(); ok && p != "" {
			out = append(out, p) // decoded
			if raw := rawPassword(v); raw != "" && raw != p {
				out = append(out, raw) // as written in the URL
			}
		}
	}
	return out, nil
}

// rawPassword is the password of a URL as written, before percent-decoding.
func rawPassword(v string) string {
	_, rest, ok := strings.Cut(v, "://")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	i := strings.LastIndex(rest, "@")
	if i < 0 {
		return ""
	}
	_, pass, _ := strings.Cut(rest[:i], ":")
	return pass
}
