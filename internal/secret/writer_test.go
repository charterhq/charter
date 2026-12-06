package secret_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/secret"
)

// The log of the core: a secret in the message, an attribute or an error, raw, JSON-escaped or in base64,
// is masked, a value read later is masked from then on, and every line stays valid JSON.
func TestWriterMasksLog(t *testing.T) {
	const key, later = "canary-0123/4567+89ab=cdef&k", "later-value-0123456789"
	set := secret.NewSet([]string{key})
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(secret.NewWriter(&out, set), nil))
	log.Error("call failed: "+key, "err", errors.New("401 for "+key), "b64", base64.StdEncoding.EncodeToString([]byte(key)))
	set.Put("env:LATER", later)
	log.Info("read", "value", later)
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("not JSON: %s", line)
		}
	}
	for _, f := range []string{key, `canary-0123/4567+89ab=cdef&k`, later} {
		if strings.Contains(out.String(), f) {
			t.Fatalf("the log carries %q: %s", f, out.String())
		}
	}
	if strings.Count(out.String(), secret.Mask) < 4 {
		t.Fatalf("log %s", out.String())
	}
}
