package run

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// HiddenKey replaces a string of a message that looks like a key (spec 019, П13): a key goes only into
// the form of an access, never into a conversation the model and the journal read.
const HiddenKey = "[hidden: this looked like a key – enter keys only in the form of the access]"

var (
	keyCandidate = regexp.MustCompile(`[A-Za-z0-9_\-.+/=:~]{20,}`)
	uuidLike     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	keyPrefixes  = []string{"sk-", "sk_", "pk_", "ghp_", "gho_", "ghs_", "github_pat_", "glpat-", "xoxb-", "xoxp-", "AKIA", "ya29.", "eyJ"}
)

// keyTools are the built-in functions of agents people give keys to.
var keyTools = []string{BuiltinTrial, BuiltinConnect, BuiltinLinks}

// takesKeys says whether messages to the version are hidden from keys: an agent that writes integrations
// (a scenario declares @trial) or asks for connections (@connect), or for keys to read links with (@links), is where an owner would paste one.
func takesKeys(p Package) bool {
	for _, s := range p.Scenarios {
		if slices.ContainsFunc(s.Tools, func(t string) bool { return slices.Contains(keyTools, t) }) {
			return true
		}
	}
	return false
}

// withText is the payload of a message with another text: the payload says once more what the conversation does.
func withText(payload json.RawMessage, text string) json.RawMessage {
	var p map[string]json.RawMessage
	if json.Unmarshal(payload, &p) != nil || p["text"] == nil {
		return payload
	}
	b, err := json.Marshal(text)
	if err != nil {
		return payload
	}
	p["text"] = b
	out, err := json.Marshal(p)
	if err != nil {
		return payload
	}
	return out
}

// hideKeys replaces the strings of text that look like keys: long, without spaces, of several kinds of
// characters and high entropy, or with a prefix keys of known services have. Addresses, ids and hashes of
// one kind of characters stay.
func hideKeys(text string) (string, int) {
	n := 0
	out := keyCandidate.ReplaceAllStringFunc(text, func(s string) string {
		if !looksLikeKey(s) {
			return s
		}
		n++
		return HiddenKey
	})
	return out, n
}

func looksLikeKey(s string) bool {
	if strings.Contains(s, "://") || strings.HasPrefix(s, "/") || uuidLike.MatchString(s) {
		return false
	}
	for _, p := range keyPrefixes {
		if strings.HasPrefix(s, p) && len(s) >= len(p)+16 {
			return true
		}
	}
	var lower, upper, digit bool
	for _, r := range s {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		}
	}
	if !lower || !upper || !digit {
		return false
	}
	return entropy(s) >= 3.5
}

// entropy is the Shannon entropy of s in bits a character.
func entropy(s string) float64 {
	counts := map[rune]int{}
	total := 0
	for _, r := range s {
		counts[r]++
		total++
	}
	var h float64
	for _, c := range counts {
		p := float64(c) / float64(total)
		h -= p * math.Log2(p)
	}
	return h
}
