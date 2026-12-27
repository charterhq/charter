package integration

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// plainAnswer says whether a field of the answer is one value: neither a list nor records.
func (f SystemFunction) plainAnswer(field string) bool {
	a, ok := f.Answer[field]
	return ok && !a.List && a.Fields == nil
}

// PlainAnswers are the fields of the answer that are one value, sorted: what a change after it may take.
func (f SystemFunction) PlainAnswers() []string {
	var out []string
	for n := range f.Answer {
		if f.plainAnswer(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// CheckLater says why an argument of a change may not take a value of the answer of a change before it, "" – it may.
// whole: the value is the argument itself, not a piece of its text. Who gets a message never comes from an answer, and
// what is changed only when the change before made it in the same system: an answer is words of others.
func CheckLater(to *System, function, arg string, whole bool, from *System, source, field string) string {
	f, ok := to.Functions[function]
	src, known := from.Functions[source]
	switch name := source + "." + field; {
	case !known || !src.plainAnswer(field):
		return "the answer of " + from.Name + "." + source + " has no value " + field + " an integrations file or the package names"
	case src.Effect != EffectChange:
		return from.Name + "." + source + " changes nothing: it is no step"
	case ok && f.Recipient != nil && f.Recipient.Arg == arg:
		return arg + " of " + function + " says who gets the message: it never comes from an answer"
	case slices.Contains(f.ClosedArgs, arg):
		return "the argument " + arg + " of " + function + " is closed in this installation"
	case ok && slices.Contains(f.Target, arg) && (!whole || to.Name != from.Name || src.Creates != field):
		return arg + " of " + function + " says what is changed: it comes only from what the same system has just created, and " + name + " is not marked so (creates)"
	}
	return ""
}

// maxLater bounds a value one change gives to another, in runes.
const maxLater = 500

// LaterValue is the value of a field in the answer of a change, as text; "" – there is none that could go into another
// change: it is missing, long, not plain or has a character that is no text.
func (f SystemFunction) LaterValue(answer []byte, field string) (value any, text string) {
	if !f.plainAnswer(field) {
		return nil, ""
	}
	if f.Request != nil { // the core picked the fields already
		m, _ := AnswerOf(answer).(map[string]any)
		value = m[field]
	} else {
		value, _ = Find(answer, f.Answer[field].Path)
	}
	if n, ok := value.(float64); ok && (n != float64(int64(n)) || n >= 1<<53 || n <= -(1<<53)) {
		return nil, "" // a fraction is no id, and a larger number has lost its last digits
	}
	text = plainValue(value)
	if text == "" || utf8.RuneCountInString(text) > maxLater || !utf8.ValidString(text) || strings.ContainsFunc(text, notText) {
		return nil, ""
	}
	return value, text
}

// notText is a character that is not seen, breaks a line or turns the text around.
func notText(r rune) bool {
	return r < 0x20 || r >= 0x7f && r < 0xa0 || r == 0x2028 || r == 0x2029 || r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0xfeff
}

// NamesThing says whether a value may say what is changed: it goes into the path of a request.
func NamesThing(text string) bool {
	return !strings.ContainsAny(text, "/\\ ?#%") && !strings.Contains(text, "..")
}
