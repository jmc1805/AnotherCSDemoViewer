package jinja

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cs2viewer/demoinfocs/internal/pyval"
)

func builtinFilters() map[string]Filter {
	f := map[string]Filter{
		"length":     filterLength,
		"count":      filterLength,
		"lower":      strFilter(pyval.Lower),
		"upper":      strFilter(pyval.Upper),
		"capitalize": strFilter(pyval.Capitalize),
		"trim":       strFilter(strings.TrimSpace),
		"title":      strFilter(pyTitle),
		"join":       filterJoin,
		"format":     filterFormat,
		"urlencode":  filterURLEncode,
		"tojson":     filterToJSON,
		"default":    filterDefault,
		"d":          filterDefault,
		"e":          filterEscape,
		"escape":     filterEscape,
		"safe": func(v any, _ []any, _ *pyval.Dict) (any, error) {
			if m, ok := v.(Markup); ok {
				return m, nil
			}
			return Markup(pyval.Str(v)), nil
		},
		"string": func(v any, _ []any, _ *pyval.Dict) (any, error) {
			if m, ok := v.(Markup); ok {
				return m, nil
			}
			return pyval.Str(v), nil
		},
		"int":     filterInt,
		"float":   filterFloat,
		"round":   filterRound,
		"abs":     filterAbs,
		"first":   filterFirst,
		"last":    filterLast,
		"list":    func(v any, _ []any, _ *pyval.Dict) (any, error) { return iterate(v) },
		"replace": filterReplace,
	}
	return f
}

// strFilter wraps a string function with Jinja's soft_str (Undefined -> "",
// None -> "None").
func strFilter(fn func(string) string) Filter {
	return func(v any, _ []any, _ *pyval.Dict) (any, error) {
		return fn(pyval.Str(v)), nil
	}
}

func pyTitle(s string) string {
	var b strings.Builder
	prevLetter := false
	for _, r := range s {
		isLetter := strings.ToUpper(string(r)) != strings.ToLower(string(r))
		if isLetter && !prevLetter {
			b.WriteString(strings.ToUpper(string(r)))
		} else {
			b.WriteString(strings.ToLower(string(r)))
		}
		prevLetter = isLetter
	}
	return b.String()
}

func filterLength(v any, _ []any, _ *pyval.Dict) (any, error) {
	switch x := v.(type) {
	case Undefined:
		return int64(0), nil
	case string:
		return int64(utf8.RuneCountInString(x)), nil
	case Markup:
		return int64(utf8.RuneCountInString(string(x))), nil
	case *pyval.Dict:
		return int64(x.Len()), nil
	case map[string]any:
		return int64(len(x)), nil
	}
	if items, ok := asList(v); ok {
		return int64(len(items)), nil
	}
	return nil, fmt.Errorf("TypeError: object of type %s has no len()", typeName(v))
}

// filterJoin follows sync_do_join under autoescape: items are str()'d, the
// result is a plain string (escaped on output) unless an item is Markup.
func filterJoin(v any, args []any, _ *pyval.Dict) (any, error) {
	sep := ""
	if len(args) > 0 {
		sep = pyval.Str(args[0])
	}
	items, err := iterate(v)
	if err != nil {
		return nil, err
	}
	parts := make([]string, len(items))
	anyMarkup := false
	for i, it := range items {
		if m, ok := it.(Markup); ok {
			anyMarkup = true
			parts[i] = string(m)
			continue
		}
		parts[i] = pyval.Str(it)
	}
	if anyMarkup {
		for i, it := range items {
			if _, ok := it.(Markup); !ok {
				parts[i] = Escape(parts[i])
			}
		}
		if _, ok := args0(args).(Markup); !ok {
			sep = Escape(sep)
		}
		return Markup(strings.Join(parts, sep)), nil
	}
	return strings.Join(parts, sep), nil
}

func args0(args []any) any {
	if len(args) == 0 {
		return nil
	}
	return args[0]
}

func filterFormat(v any, args []any, kwargs *pyval.Dict) (any, error) {
	if len(args) > 0 && kwargs.Len() > 0 {
		return nil, fmt.Errorf("FilterArgumentError: can't handle positional and keyword arguments at the same time")
	}
	return pyval.PercentFormat(pyval.Str(v), formatArgs(args))
}

// formatArgs unwraps Markup. Undefined passes through untouched: '%s' of it
// is "" (its PyStr), and every numeric conversion of it fails inside
// PercentFormat, as float(Undefined) raises UndefinedError in Python.
func formatArgs(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		if m, ok := a.(Markup); ok {
			out[i] = string(m)
			continue
		}
		out[i] = a
	}
	return out
}

func filterURLEncode(v any, _ []any, _ *pyval.Dict) (any, error) {
	switch x := v.(type) {
	case string:
		return urlQuote(x, "/"), nil
	case Markup:
		return urlQuote(string(x), "/"), nil
	case *pyval.Dict:
		var parts []string
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			parts = append(parts, qsQuote(k)+"="+qsQuote(pyval.Str(val)))
		}
		return strings.Join(parts, "&"), nil
	case Undefined:
		return "", nil
	}
	if items, ok := asList(v); ok {
		var parts []string
		for _, it := range items {
			pair, ok := asList(it)
			if !ok || len(pair) != 2 {
				return nil, fmt.Errorf("TypeError: urlencode expects (key, value) pairs")
			}
			parts = append(parts, qsQuote(pyval.Str(pair[0]))+"="+qsQuote(pyval.Str(pair[1])))
		}
		return strings.Join(parts, "&"), nil
	}
	return urlQuote(pyval.Str(v), "/"), nil
}

func qsQuote(s string) string {
	return strings.ReplaceAll(urlQuote(s, ""), "%20", "+")
}

// urlQuote is urllib.parse.quote_from_bytes: ASCII letters, digits and
// "_.-~" are never quoted, plus whatever is in safe; everything else is
// %XX on its UTF-8 bytes.
func urlQuote(s, safe string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' || strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// URLQuote exposes urllib.parse.quote(s, safe) for the web layer's url_for.
func URLQuote(s, safe string) string { return urlQuote(s, safe) }

// filterToJSON is the tojson filter: pyval.FlaskTemplate JSON (sorted keys,
// ensure_ascii, json.dumps' default separators) with <, >, & and ' turned
// into \u escapes, marked safe.
func filterToJSON(v any, _ []any, _ *pyval.Dict) (any, error) {
	if u, ok := v.(Undefined); ok {
		return nil, fmt.Errorf("TypeError: Object of type Undefined is not JSON serializable (%v)", u.err())
	}
	s, err := pyval.Dumps(unwrapMarkup(v), pyval.FlaskTemplate)
	if err != nil {
		return nil, err
	}
	s = htmlSafeJSON.Replace(s)
	return Markup(s), nil
}

// htmlSafeJSON is jinja2.utils.htmlsafe_json_dumps' substitution. The
// escapes are assembled from parts so no tool or editor can ever collapse
// the six-character sequence back into the character it stands for.
var htmlSafeJSON = strings.NewReplacer(
	"<", jsonUnicodeEscape("003c"),
	">", jsonUnicodeEscape("003e"),
	"&", jsonUnicodeEscape("0026"),
	"'", jsonUnicodeEscape("0027"),
)

func jsonUnicodeEscape(hex string) string { return "\\" + "u" + hex }

func unwrapMarkup(v any) any {
	if m, ok := v.(Markup); ok {
		return string(m)
	}
	return v
}

func filterDefault(v any, args []any, _ *pyval.Dict) (any, error) {
	def := any("")
	if len(args) > 0 {
		def = args[0]
	}
	boolean := len(args) > 1 && truthy(args[1])
	if _, ok := v.(Undefined); ok || (boolean && !truthy(v)) {
		return def, nil
	}
	return v, nil
}

func filterEscape(v any, _ []any, _ *pyval.Dict) (any, error) {
	if m, ok := v.(Markup); ok {
		return m, nil
	}
	if _, ok := v.(Undefined); ok {
		return Markup(""), nil
	}
	return Markup(Escape(pyval.Str(v))), nil
}

func filterInt(v any, args []any, _ *pyval.Dict) (any, error) {
	def := int64(0)
	if len(args) > 0 {
		if d, ok := asInt(args[0]); ok {
			def = d
		}
	}
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f), nil
		}
		return def, nil
	case float64:
		return int64(x), nil
	}
	if i, ok := asInt(v); ok {
		return i, nil
	}
	return def, nil
}

func filterFloat(v any, args []any, _ *pyval.Dict) (any, error) {
	def := 0.0
	if len(args) > 0 {
		if d, ok := asNumber(args[0]); ok {
			def = d
		}
	}
	if s, ok := v.(string); ok {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return f, nil
		}
		return def, nil
	}
	if f, ok := asNumber(v); ok {
		return f, nil
	}
	return def, nil
}

func filterRound(v any, args []any, kwargs *pyval.Dict) (any, error) {
	prec := int64(0)
	if len(args) > 0 {
		prec, _ = asInt(args[0])
	} else if p, ok := kwargs.Get("precision"); ok {
		prec, _ = asInt(p)
	}
	method := "common"
	if len(args) > 1 {
		method = pyval.Str(args[1])
	} else if m, ok := kwargs.Get("method"); ok {
		method = pyval.Str(m)
	}
	f, ok := asNumber(v)
	if !ok {
		return nil, fmt.Errorf("TypeError: round expects a number")
	}
	switch method {
	case "common":
		return pyval.Round(f, int(prec)), nil
	case "ceil", "floor":
		mult := math.Pow(10, float64(prec))
		if method == "ceil" {
			return math.Ceil(f*mult) / mult, nil
		}
		return math.Floor(f*mult) / mult, nil
	}
	return nil, fmt.Errorf("FilterArgumentError: method must be common, ceil or floor")
}

func filterAbs(v any, _ []any, _ *pyval.Dict) (any, error) {
	if i, ok := pyval.AsInt(v); ok {
		if i < 0 {
			return -i, nil
		}
		return i, nil
	}
	if f, ok := v.(float64); ok {
		return math.Abs(f), nil
	}
	return nil, fmt.Errorf("TypeError: bad operand type for abs(): %s", typeName(v))
}

func filterFirst(v any, _ []any, _ *pyval.Dict) (any, error) {
	items, err := iterate(v)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return Undefined{Hint: "first item of an empty sequence"}, nil
	}
	return items[0], nil
}

func filterLast(v any, _ []any, _ *pyval.Dict) (any, error) {
	items, err := iterate(v)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return Undefined{Hint: "last item of an empty sequence"}, nil
	}
	return items[len(items)-1], nil
}

func filterReplace(v any, args []any, _ *pyval.Dict) (any, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("TypeError: replace expects old and new")
	}
	n := -1
	if len(args) > 2 {
		if c, ok := asInt(args[2]); ok {
			n = int(c)
		}
	}
	return strings.Replace(pyval.Str(v), pyval.Str(args[0]), pyval.Str(args[1]), n), nil
}
