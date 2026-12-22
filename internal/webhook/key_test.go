package webhook

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

func headers(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestFromHeaders(t *testing.T) {
	key := NewKey(ModeHeader)
	hash := Hash(key)
	for name, h := range map[string]http.Header{
		"own header": headers("X-Some-Token", key),
		"bearer":     headers("Authorization", "bearer "+key),
		"basic":      headers("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("any:"+key))),
	} {
		if got, ok := FromHeaders(h, hash); !ok || got != key {
			t.Errorf("%s: %q %v", name, got, ok)
		}
	}
	for name, h := range map[string]http.Header{
		"none": {}, "another": headers("Authorization", "Bearer "+NewKey(ModeHeader)), "a part": headers("X-Token", key[:20]),
	} {
		if _, ok := FromHeaders(h, hash); ok {
			t.Errorf("%s matched", name)
		}
	}
	if _, ok := FromHeaders(headers("X-Token", ""), nil); ok {
		t.Error("no hash matched")
	}
}

// The vectors: X-Hub-Signature of the documentation of GitHub, Standard Webhooks of its specification.
func TestVerify(t *testing.T) {
	const hubSecret, hubBody = "It's a Secret to Everybody", "Hello, World!"
	const hubSig = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	const stdSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	const stdBody = `{"test": 2432232314}`
	const id, ts, stdSig = "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	at := time.Unix(1614265330, 0)
	std := func(sig string) http.Header {
		return headers("webhook-id", id, "webhook-timestamp", ts, "webhook-signature", sig)
	}
	for _, tc := range []struct {
		name, secret, body string
		h                  http.Header
		now                time.Time
		want               bool
	}{
		{"hub", hubSecret, hubBody, headers("X-Hub-Signature", hubSig), at, true},
		{"hub 256", hubSecret, hubBody, headers("X-Hub-Signature-256", hubSig), at, true},
		{"hub, another body", hubSecret, hubBody + "!", headers("X-Hub-Signature", hubSig), at, false},
		{"hub, another secret", hubSecret + "!", hubBody, headers("X-Hub-Signature", hubSig), at, false},
		{"hub, sha1", hubSecret, hubBody, headers("X-Hub-Signature", "sha1=00"), at, false},
		{"standard", stdSecret, stdBody, std(stdSig), at, true},
		{"standard, one of several", stdSecret, stdBody, std("v1,AAAA v2,x " + stdSig), at, true},
		{"standard, old", stdSecret, stdBody, std(stdSig), at.Add(6 * time.Minute), false},
		{"standard, of the future", stdSecret, stdBody, std(stdSig), at.Add(-6 * time.Minute), false},
		{"standard wins over hub", hubSecret, hubBody, headers("webhook-signature", "v1,AAAA", "X-Hub-Signature", hubSig), at, false},
		{"none", hubSecret, hubBody, http.Header{}, at, false},
	} {
		if got := Verify(tc.h, tc.secret, []byte(tc.body), tc.now); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestClean(t *testing.T) {
	key := NewKey(ModeHeader)
	b64 := base64.StdEncoding.EncodeToString([]byte(key))
	h, body := Clean(headers("X-Token", key, "Authorization", "Basic x", "X-Forwarded-For", "10.0.0.1", "X-Copy", "k="+key, "X-Delivery", "d1"),
		[]byte(`{"a":"`+key+`","b":"`+b64+`"}`), key)
	if len(h) != 1 || h.Get("X-Delivery") != "d1" {
		t.Errorf("headers: %v", h)
	}
	if s := string(body); strings.Contains(s, key) || strings.Contains(s, b64) {
		t.Errorf("body: %s", s)
	}
}
