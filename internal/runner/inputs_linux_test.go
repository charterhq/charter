package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
)

func input(name string, data []byte) runnerproto.Input {
	sum := sha256.Sum256(data)
	return runnerproto.Input{Name: name, Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Data: data}
}

// The files of a call land in inputs/ of its folder as they came, and the script reads them there; one
// that does not match its hash, or a name that leaves the folder, stops the call (spec 017).
func TestCallInputs(t *testing.T) {
	c := inContainer(t)
	data := []byte(strings.Repeat("я", 300_000))
	run := func(in runnerproto.Input) runnerproto.Frame {
		t.Helper()
		lim := testLimits
		ex := c.Run(tenant.Background(), runnerproto.Frame{T: runnerproto.TStart, Runtime: "python3", Entry: "main.py",
			Files: []runnerproto.File{{Path: "main.py", Data: `import hashlib, json, sys
args = json.load(sys.stdin)
print(hashlib.sha256(open("inputs/cases", "rb").read()).hexdigest())`}},
			Stdin: []byte(`{}`), Limits: &lim, Inputs: []runnerproto.Input{in}})
		if err := c.Clean(); err != nil {
			t.Fatalf("not clean after the call: %v", err)
		}
		return ex
	}
	good := input("cases", data)
	if ex := run(good); ex.Code != 0 || strings.TrimSpace(string(ex.Stdout)) != good.SHA256 {
		t.Fatalf("the script reads the file: code %d, %q %s", ex.Code, ex.Stdout, ex.StderrTail)
	}
	bad := good
	bad.Data = bad.Data[:len(bad.Data)-1]
	for _, in := range []runnerproto.Input{bad, input("../x", data), input("a/b", data)} {
		if ex := run(in); ex.Code != -1 {
			t.Errorf("input %q runs: code %d %s", in.Name, ex.Code, ex.StderrTail)
		}
	}
}
