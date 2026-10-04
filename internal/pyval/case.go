package pyval

import (
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// Lower is Python's str.lower(): the full Unicode lowercase mapping,
// context-sensitive final sigma included. strings.ToLower is a per-rune
// simple mapping, so it turns "İ" into "i" where Python writes "i̇" (i plus
// U+0307) - found by the parity differ on a real player name on the Players
// and Overwatch pages, which lower-case names into data-name attributes.
func Lower(s string) string {
	return cases.Lower(language.Und).String(s)
}

// Upper is Python's str.upper() ("ß" -> "SS", "ﬁ" -> "FI").
func Upper(s string) string {
	return cases.Upper(language.Und).String(s)
}

// Capitalize is Python's str.capitalize(): the first character title-cased
// (full mapping), the rest lower-cased.
func Capitalize(s string) string {
	if s == "" {
		return s
	}
	first := []rune(s)[0]
	rest := s[len(string(first)):]
	head := cases.Title(language.Und, cases.NoLower).String(string(first))
	if !unicode.IsLetter(first) {
		head = string(first)
	}
	return head + Lower(rest)
}
