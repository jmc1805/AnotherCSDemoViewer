package pyval

import (
	"errors"
	"math"
	"strings"
	"unicode"
)

// Python's int(x), for a value that came out of a JSON body. The three
// errors are the exception classes a caller has to tell apart: app.py's
// routes catch (TypeError, ValueError) as a 400, while OverflowError
// (int(float('inf'))) escapes as a 500.
var (
	ErrIntType     = errors.New("TypeError")
	ErrIntValue    = errors.New("ValueError")
	ErrIntOverflow = errors.New("OverflowError")
)

// Int is int(v): bools and ints as themselves, floats truncated toward zero,
// strings parsed the way int(str) parses them (surrounding Unicode
// whitespace, an optional sign, Unicode decimal digits, single underscores
// between digits). A value outside int64 is reported as ErrIntValue - Python
// would return a big int, which nothing here can use as a tick.
func Int(v any) (int64, error) {
	switch x := v.(type) {
	case nil:
		return 0, ErrIntType
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		switch {
		case math.IsNaN(x):
			return 0, ErrIntValue
		case math.IsInf(x, 0):
			return 0, ErrIntOverflow
		}
		t := math.Trunc(x)
		if t < math.MinInt64 || t >= math.MaxInt64 {
			return 0, ErrIntValue
		}
		return int64(t), nil
	case string:
		return intFromString(x)
	}
	if i, ok := AsInt(v); ok {
		return i, nil
	}
	return 0, ErrIntType
}

// isPySpace is Python's str.isspace() for one character - what int(str)
// strips from both ends.
func isPySpace(r rune) bool {
	switch {
	case r == '\t', r == '\n', r == '\v', r == '\f', r == '\r', r == ' ':
		return true
	case r >= 0x1c && r <= 0x1f, r == 0x85, r == 0xa0, r == 0x1680:
		return true
	case r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000:
		return true
	}
	return false
}

func intFromString(s string) (int64, error) {
	s = strings.TrimFunc(s, isPySpace)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return 0, ErrIntValue
	}
	var n uint64
	prevDigit := false
	for _, r := range s {
		if r == '_' {
			if !prevDigit {
				return 0, ErrIntValue
			}
			prevDigit = false
			continue
		}
		d, ok := DigitValue(r)
		if !ok {
			return 0, ErrIntValue
		}
		if n > (math.MaxUint64-uint64(d))/10 {
			return 0, ErrIntValue
		}
		n = n*10 + uint64(d)
		prevDigit = true
	}
	if !prevDigit { // trailing underscore
		return 0, ErrIntValue
	}
	if neg {
		if n > 1<<63 {
			return 0, ErrIntValue
		}
		return -int64(n), nil
	}
	if n > math.MaxInt64 {
		return 0, ErrIntValue
	}
	return int64(n), nil
}

// DigitValue is the value of one Unicode decimal digit (category Nd), which
// Python's int() and re's \d accept. Unicode allocates Nd digits as
// contiguous 0-9 runs, so the value is the offset within the run.
func DigitValue(r rune) (int, bool) {
	if !unicode.Is(unicode.Nd, r) {
		return 0, false
	}
	start := r
	for unicode.Is(unicode.Nd, start-1) {
		start--
	}
	return int((r - start) % 10), true
}

// digitNumericType lists the runes outside Nd whose Unicode Numeric_Type is
// Digit - superscripts, circled and parenthesised digits - which Python's
// str.isdigit() also accepts.
var digitNumericType = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x00b2, 0x00b3, 1}, {0x00b9, 0x00b9, 1}, {0x1369, 0x1371, 1}, {0x19da, 0x19da, 1},
		{0x2070, 0x2070, 1}, {0x2074, 0x2079, 1}, {0x2080, 0x2089, 1}, {0x2460, 0x2468, 1},
		{0x2474, 0x247c, 1}, {0x2488, 0x2490, 1}, {0x24ea, 0x24ea, 1}, {0x24f5, 0x24fd, 1},
		{0x24ff, 0x24ff, 1}, {0x2776, 0x277e, 1}, {0x2780, 0x2788, 1}, {0x278a, 0x2792, 1},
	},
	R32: []unicode.Range32{
		{0x10a40, 0x10a43, 1}, {0x10e60, 0x10e68, 1}, {0x11052, 0x1105a, 1},
		{0x1f100, 0x1f10a, 1},
	},
}

// IsDigit is str.isdigit(): non-empty and every character a digit.
func IsDigit(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Nd, r) && !unicode.Is(digitNumericType, r) {
			return false
		}
	}
	return true
}
