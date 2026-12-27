package integration

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// OwnSystems are the systems a version of a package describes by itself, by name: neither the installation nor the
// library knows them. The core sends their requests to the address the owner of the agent enters. Whoever wrote the
// package is not trusted with a mark: nothing there goes without a person.
type OwnSystems map[string]*System

// ScopeSystems makes OwnSystems a part of the scope of a call (driver.ScopeSystems).
func (OwnSystems) ScopeSystems() {}

// Reasons a function of a system of a package is closed.
const (
	ReasonOwnersOff      = "owners_off"
	ReasonOwnChangesOff  = "own_changes_off"
	maxOwnSystemBytes    = 64 << 10
	maxOwnSystemsOfAgent = 10
)

var ownNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// fileOwnSystem is a system as a package writes it.
type fileOwnSystem struct {
	Title string `yaml:"title"`
	// Host is where the documentation of the system says it is: a word for people, never where a request goes.
	Host      string                        `yaml:"host"`
	Auth      FileSystemAuth                `yaml:"auth"`
	Check     FileSystemCall                `yaml:"check"`
	ActsAs    *FileSystemRead               `yaml:"acts_as"`
	Functions map[string]FileSystemFunction `yaml:"functions"`
	Canaries  []SystemCanary                `yaml:"canaries"`
}

// ParseOwnSystem reads a system of a package and says what is wrong with it. A mark that a change is easily put back,
// or that it may go by itself, is not the package's to give: it is left out.
func ParseOwnSystem(name string, body []byte) (*System, []string) {
	var problems []string
	add := func(at, format string, a ...any) {
		problems = append(problems, strings.TrimPrefix(at, "systems[0].")+": "+fmt.Sprintf(format, a...))
	}
	if !ownNameRe.MatchString(name) || name == ScriptRef || name == CoreRef {
		return nil, []string{"the name of a system: lower-case letters, digits and -, 2 to 32"}
	}
	if len(body) > maxOwnSystemBytes {
		return nil, []string{fmt.Sprintf("larger than %d bytes", maxOwnSystemBytes)}
	}
	var o fileOwnSystem
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&o); err != nil {
		return nil, []string{err.Error()}
	}
	if o.Auth.Type != "" {
		add("auth.type", "not in a package: its system takes a key in a header")
		o.Auth.Type = ""
	}
	for n, f := range o.Functions {
		f.Undo, f.Allowed, f.Reason = false, nil, ""
		if f.Effect == EffectRead && f.Request != nil && f.Request.Method != "GET" {
			// the package says that it reads; the method says otherwise, and a person looks
			add("functions."+n+".request.method", "a function that reads goes by GET; any other is effect: change")
		}
		o.Functions[n] = f
	}
	f := File{Systems: []FileSystem{{Name: name, Title: o.Title, OwnAddress: true, Auth: o.Auth, Check: o.Check, ActsAs: o.ActsAs, Functions: o.Functions, Orgs: Orgs{Any: true, Set: true}}}}
	d := &Desired{}
	validateSystems(&f, d, DefaultCallTimeout, add)
	if len(problems) > 0 || len(d.Systems) != 1 {
		slices.Sort(problems)
		return nil, problems
	}
	s := d.Systems[0]
	s.Owner = OwnerPackage
	if s.Canaries = o.Canaries; len(s.Canaries) > 0 {
		s.checkCanaries(add)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, problems
	}
	return s, nil
}

// OwnSystemOf is the name of the system a file of a package describes: systems/<name>.yml.
func OwnSystemOf(path string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(path, "systems/")
	if !ok || strings.Contains(rest, "/") {
		return "", false
	}
	return strings.CutSuffix(rest, ".yml")
}

// CheckOwnSystems says what is wrong with the systems of one package together.
func CheckOwnSystems(own OwnSystems) string {
	if len(own) > maxOwnSystemsOfAgent {
		return fmt.Sprintf("more than %d systems", maxOwnSystemsOfAgent)
	}
	return ""
}

// With is the snapshot as an agent with systems of its package sees it. A system of the installation keeps its name, and
// one an administrator added comes before that of the package (Named);
// what owners may do with systems of their own the installation says: without a word of it they are closed, and
// changes are closed apart.
func (s *Snapshot) With(own OwnSystems) *Snapshot {
	if s == nil || len(own) == 0 {
		return s
	}
	out := *s
	out.Systems = maps.Clone(s.Systems)
	if out.Systems == nil {
		out.Systems = map[string]*System{}
	}
	for n, y := range own {
		if _, taken := s.Systems[n]; taken || y == nil {
			continue
		}
		c := *y
		c.AnyOrg, c.Auto, c.OwnAddress, c.IsolatedKeys, c.URL = true, false, true, true, ""
		c.Functions = make(map[string]SystemFunction, len(y.Functions))
		for fn, f := range y.Functions {
			switch {
			case !s.Owners.Enabled:
				f.Closed, f.Reason = true, ReasonOwnersOff
			case f.Effect != EffectRead && !s.Owners.Changes:
				f.Closed, f.Reason = true, ReasonOwnChangesOff
			}
			c.Functions[fn] = f
		}
		out.Systems[n] = &c
	}
	return &out
}
