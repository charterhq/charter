// Package secret masks the secrets of the installation in what the journal stores.
package secret

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// Mask replaces a secret.
const Mask = "[masked]"

// minLen is the shortest value that is masked: a shorter one would mask ordinary words.
const minLen = 8

// Masker replaces the secrets of the installation and their encoded forms with [masked].
type Masker struct {
	r *strings.Replacer
}

// New builds a masker of the secrets. Values shorter than 8 characters are skipped.
func New(secrets []string) *Masker {
	seen := map[string]bool{}
	var forms []string
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			forms = append(forms, f)
		}
	}
	for _, s := range secrets {
		if len(s) < minLen {
			continue
		}
		add(s)
		add(jsonEscape(s, true))
		add(jsonEscape(s, false))
		add(url.QueryEscape(s))
		add(url.PathEscape(s))
		for _, f := range base64Forms(s) {
			add(f)
		}
	}
	if len(forms) == 0 {
		return &Masker{}
	}
	// at one place the first matching form wins: overlapping secrets mask the longer one
	slices.SortStableFunc(forms, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, Mask)
	}
	return &Masker{r: strings.NewReplacer(pairs...)}
}

// String returns s with the secrets masked. A nil masker returns s.
func (m *Masker) String(s string) string {
	if m == nil || m.r == nil {
		return s
	}
	return m.r.Replace(s)
}

// JSON returns the document with the secrets masked, still valid JSON when the input is. A nil
// masker returns the input.
func (m *Masker) JSON(doc json.RawMessage) json.RawMessage {
	if m == nil || m.r == nil {
		return doc
	}
	out := json.RawMessage(m.r.Replace(string(doc)))
	if json.Valid(out) || !json.Valid(doc) {
		return out
	}
	// a form matched across the structure of the document: mask string by string
	var v any
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return out
	}
	b, err := json.Marshal(m.walk(v))
	if err != nil {
		return out
	}
	return b
}

func (m *Masker) walk(v any) any {
	switch x := v.(type) {
	case string:
		return m.r.Replace(x)
	case []any:
		for i := range x {
			x[i] = m.walk(x[i])
		}
	case map[string]any:
		y := make(map[string]any, len(x))
		for k, e := range x {
			y[m.r.Replace(k)] = m.walk(e)
		}
		return y
	}
	return v
}

func jsonEscape(s string, html bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	_ = enc.Encode(s)
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(b.String(), "\n"), `"`), `"`)
}

// base64Forms are the parts of the base64 and base64url of a text that come from the secret alone, for
// each of the three places the secret can start at within a group of three bytes.
func base64Forms(s string) []string {
	var forms []string
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for pad := range 3 {
			b := append(make([]byte, pad), s...)
			enc := encoding.EncodeToString(b)
			start := 0
			if pad > 0 {
				start = 4 // the first group mixes the bytes before the secret
			}
			end := len(b) / 3 * 4 // the last partial group mixes the bytes after it
			if end > start {
				forms = append(forms, enc[start:end])
			}
		}
	}
	return forms
}
