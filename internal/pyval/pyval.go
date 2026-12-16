// Package pyval implements the value model and text formats the templates
// (internal/jinja) and the stored/served JSON use: Python's rules for how a
// float prints, how round() rounds, what `'%.1f' % x` produces and how
// json.dumps writes. Each of these differs from Go's defaults:
//
//	value        this package            Go default
//	80.0         str -> "80.0"           strconv 'g' -> "80"
//	1e16         repr -> "1e+16"         same, but 1e15 -> "1e+15" vs "1000000000000000.0"
//	round(2.5)   2 (half-even)           math.Round -> 3
//	{"b":1,"a"}  sorted keys             encoding/json sorts map keys, not struct fields
//	non-ASCII    escaped (ensure_ascii)  raw UTF-8
//
// VALUE MODEL. A value here is one of: nil (None), bool, int (any Go
// integer type), float64, string, []any (list), *Dict (insertion-ordered
// dict), or map[string]any (a dict whose order nobody reads). The int vs
// float distinction matters - `{{ p.adr }}` renders "0" for an int zero and
// "0.0" for a float one - so builders of template data must pick the type
// deliberately, not whichever is convenient.
package pyval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ── Dict ─────────────────────────────────────────────────────────────────

// Dict is an insertion-ordered string-keyed map - Python's dict. Order
// matters wherever a template iterates `.items()`.
type Dict struct {
	keys []string
	m    map[string]any
}

// NewDict builds a Dict from alternating key, value arguments.
func NewDict(kv ...any) *Dict {
	d := &Dict{m: make(map[string]any, len(kv)/2)}
	for i := 0; i+1 < len(kv); i += 2 {
		d.Set(kv[i].(string), kv[i+1])
	}
	return d
}

// Set assigns k, appending it to the key order when new.
func (d *Dict) Set(k string, v any) {
	if d.m == nil {
		d.m = map[string]any{}
	}
	if _, ok := d.m[k]; !ok {
		d.keys = append(d.keys, k)
	}
	d.m[k] = v
}

// Get returns the value for k.
func (d *Dict) Get(k string) (any, bool) {
	if d == nil {
		return nil, false
	}
	v, ok := d.m[k]
	return v, ok
}

// GetOr returns the value for k, or def when absent - dict.get(k, def).
func (d *Dict) GetOr(k string, def any) any {
	if v, ok := d.Get(k); ok {
		return v
	}
	return def
}

// Delete removes k (a no-op when absent) - dict.pop(k, None).
func (d *Dict) Delete(k string) {
	if d == nil {
		return
	}
	if _, ok := d.m[k]; !ok {
		return
	}
	delete(d.m, k)
	for i, key := range d.keys {
		if key == k {
			d.keys = append(d.keys[:i], d.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in insertion order.
func (d *Dict) Keys() []string {
	if d == nil {
		return nil
	}
	return append([]string(nil), d.keys...)
}

// Len is len(d).
func (d *Dict) Len() int {
	if d == nil {
		return 0
	}
	return len(d.keys)
}

// Copy is dict(d) - a shallow copy.
func (d *Dict) Copy() *Dict {
	out := &Dict{m: make(map[string]any, d.Len())}
	for _, k := range d.Keys() {
		out.Set(k, d.m[k])
	}
	return out
}

// MarshalJSON writes the dict in the response-body format (FlaskCompact):
// sorted keys, ensure_ascii, compact separators.
func (d *Dict) MarshalJSON() ([]byte, error) {
	s, err := Dumps(d, FlaskCompact)
	return []byte(s), err
}

// ── Numbers ──────────────────────────────────────────────────────────────

// FloatRepr is Python's repr(float)/str(float): the shortest round-tripping
// digits, fixed notation for exponents in [-4, 16), a trailing ".0" on an
// integral value, and "inf"/"nan" spelled Python's way.
func FloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	sci := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±XX
	mant, expStr, _ := strings.Cut(sci, "e")
	exp, _ := strconv.Atoi(expStr)
	if exp < -4 || exp >= 16 {
		// Python pads the exponent to two digits, as Go's 'e' does.
		return mant + "e" + expStr
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".") {
		s += ".0"
	}
	return s
}

// Round is Python's round(x, ndigits) for a float: the correctly rounded
// decimal of the EXACT binary value (so round(2.675, 2) == 2.67, because
// 2.675 is stored as 2.67499999...), ties to even. strconv's fixed-precision
// formatting has exactly those semantics.
func Round(x float64, ndigits int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	if ndigits < 0 {
		p := math.Pow(10, float64(-ndigits))
		return RoundHalfEven(x/p) * p
	}
	s := strconv.FormatFloat(x, 'f', ndigits, 64)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return x
	}
	if v == 0 && math.Signbit(x) {
		return math.Copysign(0, -1)
	}
	return v
}

// RoundHalfEven is the float result of Python's round(x) with no ndigits.
func RoundHalfEven(x float64) float64 {
	return math.RoundToEven(x)
}

// RoundInt is Python's round(x) with no ndigits: an int, ties to even.
func RoundInt(x float64) int {
	return int(math.RoundToEven(x))
}

// ── str() ────────────────────────────────────────────────────────────────

// Str is Python's str() for the value model (a list/dict prints its repr).
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return FloatRepr(x)
	case float32:
		return FloatRepr(float64(x))
	case json.Number:
		if n, ok := NumberValue(x).(float64); ok {
			return FloatRepr(n)
		}
		return x.String()
	}
	if i, ok := AsInt(v); ok {
		return strconv.FormatInt(i, 10)
	}
	if s, ok := v.(PyStringer); ok {
		return s.PyStr()
	}
	switch v.(type) {
	case []any, []string, *Dict, map[string]any:
		return Repr(v)
	}
	return fmt.Sprint(v)
}

// PyStringer lets a type outside the value model (the template engine's
// Undefined and Markup) say what Python's str() of it is.
type PyStringer interface{ PyStr() string }

// Repr is Python's repr() for the value model.
func Repr(v any) string {
	switch x := v.(type) {
	case string:
		return reprString(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = Repr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *Dict:
		parts := make([]string, 0, x.Len())
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			parts = append(parts, reprString(k)+": "+Repr(val))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, reprString(k)+": "+Repr(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		return Repr(items)
	}
	return Str(v)
}

func reprString(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// AsInt reports whether v is a Go integer (NOT a bool - Python's bool is an
// int subclass, but every call site here treats it separately first).
func AsInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return int64(x), true
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		return int64(x), true
	}
	return 0, false
}

// AsFloat converts an int, float or bool to float64.
func AsFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	if i, ok := AsInt(v); ok {
		return float64(i), true
	}
	return 0, false
}

// NumberValue turns a json.Number into what Python's json module would have
// produced: an int when the literal has no fraction or exponent, else a
// float.
func NumberValue(n json.Number) any {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i
		}
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// ── JSON ─────────────────────────────────────────────────────────────────

// DumpOptions are json.dumps' keyword arguments that matter here.
type DumpOptions struct {
	SortKeys    bool
	ItemSep     string
	KeySep      string
	EnsureASCII bool
	Indent      string // "" = no indentation
}

var (
	// FlaskCompact is the format of JSON response bodies: sorted keys,
	// ensure_ascii, compact (",", ":") separators.
	FlaskCompact = DumpOptions{SortKeys: true, ItemSep: ",", KeySep: ":", EnsureASCII: true}
	// FlaskTemplate is what the `tojson` template filter writes: the same,
	// but with json.dumps' default separators (", ", ": ").
	FlaskTemplate = DumpOptions{SortKeys: true, ItemSep: ", ", KeySep: ": ", EnsureASCII: true}
)

// Dumps is json.dumps for the value model. Anything outside the value model
// (a Go struct) is round-tripped through encoding/json first.
func Dumps(v any, o DumpOptions) (string, error) {
	var b strings.Builder
	if err := dump(&b, v, o, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

func dump(b *strings.Builder, v any, o DumpOptions, depth int) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeJSONString(b, x, o.EnsureASCII)
	case float64:
		switch {
		case math.IsNaN(x):
			b.WriteString("NaN")
		case math.IsInf(x, 1):
			b.WriteString("Infinity")
		case math.IsInf(x, -1):
			b.WriteString("-Infinity")
		default:
			b.WriteString(FloatRepr(x))
		}
	case json.Number:
		b.WriteString(x.String())
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep(o))
			}
			newline(b, o, depth+1)
			if err := dump(b, e, o, depth+1); err != nil {
				return err
			}
		}
		newline(b, o, depth)
		b.WriteByte(']')
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		return dump(b, items, o, depth)
	case *Dict:
		keys := x.Keys()
		vals := make(map[string]any, len(keys))
		for _, k := range keys {
			vals[k], _ = x.Get(k)
		}
		return dumpObject(b, keys, vals, o, depth)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys) // no insertion order to keep
		return dumpObject(b, keys, x, o, depth)
	default:
		if i, ok := AsInt(v); ok {
			b.WriteString(strconv.FormatInt(i, 10))
			return nil
		}
		generic, err := ToGeneric(v)
		if err != nil {
			return err
		}
		return dump(b, generic, o, depth)
	}
	return nil
}

func itemSep(o DumpOptions) string {
	if o.Indent != "" {
		return strings.TrimRight(o.ItemSep, " ")
	}
	return o.ItemSep
}

func newline(b *strings.Builder, o DumpOptions, depth int) {
	if o.Indent == "" {
		return
	}
	b.WriteByte('\n')
	b.WriteString(strings.Repeat(o.Indent, depth))
}

func dumpObject(b *strings.Builder, keys []string, vals map[string]any, o DumpOptions, depth int) error {
	if len(keys) == 0 {
		b.WriteString("{}")
		return nil
	}
	if o.SortKeys {
		keys = append([]string(nil), keys...)
		sort.Strings(keys)
	}
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(itemSep(o))
		}
		newline(b, o, depth+1)
		writeJSONString(b, k, o.EnsureASCII)
		b.WriteString(o.KeySep)
		if err := dump(b, vals[k], o, depth+1); err != nil {
			return err
		}
	}
	newline(b, o, depth)
	b.WriteByte('}')
	return nil
}

// writeJSONString matches json.dumps' string encoding: \" \\ \n \r \t \b \f
// by name, other controls as \u00XX, and with ensure_ascii everything
// outside printable ASCII as \uXXXX (astral code points as a surrogate
// pair). Python sorts keys by code point, and so does sort.Strings on
// UTF-8 bytes, so the two orders agree.
func writeJSONString(b *strings.Builder, s string, ensureASCII bool) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch r {
		case '"':
			b.WriteString(`\"`)
			continue
		case '\\':
			b.WriteString(`\\`)
			continue
		case '\n':
			b.WriteString(`\n`)
			continue
		case '\r':
			b.WriteString(`\r`)
			continue
		case '\t':
			b.WriteString(`\t`)
			continue
		case '\b':
			b.WriteString(`\b`)
			continue
		case '\f':
			b.WriteString(`\f`)
			continue
		}
		if r < 0x20 || (ensureASCII && r > 0x7e) {
			if r > 0xffff {
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			} else {
				fmt.Fprintf(b, `\u%04x`, r)
			}
			continue
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
}

// Loads is json.loads into the value model: objects become insertion-
// ordered *Dict, numbers become int64 or float64 by their literal.
func Loads(data []byte) (any, error) {
	data, nonFinite := substituteNonFinite(data)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec, nonFinite, 0)
	if err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("pyval: trailing data after JSON value")
	}
	return v, nil
}

// maxDecodeDepth bounds nesting: each level is a recursive call, and a body of
// a few MB of "[" would otherwise grow the stack until the process dies - a
// fatal error recover() cannot catch. Real documents nest a handful deep.
const maxDecodeDepth = 512

func decodeValue(dec *json.Decoder, nonFinite bool, depth int) (any, error) {
	if depth > maxDecodeDepth {
		return nil, fmt.Errorf("pyval: JSON nested deeper than %d levels", maxDecodeDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			d := NewDict()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				val, err := decodeValue(dec, nonFinite, depth+1)
				if err != nil {
					return nil, err
				}
				d.Set(kt.(string), val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return d, nil
		case '[':
			list := []any{}
			for dec.More() {
				val, err := decodeValue(dec, nonFinite, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, fmt.Errorf("pyval: unexpected delimiter %v", t)
	case json.Number:
		if nonFinite {
			if v, ok := nonFiniteSentinels[string(t)]; ok {
				return v, nil
			}
		}
		return NumberValue(t), nil
	default:
		return t, nil // string, bool, nil
	}
}

// Loads also accepts the literals NaN, Infinity and -Infinity (what Dumps
// writes for non-finite floats); encoding/json does not. They are swapped,
// outside strings, for number literals nothing real writes, and swapped back
// to floats as they are decoded - so a request body carrying Infinity parses
// instead of being rejected whole.
var nonFiniteSentinels = map[string]any{
	"0e+7777777771":  math.NaN(),
	"0e+7777777772":  math.Inf(1),
	"-0e+7777777773": math.Inf(-1),
}

func substituteNonFinite(data []byte) ([]byte, bool) {
	if !bytes.Contains(data, []byte("NaN")) && !bytes.Contains(data, []byte("Infinity")) {
		return data, false
	}
	var out []byte
	changed, inString, escaped := false, false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		rest := data[i:]
		switch {
		case c == '"':
			inString = true
		case bytes.HasPrefix(rest, []byte("-Infinity")):
			out, i, changed = append(out, "-0e+7777777773"...), i+len("-Infinity")-1, true
			continue
		case bytes.HasPrefix(rest, []byte("Infinity")):
			out, i, changed = append(out, "0e+7777777772"...), i+len("Infinity")-1, true
			continue
		case bytes.HasPrefix(rest, []byte("NaN")):
			out, i, changed = append(out, "0e+7777777771"...), i+len("NaN")-1, true
			continue
		}
		out = append(out, c)
	}
	return out, changed
}

// ToGeneric converts any Go value (typically a struct) into the value model
// through encoding/json. Integral numbers come back as int64, so a Go
// float field holding 80.0 comes back as the int 80 - fine for JSON
// responses, whose consumers read numbers by value, but never use it for
// data a template prints.
func ToGeneric(v any) (any, error) {
	raw, err := Marshal(v)
	if err != nil {
		return nil, err
	}
	return Loads(raw)
}

// Truthy is Python's bool(v) for the value model.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case *Dict:
		return x.Len() > 0
	case map[string]any:
		return len(x) > 0
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	}
	if i, ok := AsInt(v); ok {
		return i != 0
	}
	return true
}
