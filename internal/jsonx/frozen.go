package jsonx

import (
	// This is the only encoding/json (v1) import in the repository, and it is
	// intentionally isolated here. v1's encoder is frozen by Go's compatibility
	// promise, which is what persisted digests need across upgrades.
	jsonv1 "encoding/json"
)

// MarshalFrozenV1 encodes v with the v1 JSON encoder.
//
// Use it only for values whose bytes are a durable, cross-version contract
// (currently the sharedConfigDigest / masterConfigDigest). Do not use it for new output: normal
// encoding goes through Marshal/MarshalIndent, which use v2 with deterministic
// ordering.
func MarshalFrozenV1(v any) ([]byte, error) {
	return jsonv1.Marshal(v)
}
