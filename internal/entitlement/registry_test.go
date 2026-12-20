package entitlement_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/entitlement"
)

// The registry and the event names are a contract: changing them changes the golden files on purpose
// (UPDATE_GOLDEN=1 rewrites them).
func TestRegistryGolden(t *testing.T) {
	var b strings.Builder
	for _, n := range entitlement.Names() {
		d := n.Def()
		fmt.Fprintf(&b, "%s kind=%s periods=%v pers=%v failure=%s cut=%v\n", d.Name, d.Kind, d.Periods, d.Pers, d.OnFailure, d.CutRunning)
	}
	golden(t, "registry.golden", b.String())
	golden(t, "events.golden", strings.Join(entitlement.Events(), "\n")+"\n")
}

func golden(t *testing.T, file, got string) {
	t.Helper()
	path := filepath.Join("testdata", file)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s changed:\n--- want\n%s--- got\n%s", file, want, got)
	}
}

func TestOpen(t *testing.T) {
	env := func(v string) entitlement.Env {
		return entitlement.Env{Getenv: func(k string) string {
			if k == entitlement.ResolverEnv {
				return v
			}
			return ""
		}}
	}
	for _, v := range []string{"", "oss"} {
		if _, name, err := entitlement.Open(env(v)); err != nil || name != "oss" {
			t.Errorf("Open(%q) = %q, %v", v, name, err)
		}
	}
	if _, _, err := entitlement.Open(env("nope")); err == nil {
		t.Error("an unknown resolver must stop the start")
	}
}

func TestRegisterTwicePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a second registration of a name must panic")
		}
	}()
	entitlement.Register(entitlement.Def{Name: "agents.publish", Kind: entitlement.Switch, OnFailure: entitlement.Allow})
}
