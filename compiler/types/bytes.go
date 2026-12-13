package types

import (
	"encoding/base64"
	"encoding/json"
	"errors"
)

// ByteString holds immutable, uninterpreted bytes in type metadata.
type ByteString string

func (b ByteString) Base64() string {
	return base64.StdEncoding.EncodeToString([]byte(b))
}

func decodeByteString(text string) (ByteString, error) {
	if text == "" {
		return "", errors.New("empty byte field in type metadata")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodedLen(len(raw)) != len(text) {
		return "", errors.New("invalid canonical base64 in type metadata")
	}
	return ByteString(raw), nil
}

func (b ByteString) MarshalJSON() ([]byte, error) { return json.Marshal(b.Base64()) }

func (b *ByteString) UnmarshalJSON(data []byte) error {
	var text string
	if len(data) == 0 || data[0] != '"' {
		return errors.New("expected base64 string in type metadata")
	}
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	value, err := decodeByteString(text)
	if err == nil {
		*b = value
	}
	return err
}
