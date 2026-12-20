//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

package ee_test

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A build with the ee tag links the commercial code with the core and its dependencies in one binary.
// The core is ours to license (CLA); a third-party module under the GPL family is not, so none may be
// linked into it.
func TestNoCopyleftDependencyInTheCommercialBuild(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-tags", "ee", "-json", "../cmd/agentd")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	dec := json.NewDecoder(out)
	for {
		var p struct {
			Standard bool
			Module   *struct{ Path, Dir string }
		}
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if p.Standard || p.Module == nil || p.Module.Path == "github.com/charterhq/charter" {
			continue
		}
		dirs[p.Module.Path] = p.Module.Dir
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatal("no third-party modules found: the check reads nothing")
	}
	for mod, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "LICEN[CS]E*"))
		copying, _ := filepath.Glob(filepath.Join(dir, "COPYING*"))
		files = append(files, copying...)
		if len(files) == 0 {
			t.Errorf("%s: no license file to check", mod)
			continue
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			// the title of the license, not its body: the MPL names the GPL as a secondary license
			head := string(b)
			if len(head) > 400 {
				head = head[:400]
			}
			text := strings.ToUpper(head)
			for _, family := range []string{"GNU GENERAL PUBLIC LICENSE", "GNU AFFERO GENERAL PUBLIC LICENSE", "GNU LESSER GENERAL PUBLIC LICENSE"} {
				if strings.Contains(text, family) {
					t.Errorf("%s (%s) is under the %s: it may not be linked with the commercial code", mod, filepath.Base(f), strings.ToLower(family))
				}
			}
		}
	}
}
