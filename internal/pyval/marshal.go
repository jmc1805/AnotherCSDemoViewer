package pyval

import (
	"encoding"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Marshal encodes a Go value (structs with json tags included) the way
// encoding/json does - same field names, omitempty, embedded-struct
// flattening, nil slices as null, sorted map keys - with one difference: a
// float64 is written the way Python writes a float ("524.0", never "524").
//
// Why it exists (found in Phase 4): the Python server reads the caches the
// Go server writes (.moments.json, .overwatch.json, .utility.json) and vice
// versa, and encoding/json drops the ".0" from every integral float, so a
// value Python had always seen as 524.0 came back as the int 524 - which a
// template then prints as "524". Every float field in the Go analysis
// structs is a Python float in the original, so writing them Python's way
// keeps the int/float distinction intact in both directions.
//
// Separators follow json.dump's defaults (", " and ": ") and strings are
// ensure_ascii, as json.dump writes them.
func Marshal(v any) ([]byte, error) {
	var b strings.Builder
	if err := encodeValue(&b, reflect.ValueOf(v)); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

var (
	jsonMarshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshalerType = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	numberType        = reflect.TypeOf(json.Number(""))
)

func encodeValue(b *strings.Builder, v reflect.Value) error {
	if !v.IsValid() {
		b.WriteString("null")
		return nil
	}
	if v.Type() == numberType {
		s := v.String()
		if s == "" {
			s = "0"
		}
		b.WriteString(s)
		return nil
	}
	if v.Type().Implements(jsonMarshalerType) {
		if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface || v.Kind() == reflect.Map || v.Kind() == reflect.Slice) && v.IsNil() {
			b.WriteString("null")
			return nil
		}
		raw, err := v.Interface().(json.Marshaler).MarshalJSON()
		if err != nil {
			return err
		}
		b.Write(raw)
		return nil
	}
	if v.Kind() != reflect.Pointer && v.CanAddr() && v.Addr().Type().Implements(jsonMarshalerType) {
		return encodeValue(b, v.Addr())
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		return encodeValue(b, v.Elem())
	case reflect.Bool:
		if v.Bool() {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		b.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		switch {
		case math.IsNaN(f):
			b.WriteString("NaN")
		case math.IsInf(f, 1):
			b.WriteString("Infinity")
		case math.IsInf(f, -1):
			b.WriteString("-Infinity")
		default:
			b.WriteString(FloatRepr(f))
		}
	case reflect.String:
		writeJSONString(b, v.String(), true)
	case reflect.Slice:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		fallthrough
	case reflect.Array:
		b.WriteByte('[')
		for i := 0; i < v.Len(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := encodeValue(b, v.Index(i)); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case reflect.Map:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		type kv struct {
			key string
			val reflect.Value
		}
		var entries []kv
		iter := v.MapRange()
		for iter.Next() {
			k, err := mapKeyString(iter.Key())
			if err != nil {
				return err
			}
			entries = append(entries, kv{k, iter.Value()})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
		b.WriteByte('{')
		for i, e := range entries {
			if i > 0 {
				b.WriteString(", ")
			}
			writeJSONString(b, e.key, true)
			b.WriteString(": ")
			if err := encodeValue(b, e.val); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case reflect.Struct:
		b.WriteByte('{')
		first := true
		for _, f := range cachedFields(v.Type()) {
			fv, ok := fieldByIndex(v, f.index)
			if !ok {
				continue
			}
			if f.omitEmpty && isEmptyValue(fv) {
				continue
			}
			if !first {
				b.WriteString(", ")
			}
			first = false
			writeJSONString(b, f.name, true)
			b.WriteString(": ")
			if f.quoted {
				var inner strings.Builder
				if err := encodeValue(&inner, fv); err != nil {
					return err
				}
				writeJSONString(b, inner.String(), true)
				continue
			}
			if err := encodeValue(b, fv); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("pyval.Marshal: unsupported type %s", v.Type())
	}
	return nil
}

func mapKeyString(k reflect.Value) (string, error) {
	if k.Kind() == reflect.String {
		return k.String(), nil
	}
	if k.Type().Implements(textMarshalerType) {
		raw, err := k.Interface().(encoding.TextMarshaler).MarshalText()
		return string(raw), err
	}
	switch k.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(k.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(k.Uint(), 10), nil
	}
	return "", fmt.Errorf("pyval.Marshal: unsupported map key type %s", k.Type())
}

type structField struct {
	name      string
	index     []int
	omitEmpty bool
	quoted    bool
}

var fieldCache sync.Map // reflect.Type -> []structField

// cachedFields lists a struct's JSON fields with encoding/json's rules:
// exported fields only, `json:"-"` skipped, anonymous structs flattened
// (the shallower field wins a name collision).
func cachedFields(t reflect.Type) []structField {
	if f, ok := fieldCache.Load(t); ok {
		return f.([]structField)
	}
	var fields []structField
	seen := map[string]int{} // name -> depth
	var walk func(t reflect.Type, index []int, depth int)
	walk = func(t reflect.Type, index []int, depth int) {
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			tag := sf.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			idx := append(append([]int(nil), index...), i)
			ft := sf.Type
			if sf.Anonymous && name == "" {
				if ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft, idx, depth+1)
					continue
				}
			}
			if !sf.IsExported() {
				continue
			}
			if name == "" {
				name = sf.Name
			}
			if d, ok := seen[name]; ok && d <= depth {
				continue
			}
			seen[name] = depth
			fields = append(fields, structField{
				name:      name,
				index:     idx,
				omitEmpty: strings.Contains(","+opts+",", ",omitempty,"),
				quoted:    strings.Contains(","+opts+",", ",string,"),
			})
		}
	}
	walk(t, nil, 0)
	// A deeper duplicate registered before a shallower one must go.
	final := fields[:0]
	for _, f := range fields {
		if seen[f.name] == len(f.index)-1 {
			final = append(final, f)
		}
	}
	fieldCache.Store(t, final)
	return final
}

func fieldByIndex(v reflect.Value, index []int) (reflect.Value, bool) {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, false
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v, true
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}
