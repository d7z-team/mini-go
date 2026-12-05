package rpc

import (
	"crypto/sha256"
	"unicode/utf8"
)

// Schema is an immutable binding codec. Type identities are prepared once at
// BIND and each value carries a small type slot on the wire.
type Schema struct {
	types    []string
	slots    map[string]uint64
	limits   Limits
	identity [32]byte
}

// NewSchema prepares the immutable vocabulary used by a binding codec.
func NewSchema(types []string, limits Limits) (*Schema, error) {
	limits = normalizeLimits(limits)
	if len(types) > limits.MaxMethods {
		return nil, StatusError{Code: CodeResourceExhausted, Message: "RPC schema type limit exceeded"}
	}
	schema := &Schema{types: append([]string(nil), types...), limits: limits}
	var identity wireEncoder
	for _, typ := range types {
		identity.String(typ)
	}
	schema.identity = sha256.Sum256(identity.data)
	if len(types) == 0 {
		return schema, nil
	}
	schema.slots = make(map[string]uint64, len(types))
	for i, typ := range types {
		if typ == "" || !utf8.ValidString(typ) {
			return nil, StatusError{Code: CodeInvalidArgument, Message: "RPC schema type is empty"}
		}
		if _, ok := schema.slots[typ]; ok {
			return nil, StatusError{Code: CodeInvalidArgument, Message: "duplicate RPC schema type"}
		}
		schema.slots[typ] = uint64(i)
	}
	return schema, nil
}

// Encode writes one complete canonical payload using the bound type slots.
func (s *Schema) Encode(values []Value) ([]byte, error) {
	return encodeValues(values, s.limits, s.slots)
}

// Decode validates one complete payload using the bound type slots.
func (s *Schema) Decode(payload []byte) ([]Value, error) {
	return decodeValues(payload, s.limits, s.types)
}
