package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/runnerproto"
)

func input(name string, data []byte) runnerproto.Input {
	sum := sha256.Sum256(data)
	return runnerproto.Input{Name: name, Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Data: data}
}

// The files of a call land in tmp/inputs as they came; one that does not match its hash, or a name that
// leaves the folder, stops the call (spec 017).
func TestWriteInputs(t *testing.T) {
	tmp := t.TempDir()
	data := []byte(strings.Repeat("я", 1000))
	if err := writeInputs(tmp, []runnerproto.Input{input("cases", data)}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(tmp, "inputs", "cases"))
	if err != nil || string(got) != string(data) {
		t.Fatalf("file: %v", err)
	}
	bad := input("other", data)
	bad.Data = bad.Data[:len(bad.Data)-1]
	for _, in := range []runnerproto.Input{bad, input("../x", data), input("a/b", data)} {
		if err := writeInputs(t.TempDir(), []runnerproto.Input{in}); err == nil {
			t.Errorf("input %q is written", in.Name)
		}
	}
}
