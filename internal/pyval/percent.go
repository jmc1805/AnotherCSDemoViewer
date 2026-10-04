package pyval

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// PercentFormat is Python's `format % args` for the conversions the
// templates use ('%.1f', '%.0f', '%d', '%s', '%%') plus the rest of the
// common numeric set, with Python's flags/width/precision. It returns an
// error where Python raises TypeError (e.g. '%.2f' % None), because a
// template that does that must fail the render the same way Flask does.
func PercentFormat(format string, args []any) (string, error) {
	var b strings.Builder
	ai := 0
	next := func() (any, error) {
		if ai >= len(args) {
			return nil, fmt.Errorf("not enough arguments for format string")
		}
		v := args[ai]
		ai++
		return v, nil
	}
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(format) {
			return "", fmt.Errorf("incomplete format")
		}
		if format[i] == '%' {
			b.WriteByte('%')
			continue
		}
		// flags
		var minus, plus, space, zero, alt bool
	flags:
		for ; i < len(format); i++ {
			switch format[i] {
			case '-':
				minus = true
			case '+':
				plus = true
			case ' ':
				space = true
			case '0':
				zero = true
			case '#':
				alt = true
			default:
				break flags
			}
		}
		width := -1
		start := i
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			i++
		}
		if i > start {
			width, _ = strconv.Atoi(format[start:i])
		}
		prec := -1
		if i < len(format) && format[i] == '.' {
			i++
			start = i
			for i < len(format) && format[i] >= '0' && format[i] <= '9' {
				i++
			}
			prec, _ = strconv.Atoi(format[start:i])
		}
		if i >= len(format) {
			return "", fmt.Errorf("incomplete format")
		}
		conv := format[i]
		arg, err := next()
		if err != nil {
			return "", err
		}
		var body string
		numeric := false
		negative := false
		switch conv {
		case 's':
			body = Str(arg)
			if prec >= 0 && len([]rune(body)) > prec {
				body = string([]rune(body)[:prec])
			}
		case 'r':
			body = Repr(arg)
		case 'd', 'i', 'u':
			f, ok := numberArg(arg)
			if !ok {
				return "", fmt.Errorf("%%%c format: a real number is required, not %s", conv, typeName(arg))
			}
			numeric = true
			iv := math.Trunc(f)
			negative = iv < 0
			body = strconv.FormatFloat(math.Abs(iv), 'f', 0, 64)
			if i, ok := AsInt(arg); ok {
				negative = i < 0
				if i < 0 {
					body = strconv.FormatInt(-i, 10)
				} else {
					body = strconv.FormatInt(i, 10)
				}
			}
		case 'f', 'F', 'e', 'E', 'g', 'G':
			f, ok := numberArg(arg)
			if !ok {
				return "", fmt.Errorf("must be real number, not %s", typeName(arg))
			}
			numeric = true
			if prec < 0 {
				prec = 6
			}
			negative = math.Signbit(f) && !math.IsNaN(f)
			body = formatFloatConv(math.Abs(f), conv, prec, alt)
		default:
			return "", fmt.Errorf("unsupported format character %q", conv)
		}
		sign := ""
		if numeric {
			switch {
			case negative:
				sign = "-"
			case plus:
				sign = "+"
			case space:
				sign = " "
			}
		}
		total := len([]rune(body)) + len(sign)
		pad := 0
		if width > total {
			pad = width - total
		}
		switch {
		case minus:
			b.WriteString(sign + body + strings.Repeat(" ", pad))
		case zero && numeric:
			b.WriteString(sign + strings.Repeat("0", pad) + body)
		default:
			b.WriteString(strings.Repeat(" ", pad) + sign + body)
		}
	}
	if ai < len(args) {
		return "", fmt.Errorf("not all arguments converted during string formatting")
	}
	return b.String(), nil
}

func numberArg(v any) (float64, bool) {
	switch v.(type) {
	case nil, string:
		return 0, false
	}
	return AsFloat(v)
}

func formatFloatConv(f float64, conv byte, prec int, alt bool) string {
	if math.IsInf(f, 0) {
		if conv >= 'A' && conv <= 'Z' {
			return "INF"
		}
		return "inf"
	}
	if math.IsNaN(f) {
		if conv >= 'A' && conv <= 'Z' {
			return "NAN"
		}
		return "nan"
	}
	switch conv {
	case 'f', 'F':
		s := strconv.FormatFloat(f, 'f', prec, 64)
		if alt && prec == 0 {
			s += "."
		}
		return s
	case 'e', 'E':
		s := strconv.FormatFloat(f, 'e', prec, 64)
		if conv == 'E' {
			s = strings.ToUpper(s)
		}
		return s
	default: // g, G
		if prec == 0 {
			prec = 1
		}
		s := strconv.FormatFloat(f, 'e', prec-1, 64)
		_, expStr, _ := strings.Cut(s, "e")
		exp, _ := strconv.Atoi(expStr)
		if exp < -4 || exp >= prec {
			if !alt {
				mant, e, _ := strings.Cut(s, "e")
				if strings.Contains(mant, ".") {
					mant = strings.TrimRight(strings.TrimRight(mant, "0"), ".")
				}
				s = mant + "e" + e
			}
		} else {
			s = strconv.FormatFloat(f, 'f', prec-1-exp, 64)
			if !alt && strings.Contains(s, ".") {
				s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
			}
		}
		if conv == 'G' {
			s = strings.ToUpper(s)
		}
		return s
	}
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case string:
		return "str"
	case []any:
		return "list"
	case *Dict, map[string]any:
		return "dict"
	}
	return fmt.Sprintf("%T", v)
}
