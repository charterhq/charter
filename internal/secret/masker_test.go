package secret_test

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/secret"
)

const key = `sk-Live/9f+K "q"&<x>=1 2`

func TestMaskerForms(t *testing.T) {
	m := secret.New([]string{key})
	quoted, _ := json.Marshal(key)
	for name, form := range map[string]string{
		"raw":   key,
		"json":  strings.Trim(string(quoted), `"`),
		"query": url.QueryEscape(key),
		"path":  url.PathEscape(key),
	} {
		got := m.String("before " + form + " after")
		if got != "before [masked] after" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A secret inside base64 of a longer text: wherever it starts, the part of the encoding made only of
// its bytes is masked.
func TestMaskerBase64(t *testing.T) {
	m := secret.New([]string{key})
	for shift := range 3 {
		text := strings.Repeat("a", 10+shift) + key + " tail"
		enc := base64.StdEncoding.EncodeToString([]byte(text))
		got := m.String(enc)
		if !strings.Contains(got, "[masked]") {
			t.Fatalf("shift %d: nothing masked in %q", shift, got)
		}
		// no four characters of the encoding that come from the key alone are left
		start := (10 + shift + 2) / 3 // the first group that starts inside the key
		end := (10 + shift + len(key)) / 3
		for g := start; g < end; g++ {
			chunk := enc[g*4 : g*4+4]
			if strings.Contains(got, chunk) {
				t.Fatalf("shift %d: group %q of the key left in %q", shift, chunk, got)
			}
		}
	}
}

func TestMaskerShortAndOverlap(t *testing.T) {
	m := secret.New([]string{"short7!", "secret-long", "a-secret-long-value", ""})
	if got := m.String("short7! a-secret-long-value secret-long"); got != "short7! [masked] [masked]" {
		t.Fatalf("got %q", got)
	}
}

func TestMaskerNil(t *testing.T) {
	var m *secret.Masker
	if got := m.String(key); got != key {
		t.Fatalf("nil masker changed the text: %q", got)
	}
	raw := json.RawMessage(`{"k":"v"}`)
	if got := m.JSON(raw); string(got) != string(raw) {
		t.Fatalf("nil masker changed JSON: %s", got)
	}
	if got := secret.New(nil).String(key); got != key {
		t.Fatalf("empty masker changed the text: %q", got)
	}
}

func TestMaskerJSON(t *testing.T) {
	// a secret with a quote matches the structure of the document when read raw: the result is still
	// valid JSON and the secret is gone from every string
	m := secret.New([]string{key, `x","y":"z`})
	doc, _ := json.Marshal(map[string]any{"error": "token " + key, "list": []string{key}, "n": 1, "k": `x","y":"z`})
	got := m.JSON(doc)
	if !json.Valid(got) {
		t.Fatalf("invalid JSON: %s", got)
	}
	var v struct {
		Error string   `json:"error"`
		List  []string `json:"list"`
		N     int      `json:"n"`
		K     string   `json:"k"`
	}
	if err := json.Unmarshal(got, &v); err != nil {
		t.Fatal(err)
	}
	if v.Error != "token [masked]" || v.List[0] != "[masked]" || v.N != 1 || v.K != "[masked]" {
		t.Fatalf("got %+v", v)
	}
	if got := m.JSON(json.RawMessage(`{"a":1}`)); string(got) != `{"a":1}` {
		t.Fatalf("JSON without secrets changed: %s", got)
	}
}

func TestSetBase64URLRotationNil(t *testing.T) {
	var none *secret.Set
	if none.String("x") != "x" || string(none.JSON([]byte(`{}`))) != `{}` {
		t.Fatal("a nil set masks nothing")
	}
	none.Add("whatever-0123")
	now := time.Now()
	s := secret.NewSet([]string{"base-value-0123"})
	s.SetClock(func() time.Time { return now })
	s.Put("env:CHARTER_SECRET_X", "first-value-0123")
	for shift := range 3 {
		text := strings.Repeat("a", 10+shift) + "first-value-0123?>>" + " tail"
		enc := base64.URLEncoding.EncodeToString([]byte(text))
		if !strings.Contains(s.String(enc), "[masked]") {
			t.Fatalf("base64url shift %d: %q", shift, s.String(enc))
		}
	}
	s.Put("env:CHARTER_SECRET_X", "second-value-0123")
	if s.String("first-value-0123 second-value-0123 base-value-0123") != "[masked] [masked] [masked]" {
		t.Fatalf("a rotated value is masked for a day: %q", s.String("first-value-0123 second-value-0123"))
	}
	now = now.Add(25 * time.Hour)
	s.Put("env:CHARTER_SECRET_Y", "third-value-0123")
	if s.String("first-value-0123") != "first-value-0123" {
		t.Fatal("after a day the rotated value is gone")
	}
}
