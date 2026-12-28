// Package tokens estimates how many tokens a text takes. The core knows no tokenizer of a model: the estimate is close
// for words and up to a tenth low for logs, so whoever fills a window by it leaves a margin.
package tokens

import (
	"unicode"
	"unicode/utf8"
)

// Image is what a picture is taken for: models count it by its size, which the core does not read.
const Image = 1_500

// Of estimates the tokens of a text.
func Of(s string) int {
	hundredths := 0
	for _, r := range s {
		hundredths += Rune(r)
	}
	return (hundredths + 99) / 100
}

// Rune is what a character takes, in hundredths of a token.
func Rune(r rune) int {
	switch {
	case r >= 0x2E80: // CJK and what comes after it: about a token each
		return 100
	case r >= utf8.RuneSelf:
		return 30
	case r == ' ' || unicode.IsLetter(r):
		return 25
	default: // digits and signs are cut finely: logs, code, tables
		return 50
	}
}
