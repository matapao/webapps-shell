// Package textutil handles the short text shown in activity and tool summaries.
package textutil

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	basicPhrase = regexp.MustCompile(`(?i)\b(?:basic\s+)+[^\s",]+`)
	plainWord   = regexp.MustCompile(`^[A-Za-z][a-z]{0,29}$`)
)

// RedactBasic hides standalone Basic credentials without hiding ordinary
// phrases like "a basic timer". Even a plain word can encode user:password.
// Callers separately protect explicit authorization fields of any format.
func RedactBasic(text string) string {
	return basicPhrase.ReplaceAllStringFunc(text, func(phrase string) string {
		word := strings.TrimRight(strings.TrimSpace(phrase[len("Basic"):]), ".!?;)'")
		if plainWord.MatchString(word) {
			raw, _ := base64.RawStdEncoding.DecodeString(word)
			if !bytes.ContainsRune(raw, ':') {
				return phrase
			}
		}
		return "[redacted]"
	})
}

// Clip keeps at most n bytes of s, then marks any omission with an ellipsis.
// Never split a UTF-8 character.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:max(0, n)] + "…"
}

// FirstLine drops surrounding whitespace and returns the first line.
func FirstLine(s string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return first
}
