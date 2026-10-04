package query

import "github.com/cs2viewer/demoinfocs/internal/pyval"

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// MarshalJSON writes every key _f() creates, None included - Python's
// field_registry() copies the whole dict, so an entry with no help text
// still carries "help": null.
func (f FieldInfo) MarshalJSON() ([]byte, error) {
	var values any
	if f.Values != nil {
		values = f.Values
	}
	return pyval.Marshal(struct {
		Label       string `json:"label"`
		Type        string `json:"type"`
		Group       string `json:"group"`
		Values      any    `json:"values"`
		RequiresCap any    `json:"requires_cap"`
		Help        any    `json:"help"`
	}{f.Label, f.Type, f.Group, values, nullIfEmpty(f.RequiresCap), nullIfEmpty(f.Help)})
}

// MarshalJSON writes the subject/opponent fields as null when empty -
// Python's None, which internal/analysis/moments holds as "" (see that
// package's json.go for how the fields were identified).
func (r PublicRow) MarshalJSON() ([]byte, error) {
	type plain PublicRow
	return pyval.Marshal(struct {
		plain
		Player    any `json:"player"`
		Side      any `json:"side"`
		Other     any `json:"other"`
		OtherSide any `json:"other_side"`
	}{plain(r), nullIfEmpty(r.Player), nullIfEmpty(r.Side), nullIfEmpty(r.Other), nullIfEmpty(r.OtherSide)})
}
