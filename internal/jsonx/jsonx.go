package jsonx

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// Options configures Marshal, MarshalIndent, Unmarshal and UnmarshalStrict.
// It is the same type as encoding/json/v2.Options.
type Options = json.Options

// Value is a raw JSON value. It is useful when only part of a document should
// be decoded later.
type Value = jsontext.Value

// SyntacticError describes a JSON grammar error.
type SyntacticError = jsontext.SyntacticError

// SemanticError describes an error converting JSON to/from Go values.
type SemanticError = json.SemanticError

// ErrUnknownName reports a JSON object member that does not match any struct
// field. It is only returned when RejectUnknownMembers or UnmarshalStrict is
// used.
var ErrUnknownName = json.ErrUnknownName

// RejectUnknownMembers makes unmarshaling reject object members that do not
// match a struct field.
func RejectUnknownMembers(v bool) Options {
	return json.RejectUnknownMembers(v)
}

// Marshal encodes v as JSON with deterministic ordering (map keys are sorted).
// Use it for anything that is persisted, hashed, or shown to users.
func Marshal(v any, opts ...Options) ([]byte, error) {
	all := make([]Options, 0, len(opts)+1)
	all = append(all, json.Deterministic(true))
	all = append(all, opts...)
	return json.Marshal(v, all...)
}

// MarshalIndent is Marshal with two-space indentation and no trailing newline
// (callers that write files usually append one themselves).
func MarshalIndent(v any, opts ...Options) ([]byte, error) {
	all := make([]Options, 0, len(opts)+2)
	all = append(all, json.Deterministic(true), jsontext.WithIndent("  "))
	all = append(all, opts...)
	return json.Marshal(v, all...)
}

// Unmarshal decodes exactly one JSON value. Trailing non-whitespace content,
// duplicate member names and invalid UTF-8 are rejected by default; unknown
// members are ignored unless RejectUnknownMembers is passed.
func Unmarshal(data []byte, v any, opts ...Options) error {
	return json.Unmarshal(data, v, opts...)
}

// UnmarshalStrict is Unmarshal with RejectUnknownMembers enabled. Use it for
// versioned schemas where an unknown field means the document came from a
// different producer.
func UnmarshalStrict(data []byte, v any, opts ...Options) error {
	all := make([]Options, 0, len(opts)+1)
	all = append(all, RejectUnknownMembers(true))
	all = append(all, opts...)
	return json.Unmarshal(data, v, all...)
}
