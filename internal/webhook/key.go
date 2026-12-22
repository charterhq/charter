// Package webhook proves who sent an event to a webhook: a key in a header, a signature of the body or
// a secret address. A webhook takes one of them, the one its owner chose (spec 026).
package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Modes of a key.
const (
	ModeHeader    = "header"
	ModeSignature = "signature"
	ModeURL       = "url"
)

const (
	// SecretPrefix starts the name of the secret of a signature in the db backend: wh-<id of the webhook>.
	SecretPrefix = "wh-"
	// signedPrefix starts a secret whose rest is the key in base64 (Standard Webhooks).
	signedPrefix = "whsec_"
	keyPrefix    = "whk_"
	// maxSkew is how far the time of a signature may be from now.
	maxSkew = 5 * time.Minute
	// Bounds of a secret a person enters because the system made it.
	minSecret, maxSecret = 16, 512
)

// Headers of signatures: the common X-Hub-Signature and those of Standard Webhooks.
const (
	hubSignature     = "X-Hub-Signature"
	hubSignature256  = "X-Hub-Signature-256"
	webhookID        = "Webhook-Id"
	webhookTimestamp = "Webhook-Timestamp"
	webhookSignature = "Webhook-Signature"
)

// NewKey makes the key of a mode.
func NewKey(mode string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	if mode == ModeSignature {
		return signedPrefix + base64.StdEncoding.EncodeToString(b)
	}
	return keyPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// CheckSecret checks a secret a person entered for signatures.
func CheckSecret(s string) error {
	if len(s) < minSecret || len(s) > maxSecret || strings.TrimSpace(s) != s {
		return errors.New("a secret is 16 to 512 characters without spaces around it")
	}
	return nil
}

// Hash is what is kept of a key.
func Hash(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// Match says whether key is the one of hash.
func Match(key string, hash []byte) bool {
	return len(hash) == sha256.Size && subtle.ConstantTimeCompare(Hash(key), hash) == 1
}

// FromHeaders finds the key of hash among the headers: systems send it in a header of their own, as it
// is, as a bearer token or as the password of basic auth.
func FromHeaders(h http.Header, hash []byte) (key string, ok bool) {
	for _, vs := range h {
		for _, v := range vs {
			for _, k := range candidates(v) {
				if Match(k, hash) {
					return k, true
				}
			}
		}
	}
	return "", false
}

func candidates(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 4*maxSecret {
		return nil
	}
	scheme, rest, ok := strings.Cut(v, " ")
	switch {
	case ok && strings.EqualFold(scheme, "Bearer"):
		return []string{strings.TrimSpace(rest)}
	case ok && strings.EqualFold(scheme, "Basic"):
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest)); err == nil {
			if _, password, ok := strings.Cut(string(raw), ":"); ok {
				return []string{password}
			}
		}
		return nil
	}
	return []string{v}
}

// Signed says whether the headers carry a signature at all: a request without one is refused before its
// body is read.
func Signed(h http.Header) bool {
	return h.Get(webhookSignature) != "" || h.Get(hubSignature) != "" || h.Get(hubSignature256) != ""
}

// Verify checks the signature of a body, by the headers of Standard Webhooks when they are there, by
// X-Hub-Signature otherwise.
func Verify(h http.Header, secret string, body []byte, now time.Time) bool {
	if sigs := h.Get(webhookSignature); sigs != "" {
		id, ts := h.Get(webhookID), h.Get(webhookTimestamp)
		sec, err := strconv.ParseInt(ts, 10, 64)
		if id == "" || err != nil {
			return false
		}
		if d := now.Sub(time.Unix(sec, 0)); d > maxSkew || d < -maxSkew {
			return false
		}
		key := []byte(secret)
		if rest, ok := strings.CutPrefix(secret, signedPrefix); ok {
			if raw, err := base64.StdEncoding.DecodeString(rest); err == nil {
				key = raw
			}
		}
		want := sign(key, []byte(id+"."+ts+"."), body)
		for _, s := range strings.Fields(sigs) {
			if v, ok := strings.CutPrefix(s, "v1,"); ok {
				if got, err := base64.StdEncoding.DecodeString(v); err == nil && hmac.Equal(got, want) {
					return true
				}
			}
		}
		return false
	}
	for _, name := range []string{hubSignature256, hubSignature} {
		if v, ok := strings.CutPrefix(h.Get(name), "sha256="); ok {
			got, err := hex.DecodeString(v)
			return err == nil && hmac.Equal(got, sign([]byte(secret), body))
		}
	}
	return false
}

func sign(key []byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

const redacted = "[key]"

// Bounds of the headers kept with an event.
const (
	maxHeaders     = 40
	maxHeaderValue = 512
)

// dropped are headers nobody needs to read an event by: credentials and the way through proxies.
var dropped = map[string]bool{"Authorization": true, "Proxy-Authorization": true, "Cookie": true, "X-Real-Ip": true, "Forwarded": true,
	hubSignature: true, hubSignature256: true, webhookSignature: true}

// Clean takes the key out of a request before anything reads it further: out of the body, also as a
// form or JSON may write it, and with every header that carried it.
func Clean(h http.Header, body []byte, key string) (http.Header, []byte) {
	out := http.Header{}
	for name, vs := range h {
		name = http.CanonicalHeaderKey(name)
		if dropped[name] || strings.HasPrefix(name, "X-Forwarded-") || len(vs) == 0 || len(out) >= maxHeaders {
			continue
		}
		v := vs[0]
		if len(v) > maxHeaderValue || key != "" && carries(v, key) {
			continue
		}
		out.Set(name, v)
	}
	if key == "" {
		return out, body
	}
	for _, form := range []string{key, url.QueryEscape(key), base64.StdEncoding.EncodeToString([]byte(key))} {
		body = bytes.ReplaceAll(body, []byte(form), []byte(redacted))
	}
	return out, body
}

func carries(v, key string) bool {
	if strings.Contains(v, key) {
		return true
	}
	for _, k := range candidates(v) {
		if k == key {
			return true
		}
	}
	return false
}
