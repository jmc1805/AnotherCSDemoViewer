package pyval

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strings"
)

// Reencode reads one JSON value from dec and writes exactly what Python's
// json.dumps(json.loads(text)) would: key order kept, ", " and ": "
// separators, ensure_ascii strings, and number literals normalised the way
// the round trip normalises them (an integer literal stays an int, anything
// with a fraction or exponent becomes a float printed by repr).
//
// It streams token by token, so a 29 MB match document is re-encoded in
// constant memory instead of being materialised as a tree. Used where the Go
// server writes a document the Python server also writes - the processed
// match JSON and its slim cache - so both produce the same bytes (Phase 4:
// the dashboard's size column is computed from the stored file).
//
// dec must have UseNumber set.
func Reencode(dec *json.Decoder, w *bufio.Writer) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return reencodeToken(dec, w, tok)
}

func reencodeToken(dec *json.Decoder, w *bufio.Writer, tok json.Token) error {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			w.WriteByte('{')
			first := true
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				if !first {
					w.WriteString(", ")
				}
				first = false
				writeStringTo(w, kt.(string))
				w.WriteString(": ")
				if err := Reencode(dec, w); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
			w.WriteByte('}')
		case '[':
			w.WriteByte('[')
			first := true
			for dec.More() {
				if !first {
					w.WriteString(", ")
				}
				first = false
				if err := Reencode(dec, w); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
			w.WriteByte(']')
		default:
			return fmt.Errorf("pyval: unexpected %v", t)
		}
	case json.Number:
		w.WriteString(Str(NumberValue(t)))
	case string:
		writeStringTo(w, t)
	case bool:
		if t {
			w.WriteString("true")
		} else {
			w.WriteString("false")
		}
	case nil:
		w.WriteString("null")
	default:
		return fmt.Errorf("pyval: unexpected token %T", tok)
	}
	return nil
}

func writeStringTo(w *bufio.Writer, s string) {
	var b strings.Builder
	writeJSONString(&b, s, true)
	w.WriteString(b.String())
}

// ReencodeObject re-encodes a top-level JSON object like Reencode, but lets
// the caller drop keys (dict.pop) and replace values (decoded into the value
// model, then written back Python-style) as it streams.
func ReencodeObject(dec *json.Decoder, w *bufio.Writer, drop map[string]bool,
	replace map[string]func(v any) (any, error)) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("pyval: document is not a JSON object")
	}
	w.WriteByte('{')
	first := true
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key := kt.(string)
		if drop[key] {
			var discard json.RawMessage
			if err := dec.Decode(&discard); err != nil {
				return err
			}
			continue
		}
		if !first {
			w.WriteString(", ")
		}
		first = false
		writeStringTo(w, key)
		w.WriteString(": ")
		if fn, ok := replace[key]; ok {
			v, err := decodeValue(dec, false)
			if err != nil {
				return err
			}
			if v, err = fn(v); err != nil {
				return err
			}
			text, err := Dumps(v, DumpOptions{ItemSep: ", ", KeySep: ": ", EnsureASCII: true})
			if err != nil {
				return err
			}
			w.WriteString(text)
			continue
		}
		if err := Reencode(dec, w); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	w.WriteByte('}')
	return nil
}
