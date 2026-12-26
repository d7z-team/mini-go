package bytecode

import (
	"bytes"
	"encoding/json"
)

// CanonicalJSON expands an already validated artifact for diagnostics.
// Use EncodeJSON to produce a loadable package.
func CanonicalJSON(a *Artifact) ([]byte, error) {
	return encodeCanonicalValue(a)
}

// MarshalPayload encodes an instruction payload with the artifact's string policy.
func MarshalPayload(value any) (json.RawMessage, error) {
	data, err := encodeCanonicalValue(value)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func encodeCanonicalValue(value any) ([]byte, error) {
	if data, err, ok := encodeFixedJSON(value); ok {
		return data, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
