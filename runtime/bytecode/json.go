package bytecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// EncodeJSON returns the canonical JSON string carrying a binary package.
// CanonicalJSON provides the expanded object representation for diagnostics.
func EncodeJSON(a *Artifact) ([]byte, error) {
	data, _, err := EncodeJSONAndHash(a)
	return data, err
}

func DecodeJSON(data []byte) (Artifact, error) {
	return ReadJSON(bytes.NewReader(data))
}

func ReadJSON(r io.Reader) (Artifact, error) {
	artifact, err := readJSON(r)
	if err != nil {
		return Artifact{}, err
	}
	if err := ValidateArtifact(&artifact); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

// ReadJSONWithLimits decodes and validates an untrusted artifact once using
// the caller's resource limits.
func ReadJSONWithLimits(r io.Reader, limits ValidationLimits) (Artifact, error) {
	artifact, err := readJSON(r)
	if err != nil {
		return Artifact{}, err
	}
	if err := ValidateArtifactWithLimits(&artifact, limits); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

func readJSON(r io.Reader) (Artifact, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Artifact{}, err
	}
	data = bytes.TrimSpace(data)
	if len(data) != 0 && data[0] == '"' {
		return decodePackagePayload(data)
	}
	var artifact Artifact
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&artifact); err != nil {
		return Artifact{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Artifact{}, errors.New("unexpected trailing JSON value")
		}
		return Artifact{}, err
	}
	return artifact, nil
}
