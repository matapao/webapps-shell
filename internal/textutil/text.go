// Package textutil handles the short text shown in activity and tool summaries.
package textutil

import (
	"strings"
	"unicode/utf8"
)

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
