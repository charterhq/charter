package run

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/charterhq/charter/internal/integration"
)

// The catalog with the lists of real servers stays short, when CHARTER_TEST_TOOL_LISTS names a folder with them.
func TestCatalogRealLists(t *testing.T) {
	dir := os.Getenv("CHARTER_TEST_TOOL_LISTS")
	if dir == "" {
		t.Skip("CHARTER_TEST_TOOL_LISTS is not set")
	}
	var all []*integration.System
	for _, n := range []string{"jira", "confluence", "gitlab", "mm"} {
		b, err := os.ReadFile(dir + "/tools-" + n + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var raw []struct {
			Name, Description string
			InputSchema       json.RawMessage
			Annotations       struct{ ReadOnlyHint bool }
		}
		_ = json.Unmarshal(b, &raw)
		var shown []integration.ShownTool
		for _, r := range raw {
			shown = append(shown, integration.ShownTool{Name: r.Name, Description: r.Description, ReadOnly: r.Annotations.ReadOnlyHint, Schema: r.InputSchema})
		}
		all = append(all, (&integration.System{Name: n, Title: n, AnyTool: true}).WithShown(shown))
	}
	text := catalogText(Catalog{Systems: CatalogSystems(all)})
	if n := len([]rune(text)); n > 25000 {
		t.Errorf("the catalog is %d characters", n)
	} else {
		t.Logf("%d characters", n)
	}
}
