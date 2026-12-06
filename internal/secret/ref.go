package secret

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Backends of secret references.
const (
	BackendEnv   = "env"
	BackendFile  = "file"
	BackendDB    = "db"
	BackendVault = "vault"
)

// AgentVar stands for the name of the agent in a template reference.
const AgentVar = "{agent}"

// EnvPrefix starts the name of every variable an env: reference may read.
const EnvPrefix = "CHARTER_SECRET_"

// Ref is a parsed secret reference: env:NAME, file:PATH, db:NAME or vault:PATH#KEY.
type Ref struct {
	Backend string
	// Path is the variable of env:, the relative path of file:, the name of db:, the path of vault:.
	Path string
	// Key is the key within a vault secret.
	Key string
	// Template says the reference holds {agent}: it names one value per agent.
	Template bool
}

var (
	envName  = regexp.MustCompile(`^CHARTER_SECRET_[A-Z0-9_]+$`)
	segment  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	dbName   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	vaultKey = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// ParseRef parses a reference by the grammar of the integrations file. {agent} may stand in a name or a
// path, as a whole segment or a part of one.
func ParseRef(s string) (Ref, error) {
	backend, rest, ok := strings.Cut(s, ":")
	if !ok || rest == "" {
		return Ref{}, fmt.Errorf("secret reference %q: want env:NAME, file:PATH, db:NAME or vault:PATH#KEY", s)
	}
	r := Ref{Backend: backend, Path: rest, Template: strings.Contains(rest, AgentVar)}
	sample := strings.ReplaceAll(rest, AgentVar, "a") // what the reference is for an agent "a"
	switch backend {
	case BackendEnv:
		if !envName.MatchString(strings.ReplaceAll(rest, AgentVar, "A")) {
			return Ref{}, fmt.Errorf("secret reference %q: an env reference names a CHARTER_SECRET_* variable ([A-Z0-9_])", s)
		}
	case BackendFile:
		if err := relPath(sample); err != nil {
			return Ref{}, fmt.Errorf("secret reference %q: %w", s, err)
		}
	case BackendDB:
		if !dbName.MatchString(sample) {
			return Ref{}, fmt.Errorf("secret reference %q: a db name is [a-z0-9][a-z0-9-]*", s)
		}
	case BackendVault:
		path, key, ok := strings.Cut(rest, "#")
		if !ok || !vaultKey.MatchString(key) {
			return Ref{}, fmt.Errorf("secret reference %q: a vault reference is vault:PATH#KEY", s)
		}
		if err := relPath(strings.ReplaceAll(path, AgentVar, "a")); err != nil {
			return Ref{}, fmt.Errorf("secret reference %q: %w", s, err)
		}
		r.Path, r.Key, r.Template = path, key, strings.Contains(path, AgentVar)
	default:
		return Ref{}, fmt.Errorf("secret reference %q: unknown backend %q (env, file, db, vault)", s, backend)
	}
	return r, nil
}

// relPath checks a relative path: segments [A-Za-z0-9_.-]+ separated by "/", no ".", "..", "//", no
// leading or trailing "/". The grammar leaves one spelling per path, so the path is its canonical form.
func relPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return errors.New("a path is relative, without a leading or trailing /")
	}
	for _, seg := range strings.Split(p, "/") {
		switch {
		case seg == "":
			return errors.New("a path has no empty segment (//)")
		case seg == "." || seg == "..":
			return errors.New("a path has no . or .. segment")
		case !segment.MatchString(seg):
			return fmt.Errorf("a path segment %q is not [A-Za-z0-9_.-]+", seg)
		}
	}
	return nil
}

// String is the reference as written.
func (r Ref) String() string {
	if r.Backend == BackendVault {
		return r.Backend + ":" + r.Path + "#" + r.Key
	}
	return r.Backend + ":" + r.Path
}

// Canonical is the key of bindings and of the cache. It is lexical: it depends neither on the
// environment of the process (env:X stays env:X with X_FILE) nor on the file system (symlinks of file:
// are not resolved, so a rotation that moves ..data keeps the reference). {agent} stays unexpanded.
func (r Ref) Canonical() string { return r.String() }

// Expand puts the agent into a template reference: in an env name upper case with - turned into _.
func (r Ref) Expand(agent string) Ref {
	if !r.Template {
		return r
	}
	name := agent
	if r.Backend == BackendEnv {
		name = strings.ToUpper(strings.ReplaceAll(agent, "-", "_"))
	}
	r.Path, r.Template = strings.ReplaceAll(r.Path, AgentVar, name), false
	return r
}

// Supported says whether this core version reads the backend; db comes in its own slice.
func (r Ref) Supported() error {
	switch r.Backend {
	case BackendEnv, BackendFile, BackendVault:
		return nil
	}
	return fmt.Errorf("backend %s is not supported by this core version", r.Backend)
}

// Pattern is a regular expression of the canonical forms a template stands for; a literal reference
// matches only itself.
func (r Ref) Pattern() *regexp.Regexp {
	c := r.Canonical()
	if !r.Template {
		return regexp.MustCompile("^" + regexp.QuoteMeta(c) + "$")
	}
	agent := `[a-z][a-z0-9-]*`
	if r.Backend == BackendEnv {
		agent = `[A-Z][A-Z0-9_]*`
	}
	parts := strings.Split(c, AgentVar)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, agent) + "$")
}

// OwnPrefix says whether {agent} is a whole last segment under a prefix of its own (mcp/agents/{agent},
// CHARTER_SECRET_MCP_AGENT_{agent}): otherwise the template hands out a whole namespace.
func (r Ref) OwnPrefix() bool {
	if !r.Template {
		return true
	}
	if r.Backend == BackendEnv {
		return strings.HasSuffix(r.Path, "_AGENT_"+AgentVar) && strings.Count(r.Path, AgentVar) == 1
	}
	return strings.HasSuffix(r.Path, "/agents/"+AgentVar) && strings.Count(r.Path, AgentVar) == 1
}
