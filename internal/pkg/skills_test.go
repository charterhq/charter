package pkg_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

// A skill that is a folder of the package goes to the model as instructions, before the knowledge;
// the version says which skills it carries.
func TestSkillFolder(t *testing.T) {
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n    - {path: skills/Tone}\n    - {name: review, path: skills/review, files: [SKILL.md, reference.md]}\n")
	m["skills/Tone/SKILL.md"] = &fstest.MapFile{Data: []byte("Answer politely.\n")}
	m["skills/review/SKILL.md"] = &fstest.MapFile{Data: []byte("Check every requirement.\n")}
	m["skills/review/reference.md"] = &fstest.MapFile{Data: []byte("P1 means missing data.\n")}
	m["skills/review/scripts/check.py"] = &fstest.MapFile{Data: []byte("print(1)\n")}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	if !strings.Contains(p.Warnings.Error(), "skill review has scripts; they do not run") {
		t.Fatalf("no warning about scripts: %v", p.Warnings)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		t.Fatal(err)
	}
	ins := st.Scenarios["classify"].Instructions
	at := strings.Index(ins, "## Skills")
	if at < 0 || !strings.Contains(ins[at:], "### Skill tone\n\nAnswer politely.") || !strings.Contains(ins[at:], "#### reference.md\n\nP1 means missing data.") {
		t.Fatalf("instructions:\n%s", ins)
	}
	if len(st.Skills) != 2 || st.Skills[0].Name != "tone" || st.Skills[0].Source != "" || st.Skills[0].Version != "1.0.0" ||
		len(st.Skills[0].Digest) != 64 || len(st.Skills[1].Files) != 2 || st.Skills[1].Files[1].Bytes != len("P1 means missing data.\n") {
		t.Fatalf("skills %+v", st.Skills)
	}
}

func TestSkillProblems(t *testing.T) {
	for _, c := range []struct{ name, skills, want string }{
		{"missing file", "    - {path: skills/none}\n", "skill none: file skills/none/SKILL.md is missing"},
		{"bad name", "    - {path: skills/my_skill}\n", `the name "my_skill" is not lower-case letters`},
		{"twice", "    - {path: skills/a}\n    - {name: a, path: skills/b}\n", "skill a is named twice"},
		{"outside the package", "    - {path: ../x}\n", "is not a folder of the package"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := example(t)
			replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n"+c.skills)
			m["skills/a/SKILL.md"] = &fstest.MapFile{Data: []byte("a")}
			m["skills/b/SKILL.md"] = &fstest.MapFile{Data: []byte("b")}
			_, problems := pkg.Load(m)
			if problems == nil || !strings.Contains(problems.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, problems)
			}
		})
	}
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n    - {path: skills/big}\n")
	m["skills/big/SKILL.md"] = &fstest.MapFile{Data: []byte(strings.Repeat("x", pkg.MaxKnowledgeBytes+1))}
	if _, problems := pkg.Load(m); problems == nil || !strings.Contains(problems.Error(), "skill big 256 KiB") {
		t.Fatalf("a skill over the limit: %v", problems)
	}
}

// A skill of a skill source is fetched at publication: the package keeps a reference in its place.
func TestSkillRef(t *testing.T) {
	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n    - {path: skills/a}\n    - {source: team, path: skills/req-review, version: v0.4.0}\n")
	m["skills/a/SKILL.md"] = &fstest.MapFile{Data: []byte("a")}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	if len(p.SkillRefs) != 1 || p.SkillRefs[0].Index != 1 || p.SkillRefs[0].Name != "req-review" || p.SkillRefs[0].Files[0] != "SKILL.md" {
		t.Fatalf("refs %+v", p.SkillRefs)
	}
	ps := pkg.AddSkills(p, []pkg.SkillFiles{{Index: 1, Name: "req-review", Source: "team", Files: []pkg.SkillFile{{Path: "SKILL.md", Text: "review"}}}})
	if ps != nil || len(p.SkillFiles) != 2 || p.SkillFiles[1].Name != "req-review" {
		t.Fatalf("added %+v %v", p.SkillFiles, ps)
	}
	if ps := pkg.AddSkills(p, []pkg.SkillFiles{{Index: 2, Name: "big", Files: []pkg.SkillFile{{Path: "SKILL.md", Text: strings.Repeat("x", pkg.MaxKnowledgeBytes)}}}}); ps == nil {
		t.Fatal("a fetched skill over the limit must be a problem")
	}
}

// The owner's version of a skill comes from metadata.version of its SKILL.md, apart from the version of
// the package; one that is not a string is a warning, not a failure.
func TestSkillOwnerVersion(t *testing.T) {
	for _, c := range []struct{ name, md, version, warn string }{
		{"string", "---\nname: review\nmetadata:\n  version: \"0.4.0\"\n---\nCheck.\n", "0.4.0", ""},
		{"plain", "---\nmetadata:\n  version: v1.2-rc\n---\n", "v1.2-rc", ""},
		{"crlf", "---\r\nmetadata:\r\n  version: 2.0.0\r\n---\r\nx", "2.0.0", ""},
		{"no front matter", "Check every requirement.\n", "", ""},
		{"no version", "---\nname: review\n---\n", "", ""},
		{"a number", "---\nmetadata:\n  version: 1.0\n---\n", "", "metadata.version in SKILL.md is not a string"},
		{"broken", "---\nmetadata: [\n---\n", "", "SKILL.md front matter:"},
		{"not closed", "---\nmetadata:\n  version: 1\n", "", "no closing ---"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v, w := pkg.SkillOwnerVersion([]byte(c.md))
			if v != c.version || (c.warn == "") != (w == "") || !strings.Contains(w, c.warn) {
				t.Fatalf("version %q, warning %q", v, w)
			}
		})
	}

	m := example(t)
	replace(m, "agent.yml", "  memory: none\n", "  memory: none\n  skills:\n    - {path: skills/review}\n    - {path: skills/tone}\n    - {path: skills/odd}\n")
	m["skills/review/SKILL.md"] = &fstest.MapFile{Data: []byte("---\nmetadata:\n  version: 0.4.0\n---\nCheck.\n")}
	m["skills/tone/SKILL.md"] = &fstest.MapFile{Data: []byte("Answer politely.\n")}
	m["skills/odd/SKILL.md"] = &fstest.MapFile{Data: []byte("---\nmetadata:\n  version: 1.0\n---\nx\n")}
	p, problems := pkg.Load(m)
	if problems != nil {
		t.Fatal(problems)
	}
	if !strings.Contains(p.Warnings.Error(), "skill odd: metadata.version in SKILL.md is not a string") {
		t.Fatalf("warnings %v", p.Warnings)
	}
	stored, err := pkg.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	for _, s := range st.Skills {
		got[s.Name] = [2]string{s.OwnerVersion, s.Version}
	}
	if got["review"] != [2]string{"0.4.0", "1.0.0"} || got["tone"] != [2]string{"", "1.0.0"} || got["odd"] != [2]string{"", "1.0.0"} {
		t.Fatalf("skills %v", got)
	}
	if !strings.Contains(string(stored), `"owner_version":"0.4.0"`) || strings.Count(string(stored), "owner_version") != 1 {
		t.Fatalf("stored %s", stored)
	}
}
