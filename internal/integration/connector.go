package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/connectors"
	"github.com/charterhq/charter/internal/eventmap"
)

// fileConnector is a connector of the library: a system without where it is and who may use it.
type fileConnector struct {
	Title         string `yaml:"title"`
	Category      string `yaml:"category"`
	About         string `yaml:"about"`
	connectorPart `yaml:",inline"`
	// Variants are the kinds of the system that differ in how a person signs in and in some requests.
	Variants map[string]connectorPart `yaml:"variants"`
}

type connectorPart struct {
	Auth      FileSystemAuth                `yaml:"auth"`
	Check     FileSystemCall                `yaml:"check"`
	ActsAs    *FileSystemRead               `yaml:"acts_as"`
	Functions map[string]FileSystemFunction `yaml:"functions"`
}

// over is a function with what o says of it instead.
func (f FileSystemFunction) over(o FileSystemFunction) FileSystemFunction {
	if o.Title != "" {
		f.Title = o.Title
	}
	if o.Description != "" {
		f.Description = o.Description
	}
	if o.InputSchema != nil {
		f.InputSchema = o.InputSchema
	}
	if o.Request != nil {
		f.Request = o.Request
	}
	if o.Answer != nil {
		f.Answer = o.Answer
	}
	return f
}

// useConnector makes a system of the file that names a connector whole: the platform names where the system is, who
// may use it and which functions, the library says the rest. A function comes only when the file names it: an update
// of Charter gives nobody a new right.
func useConnector(p string, fs *FileSystem, add func(string, string, ...any)) {
	raw, ok := connectors.File(fs.Connector)
	if !ok {
		add(p+".connector", "no connector %q: there are %s", fs.Connector, strings.Join(connectors.Names(), ", "))
		return
	}
	var c fileConnector
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		add(p+".connector", "%v", err)
		return
	}
	part := c.connectorPart
	fns := map[string]FileSystemFunction{}
	for n, f := range c.Functions {
		fns[n] = f
	}
	if len(c.Variants) > 0 {
		v, ok := c.Variants[fs.Variant]
		if !ok {
			names := make([]string, 0, len(c.Variants))
			for n := range c.Variants {
				names = append(names, n)
			}
			sort.Strings(names)
			add(p+".variant", "say which %s it is: %s", c.Title, strings.Join(names, ", "))
			return
		}
		if len(v.Auth.Fields) > 0 {
			part.Auth = v.Auth
		}
		if v.Check.Function != "" {
			part.Check = v.Check
		}
		if v.ActsAs != nil {
			part.ActsAs = v.ActsAs
		}
		for n, f := range v.Functions {
			fns[n] = fns[n].over(f)
		}
	} else if fs.Variant != "" {
		add(p+".variant", "%s has no variants", c.Title)
	}
	if fs.MCP.URL != "" || len(fs.Auth.Fields) > 0 || fs.Auth.Type != "" || fs.Check.Function != "" || fs.ActsAs != nil {
		add(p, "the connector says mcp, auth, check and acts_as: leave them out")
	}
	if fs.Title == "" {
		fs.Title = c.Title
	}
	if fs.Category == "" {
		fs.Category = c.Category
	}
	if fs.About == "" {
		fs.About = c.About
	}
	hint := fs.Auth.Hint
	fs.Auth, fs.Check, fs.ActsAs = part.Auth, part.Check, part.ActsAs
	if hint != "" {
		fs.Auth.Hint = hint
	}
	if len(fs.Functions) == 0 {
		names := make([]string, 0, len(fns))
		for n := range fns {
			names = append(names, n)
		}
		sort.Strings(names)
		add(p+".functions", "name the functions agents may use, each as name: {}: %s", strings.Join(names, ", "))
	}
	out := map[string]FileSystemFunction{}
	for n, f := range fs.Functions {
		base, ok := fns[n]
		if !ok {
			if f.Request == nil {
				add(p+".functions."+n, "the connector has no function %s", n)
			}
			out[n] = f
			continue
		}
		g := base.over(f)
		if f.Allowed != nil {
			g.Allowed, g.Reason = f.Allowed, f.Reason
		}
		out[n] = g
	}
	// what proves a key works for the core even when no agent may call it
	for _, n := range []string{fs.Check.Function, nameOf(fs.ActsAs)} {
		if _, named := out[n]; n != "" && !named {
			out[n] = fns[n]
		}
	}
	fs.Functions = out
}

func nameOf(r *FileSystemRead) string {
	if r == nil {
		return ""
	}
	return r.Function
}

// systemRequests checks the functions of a system whose requests the core sends itself.
func systemRequests(p string, fns map[string]FileSystemFunction, s *System, add func(string, string, ...any)) {
	for n, f := range fns {
		at := p + "." + n
		out := s.Functions[n]
		if f.Request == nil {
			if !out.Closed {
				add(at+".request", "say which request it sends: the system has no mcp")
			}
			continue
		}
		out.Description, out.Request, out.Answer = strings.TrimSpace(f.Description), f.Request, f.Answer
		if out.Description == "" {
			out.Description = out.Title
		}
		b, err := json.Marshal(f.InputSchema)
		if err != nil {
			add(at+".input_schema", "%v", err)
			continue
		}
		out.Schema = b
		for _, w := range f.Request.check(f.Effect, b) {
			add(at, "%s", w)
		}
		for k, a := range f.Answer {
			if err := eventmap.CheckPath(a.Path); err != nil {
				add(at+".answer."+k, "%v", err)
			}
		}
		// the arguments a builder writes a scenario by are those of the schema
		props, _ := f.InputSchema["properties"].(map[string]any)
		if len(out.Args) == 0 {
			out.Args = map[string]string{}
			for a, v := range props {
				d, _ := v.(map[string]any)
				words, _ := d["description"].(string)
				if words == "" {
					words = a
				}
				out.Args[a] = words
			}
		}
		for _, a := range out.Target {
			req, _ := f.InputSchema["required"].([]any)
			if !slices.Contains(req, any(a)) {
				add(at+".target", "%s has to be a required argument of input_schema", a)
			}
		}
		s.Functions[n] = out
	}
}

// String keeps a request out of logs in any form that could hold a value.
func (r *SystemRequest) String() string { return fmt.Sprintf("%s %s", r.Method, r.Path) }
