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
	if err := ValidateLimits(limits); err != nil {
		return nil, err
	}
	limits = normalizeLimits(limits)
	slots, err := indexSchemaTypes(types, limits.MaxMethods)
	if err != nil {
		return nil, err
	}
	var identity wireEncoder
	for _, typ := range types {
		identity.String(typ)
	}
	return &Schema{
		// A nil type table selects inline type names in the decoder.
		types: append([]string(nil), types...), slots: slots, limits: limits,
		identity: sha256.Sum256(identity.data),
	}, nil
}

func indexSchemaTypes(types []string, limit int) (map[string]uint64, error) {
	if len(types) == 0 {
		return nil, nil
	}
	if len(types) > limit {
		return nil, StatusError{Code: CodeResourceExhausted, Message: "RPC schema type limit exceeded"}
	}
	slots := make(map[string]uint64, len(types))
	for i, typ := range types {
		if typ == "" || !utf8.ValidString(typ) {
			return nil, StatusError{Code: CodeInvalidArgument, Message: "invalid RPC schema type"}
		}
		if _, ok := slots[typ]; ok {
			return nil, StatusError{Code: CodeInvalidArgument, Message: "duplicate RPC schema type"}
		}
		slots[typ] = uint64(i)
	}
	return slots, nil
}

// Encode writes one complete canonical payload using the bound type slots.
func (s *Schema) Encode(values []Value) ([]byte, error) {
	return encodeValues(values, s.limits, s.slots)
}

// Decode validates one complete payload using the bound type slots.
func (s *Schema) Decode(payload []byte) ([]Value, error) {
	return decodeValues(payload, s.limits, s.types)
}
