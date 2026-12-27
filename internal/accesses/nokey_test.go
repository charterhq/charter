package accesses

import (
	"strings"
	"testing"
)

func TestNoKey(t *testing.T) {
	for key, front := range map[string]string{
		"ghp_" + strings.Repeat("a", 36):                                        "ghp_",
		"github_pat_" + strings.Repeat("a", 22) + "_" + strings.Repeat("b", 59): "github_pat_",
		strings.Repeat("a", 40):                                                 "",
		"sk-1":                                                                  "sk-",
		"":                                                                      "",
	} {
		v := noKey(key)
		if !strings.HasPrefix(v, front) || len(v) != max(len(key), len(front)+16) || v == key || v == noKey(key) {
			t.Errorf("%q: %q", key, v)
		}
	}
}
