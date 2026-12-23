package pkg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Integration is a system the agent reads through the core with an access its owner enters
// (spec.integrations): how the key goes, what may be read and how the core checks it is alive.
// The core knows no system: the package names the paths, the owner the address and the key.
type Integration struct {
	Name       string                 `json:"name"`
	Title      string                 `json:"title"`
	Host       string                 `json:"host,omitempty"`
	Auth       IntegrationAuth        `json:"auth"`
	Check      string                 `json:"check"`
	Hint       string                 `json:"hint,omitempty"`
	Operations []IntegrationOperation `json:"operations"`
	Canaries   []IntegrationCanary    `json:"canaries,omitempty"`
}

// IntegrationAuth is how the core puts the access into a request: a header (with a scheme or a
// template of fields), basic, a query parameter, or a base of the path.
type IntegrationAuth struct {
	Type     string      `json:"type"`
	Header   string      `json:"header,omitempty"`
	Scheme   string      `json:"scheme,omitempty"`
	Template string      `json:"template,omitempty"`
	Username string      `json:"username,omitempty"`
	Param    string      `json:"param,omitempty"`
	Base     string      `json:"base,omitempty"`
	Fields   []AuthField `json:"fields,omitempty"`
}

// AuthField is a value the person enters into the access form; a secret one is kept as a key.
type AuthField struct {
	Name   string `json:"name"`
	Label  string `json:"label,omitempty"`
	Secret *bool  `json:"secret,omitempty"`
}

// IsSecret says whether the field is kept as a key: unless it says secret: false.
func (f AuthField) IsSecret() bool { return f.Secret == nil || *f.Secret }

// IntegrationOperation is a unit of the rights of an integration: what the core lets a function read.
type IntegrationOperation struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Prefix string `json:"prefix"`
	Label  string `json:"label,omitempty"`
}

// IntegrationCanary is a call of a function of the integration the core makes to see it is alive.
type IntegrationCanary struct {
	Function string          `json:"function"`
	Args     json.RawMessage `json:"args,omitempty"`
	Sample   bool            `json:"sample,omitempty"`
	Expect   string          `json:"expect,omitempty"`
}

var (
	integrationName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	authFieldName   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}$`)
	placeholder     = regexp.MustCompile(`\{([^{}]*)\}`)
)

// AuthFields are the fields the person enters: one secret field key unless the package names them.
func (a IntegrationAuth) AuthFields() []AuthField {
	if len(a.Fields) > 0 {
		return a.Fields
	}
	return []AuthField{{Name: "key"}}
}

// OpsDigest is the sha256 of the operations of an integration: canonical JSON of the operations sorted
// by id. An access keeps the digest its owner agreed to; other operations need a new agreement.
func OpsDigest(in Integration) string {
	ops := slices.Clone(in.Operations)
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
	b, _ := json.Marshal(ops) // struct fields marshal in a fixed order
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// UnderPrefix says whether a path is the prefix or under it, at a segment boundary.
func UnderPrefix(path, prefix string) bool {
	p := strings.TrimSuffix(prefix, "/")
	return path == prefix || path == p || strings.HasPrefix(path, p+"/")
}

// checkIntegrations checks spec.integrations and the functions that name one.
// IntegrationsDir holds an integration per folder: integrations/<name>/integration.yml with the integration
// and its functions, notes beside it. A package keeps an integration whole in one place – the agent that
// writes it, and later a catalog, do not touch agent.yml.
const IntegrationsDir = "integrations"

// integrationFile is integrations/<name>/integration.yml.
type integrationFile struct {
	Integration Integration `json:"integration"`
	Functions   []Function  `json:"functions,omitempty"`
}

// loadIntegrationFiles adds the integration of each folder of integrations/ and its functions to the spec
// of the agent, as if agent.yml declared them; the checks of integrations and functions take them from there.
func loadIntegrationFiles(fsys fs.FS, p *Package, ps *Problems) {
	entries, err := fs.ReadDir(fsys, IntegrationsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		file := path.Join(IntegrationsDir, e.Name(), "integration.yml")
		if _, err := fs.Stat(fsys, file); err != nil {
			if _, err := fs.Stat(fsys, path.Join(SystemsDir, e.Name()+".yml")); err == nil {
				continue // the notes of a system by requests: its evidence and open questions
			}
			ps.add(path.Join(IntegrationsDir, e.Name()), "an integration folder holds integration.yml")
			continue
		}
		var f integrationFile
		if !readDoc(fsys, file, "Integration", &f, ps) {
			continue
		}
		if f.Integration.Name != e.Name() {
			ps.add(file, "integration %s lies in the folder %s: the folder is named after the integration", f.Integration.Name, e.Name())
			continue
		}
		spec := &p.Agent.Spec
		spec.Integrations = append(spec.Integrations, f.Integration)
		if p.IntegrationFiles == nil {
			p.IntegrationFiles = map[string]string{}
		}
		p.IntegrationFiles[f.Integration.Name] = file
		for _, fn := range f.Functions {
			if fn.Integration != "" && fn.Integration != f.Integration.Name {
				ps.add(file, "function %s reads through %s: a function of this file reads through %s", fn.Name, fn.Integration, f.Integration.Name)
				continue
			}
			fn.Integration = f.Integration.Name
			spec.Functions = append(spec.Functions, fn)
		}
	}
}

func checkIntegrations(fsys fs.FS, p *Package, ps *Problems) {
	spec := &p.Agent.Spec
	byName := map[string]*Integration{}
	for i := range spec.Integrations {
		in := &spec.Integrations[i]
		where := fmt.Sprintf("agent.yml spec.integrations[%d]", i)
		if f := p.IntegrationFiles[in.Name]; f != "" {
			where = f
		}
		if !integrationName.MatchString(in.Name) {
			ps.add(where, "integration name %q: lower-case letters, digits and _, starting with a letter, at most 32", in.Name)
			continue
		}
		if byName[in.Name] != nil {
			ps.add(where, "integration %s is named twice", in.Name)
			continue
		}
		byName[in.Name] = in
		if strings.TrimSpace(in.Title) == "" {
			ps.add(where, "integration %s needs a title: people read it", in.Name)
		}
		if in.Host != "" {
			if u, err := url.Parse(in.Host); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				ps.add(where, "integration %s: host %q is not an https address", in.Name, in.Host)
			}
		}
		checkAuth(where, in, ps)
		ids := map[string]bool{}
		for j, op := range in.Operations {
			ow := fmt.Sprintf("%s.operations[%d]", where, j)
			switch {
			case !integrationName.MatchString(op.ID):
				ps.add(ow, "operation id %q: lower-case letters, digits and _, starting with a letter", op.ID)
			case ids[op.ID]:
				ps.add(ow, "operation %s is named twice", op.ID)
			}
			ids[op.ID] = true
			if op.Kind != "read" {
				ps.add(ow, "operation %s: kind %q – this core reads only (kind: read)", op.ID, op.Kind)
			}
			if problem := pathProblem(op.Prefix); problem != "" {
				ps.add(ow, "operation %s: prefix %q %s", op.ID, op.Prefix, problem)
			} else if strings.Trim(op.Prefix, "/") == "" {
				ps.add(ow, "operation %s: the prefix / gives the whole system; name the part the agent reads", op.ID)
			}
		}
		checkPath, query, _ := strings.Cut(in.Check, "?")
		if problem := pathProblem(checkPath); problem != "" {
			ps.add(where, "integration %s: check %q %s", in.Name, in.Check, problem)
		} else if strings.ContainsAny(query, "#") || strings.ContainsFunc(query, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			ps.add(where, "integration %s: check %q: a query of plain characters", in.Name, in.Check)
		} else if !slices.ContainsFunc(in.Operations, func(op IntegrationOperation) bool { return UnderPrefix(checkPath, op.Prefix) }) {
			ps.add(where, "integration %s: check %s is under no operation: the core reads only within operations", in.Name, in.Check)
		}
	}
	fns := map[string]Function{}
	for i, f := range spec.Functions {
		fns[f.Name] = f
		if f.Integration == "" {
			continue
		}
		where := fmt.Sprintf("agent.yml spec.functions[%d]", i)
		if len(f.Endpoints) > 0 {
			ps.add(where, "function %s: integration and endpoints together – a function reads through one of them", f.Name)
		}
		if byName[f.Integration] == nil {
			ps.add(where, "function %s: no integration %s in spec.integrations", f.Name, f.Integration)
		}
	}
	for i, in := range spec.Integrations {
		where := fmt.Sprintf("agent.yml spec.integrations[%d]", i)
		used := slices.ContainsFunc(spec.Functions, func(f Function) bool { return f.Integration == in.Name })
		sample := false
		for j, c := range in.Canaries {
			cw := fmt.Sprintf("%s.canaries[%d]", where, j)
			f, ok := fns[c.Function]
			if !ok || f.Integration != in.Name {
				ps.add(cw, "canary: %s is not a function of integration %s", c.Function, in.Name)
				continue
			}
			sample = sample || c.Sample
			if c.Expect != "" {
				if !cleanPath(c.Expect) {
					ps.add(cw, "canary: expect %q is not a clean relative path", c.Expect)
				} else if b, err := fs.ReadFile(fsys, c.Expect); err != nil {
					ps.add(cw, "canary: expect %s: %v", c.Expect, err)
				} else if !json.Valid(b) {
					ps.add(cw, "canary: expect %s is not JSON", c.Expect)
				}
			}
		}
		if used && !sample {
			ps.add(where, "integration %s needs a canary with sample: true – its answer is what the owner confirms", in.Name)
		}
	}
}

// checkAuth checks the way the access goes into a request and that every {field} is a declared field.
func checkAuth(where string, in *Integration, ps *Problems) {
	a := in.Auth
	fields := map[string]AuthField{}
	secrets := 0
	for _, f := range a.AuthFields() {
		if !authFieldName.MatchString(f.Name) {
			ps.add(where, "integration %s: auth field %q: lower-case letters, digits and _, at most 16", in.Name, f.Name)
			continue
		}
		if _, dup := fields[f.Name]; dup {
			ps.add(where, "integration %s: auth field %s is named twice", in.Name, f.Name)
		}
		fields[f.Name] = f
		if f.IsSecret() {
			secrets++
		}
	}
	if secrets == 0 {
		ps.add(where, "integration %s: auth needs a secret field", in.Name)
	}
	uses := func(what, s string, wantSecret bool) {
		ms := placeholder.FindAllStringSubmatch(s, -1)
		hasSecret := false
		for _, m := range ms {
			f, ok := fields[m[1]]
			if !ok {
				ps.add(where, "integration %s: auth %s names {%s}, not a field of auth.fields", in.Name, what, m[1])
				continue
			}
			hasSecret = hasSecret || f.IsSecret()
		}
		if wantSecret && !hasSecret {
			ps.add(where, "integration %s: auth %s puts no secret field", in.Name, what)
		}
	}
	only := func(allowed ...string) {
		for name, set := range map[string]bool{"header": a.Header != "", "scheme": a.Scheme != "", "template": a.Template != "",
			"username": a.Username != "", "param": a.Param != "", "base": a.Base != ""} {
			if set && !slices.Contains(allowed, name) {
				ps.add(where, "integration %s: auth %s does not go with type %s", in.Name, name, a.Type)
			}
		}
	}
	switch a.Type {
	case "header":
		only("header", "scheme", "template")
		if a.Header == "" {
			ps.add(where, "integration %s: auth type header needs header", in.Name)
		}
		if a.Template != "" {
			if a.Scheme != "" {
				ps.add(where, "integration %s: auth scheme and template together – the template is the whole value", in.Name)
			}
			uses("template", a.Template, true)
		} else if _, ok := fields["key"]; !ok || len(fields) != 1 {
			ps.add(where, "integration %s: a header without a template carries one secret field key", in.Name)
		}
	case "basic":
		only("username")
		if _, ok := fields["key"]; !ok {
			ps.add(where, "integration %s: basic takes the password from the field key", in.Name)
		}
		if _, ok := fields["username"]; a.Username == "" && !ok {
			ps.add(where, "integration %s: basic needs username, in auth or as a field", in.Name)
		}
	case "query":
		only("param")
		if a.Param == "" {
			ps.add(where, "integration %s: auth type query needs param", in.Name)
		}
		if _, ok := fields["key"]; !ok || len(fields) != 1 {
			ps.add(where, "integration %s: a key in the query is one secret field key", in.Name)
		}
	case "path":
		only("base")
		if problem := pathProblem(placeholder.ReplaceAllString(a.Base, "x")); a.Base == "" || problem != "" {
			ps.add(where, "integration %s: auth base %q: a path like /bot{key}", in.Name, a.Base)
		}
		uses("base", a.Base, true)
	default:
		ps.add(where, "integration %s: auth type %q: header, basic, query or path", in.Name, a.Type)
	}
}

// pathProblem says what is wrong with a path of an operation or a check; "" when it is clean.
func pathProblem(p string) string {
	switch {
	case p == "":
		return "is empty"
	case !strings.HasPrefix(p, "/"):
		return "must start with /"
	case strings.ContainsAny(p, "?#{}\\%") || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return "must be a plain path: no query, placeholder, encoding or control characters"
	}
	for _, s := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if s == "." || s == ".." {
			return "has a . or .. segment"
		}
	}
	return ""
}
