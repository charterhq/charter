package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/pkg"
)

const wordcount = `  functions:
    - name: wordcount
      description: Counts the words of a text
      input_schema: {type: object, required: [text], properties: {text: {type: string}}}
      script: {path: scripts/wordcount.py}
      runtime: python3
      argv: [--mode=plain]
      env: {TZ: UTC}
      limits: {timeout: 30s, memory: 128Mi}
`

// withFunction is the example with a function and a scenario of level 2 that declares it.
func withFunction(t *testing.T, functions, tools string) fstest.MapFS {
	t.Helper()
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n"+functions)
	replace(m, "scenarios/classify/scenario.yml", "  level: 1\n", "  level: 2\n  tools: "+tools+"\n")
	m["scripts/wordcount.py"] = &fstest.MapFile{Data: []byte("import json, sys, textlib\nprint(textlib.count(json.load(sys.stdin)['text']))\n")}
	m["scripts/textlib.py"] = &fstest.MapFile{Data: []byte("def count(s):\n    return len(s.split())\n")}
	return m
}

func TestFunctionCompiles(t *testing.T) {
	p, problems := pkg.Load(withFunction(t, wordcount, "[script.wordcount]"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		t.Fatal(err)
	}
	fns := st.Scenarios["classify"].Functions
	if len(fns) != 1 {
		t.Fatalf("functions: %+v", fns)
	}
	f := fns[0]
	if f.Name != "wordcount" || f.Entry != "wordcount.py" || len(f.Files) != 2 || !f.FromPackage || f.Runtime != "python3" ||
		f.Limits.TimeoutMS != 30_000 || f.Limits.MemoryBytes != 128<<20 || f.Argv[0] != "--mode=plain" || f.Env["TZ"] != "UTC" {
		t.Fatalf("function: %+v", f)
	}
	if f.Digest != pkg.ScriptDigest(f.Files) || !strings.HasPrefix(f.Digest, "sha256:") {
		t.Fatalf("digest %q", f.Digest)
	}
	// the digest is of the folder, not of the order of files
	rev := []driver.ScriptFile{f.Files[1], f.Files[0]}
	if pkg.ScriptDigest(rev) != f.Digest {
		t.Fatal("the digest depends on the order of files")
	}
	// script.* declares every function
	p, problems = pkg.Load(withFunction(t, wordcount, "[script.*]"))
	if problems != nil {
		t.Fatal(problems)
	}
	stored, _ = pkg.Compile(p)
	_ = json.Unmarshal(stored, &st)
	if len(st.Scenarios["classify"].Functions) != 1 {
		t.Fatal("script.* declared no function")
	}
}

func TestFunctionProblems(t *testing.T) {
	for _, tc := range []struct {
		name, functions, tools, want string
		edit                         func(fstest.MapFS)
	}{
		{"undeclared", wordcount, "[script.other]", `function "other" of tool "script"`, nil},
		{"x-charter-ref on a number", strings.Replace(wordcount, "{text: {type: string}}", "{text: {type: integer, x-charter-ref: true}}", 1),
			"[script.wordcount]", "the argument takes a string", nil},
		{"x-charter-ref inside an argument", strings.Replace(wordcount, "{text: {type: string}}",
			"{text: {type: object, properties: {a: {type: string, x-charter-ref: true}}}}", 1),
			"[script.wordcount]", "not inside text", nil},
		{"x-charter-ref false", strings.Replace(wordcount, "{text: {type: string}}", "{text: {type: string, x-charter-ref: false}}", 1),
			"[script.wordcount]", "only true", nil},
		{"x-charter-ref in a scenario", wordcount, "[script.wordcount]", "x-charter-ref is for an argument of a function script only",
			func(m fstest.MapFS) {
				replace(m, "scenarios/classify/input.schema.json", `"type"`, `"x-charter-ref": true, "type"`)
			}},
		{"charter env", strings.Replace(wordcount, "{TZ: UTC}", "{CHARTER_X: y}", 1), "[script.wordcount]", "CHARTER_", nil},
		{"root script", strings.Replace(wordcount, "scripts/wordcount.py", "wordcount.py", 1), "[script.wordcount]", "put the script in a folder", nil},
		{"dotdot", strings.Replace(wordcount, "scripts/wordcount.py", "../x/wordcount.py", 1), "[script.wordcount]", "not a clean relative path", nil},
		{"binary", wordcount, "[script.wordcount]", "not UTF-8 text", func(m fstest.MapFS) {
			m["scripts/blob.bin"] = &fstest.MapFile{Data: []byte{0xff, 0x00, 0x01}}
		}},
		{"no skill", strings.Replace(wordcount, "{path: scripts/wordcount.py}", "{skill: nope, path: scripts/wordcount.py}", 1),
			"[script.wordcount]", "no skill nope", nil},
		{"bad limit", strings.Replace(wordcount, "memory: 128Mi", "memory: lots", 1), "[script.wordcount]", "memory", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := withFunction(t, tc.functions, tc.tools)
			if tc.edit != nil {
				tc.edit(m)
			}
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), tc.want) {
				t.Fatalf("got %v, want %q", problems, tc.want)
			}
		})
	}
	// ref script is no tool of spec.tools, and a script is no action
	m := withFunction(t, wordcount, "[script.wordcount]")
	replace(m, "agent.yml", "  tools: []\n", "  tools: [{ref: script}]\n")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "reserved for package scripts") {
		t.Fatalf("spec.tools script: %v", problems)
	}
	m = withFunction(t, wordcount, "[script.wordcount]")
	replace(m, "scenarios/classify/scenario.yml", "  autonomy: advise\n", "  autonomy: act\n  actions: [{id: act, title: Do it, function: script.wordcount, confirm: none}]\n")
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "no action") {
		t.Fatalf("action script: %v", problems)
	}
}

func TestFunctionOfSkillSource(t *testing.T) {
	m := withFunction(t, strings.Replace(wordcount, "{path: scripts/wordcount.py}", "{skill: count, path: scripts/wordcount.py}", 1), "[script.wordcount]")
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n    - {name: count, source: team, path: skills/count, version: v1}\n")
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	fetched := []pkg.SkillFiles{{Index: 0, Name: "count", Path: "skills/count", Source: "team", Version: "v1", Commit: "abc123",
		Files:  []pkg.SkillFile{{Path: "SKILL.md", Text: "Count words.\n"}},
		Folder: []pkg.SkillFile{{Path: "SKILL.md", Text: "Count words.\n"}, {Path: "scripts/wordcount.py", Text: "print(1)\n"}, {Path: "scripts/lib.py", Text: "x = 1\n"}}}}
	if ps := pkg.AddSkills(p, fetched); ps != nil {
		t.Fatal(ps)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	_ = json.Unmarshal(stored, &st)
	f := st.Scenarios["classify"].Functions[0]
	if f.FromPackage || f.Commit != "abc123" || f.Skill != "count" || len(f.Files) != 2 || f.Entry != "wordcount.py" {
		t.Fatalf("function of a skill source: %+v", f)
	}
	// a binary file in the folder of the script is refused
	p, _ = pkg.Load(m)
	fetched[0].Folder = append(fetched[0].Folder, pkg.SkillFile{Path: "scripts/tool.bin", Skipped: true})
	if ps := pkg.AddSkills(p, fetched); ps == nil || !strings.Contains(ps.Error(), "binary file or a link") {
		t.Fatalf("binary in a skill folder: %v", ps)
	}
}

// A string argument with x-charter-ref takes a reference: the function carries it (spec 017).
func TestFunctionRefs(t *testing.T) {
	m := withFunction(t, strings.Replace(wordcount, "{text: {type: string}}", "{text: {type: string, x-charter-ref: true}}", 1), "[script.wordcount]")
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	stored, _ := pkg.Compile(p)
	var st pkg.Stored
	_ = json.Unmarshal(stored, &st)
	if fs := st.Scenarios["classify"].Functions; len(fs) != 1 || len(fs[0].Refs) != 1 || fs[0].Refs[0] != "text" {
		t.Fatalf("functions %+v", fs)
	}
}
