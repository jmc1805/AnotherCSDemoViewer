package assets

import (
	"errors"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

func asExit[T error](err error, target *T) bool { return errors.As(err, target) }

// Python's re module is Unicode-aware for str patterns: \d is any decimal
// digit (Unicode category Nd) and \s any Unicode whitespace, where Go's \d and
// \s are ASCII-only. The patterns in this package spell the Python classes
// out so a filename like "skillgroup٣.svg" routes the way it does in Python
// (found by the cross-language routing test, Phase 5).
const (
	pyDigit = `\p{Nd}`
	pySpace = `[\t\n\v\f\r \x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]`
)

// pyIntDigits is int(s) for a string of Unicode decimal digits.
func pyIntDigits(s string) (int64, bool) {
	var n int64
	for _, r := range s {
		d, ok := pyval.DigitValue(r)
		if !ok {
			return 0, false
		}
		n = n*10 + int64(d)
		if n > 1<<53 {
			return 0, false
		}
	}
	return n, s != ""
}

// pyIsDigit is str.isdigit().
func pyIsDigit(s string) bool { return pyval.IsDigit(s) }
