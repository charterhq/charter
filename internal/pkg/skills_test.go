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
