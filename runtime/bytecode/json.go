package bytecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const DefaultInputBytes int64 = 64 << 20

// EncodeJSON returns the canonical JSON string carrying a binary package.
// CanonicalJSON provides the expanded object representation for diagnostics.
func EncodeJSON(a *Artifact) ([]byte, error) {
	data, _, err := EncodeJSONAndHash(a)
	return data, err
}

func DecodeJSON(data []byte) (Artifact, error) {
	if int64(len(data)) > DefaultInputBytes {
		return Artifact{}, inputByteLimit(DefaultInputBytes)
	}
	return decodeAndValidateJSON(data, DefaultValidationLimits())
}

func ReadJSON(r io.Reader) (Artifact, error) {
	return ReadJSONWithLimits(r, DefaultValidationLimits())
}

// ReadJSONWithLimits decodes and validates an untrusted artifact once using
// the caller's resource limits.
func ReadJSONWithLimits(r io.Reader, limits ValidationLimits) (Artifact, error) {
	return ReadJSONWithInputLimit(r, limits, DefaultInputBytes)
}

// ReadJSONWithInputLimit bounds raw bytes, including whitespace, before decoding.
// Zero selects DefaultInputBytes. The decoded artifact also obeys limits.
func ReadJSONWithInputLimit(r io.Reader, limits ValidationLimits, maxBytes int64) (Artifact, error) {
	data, err := readInput(r, maxBytes)
	if err != nil {
		return Artifact{}, err
	}
	return decodeAndValidateJSON(data, limits)
}

// ReadExecutionImage bounds and decodes the JSON envelope. The runtime loader
// validates and prepares the returned package graph separately.
func ReadExecutionImage(r io.Reader, maxBytes int64) (ExecutionImage, error) {
	data, err := readInput(r, maxBytes)
	if err != nil {
		return ExecutionImage{}, err
	}
	var image ExecutionImage
	if err := DecodeWireJSON(data, &image); err != nil {
		return ExecutionImage{}, err
	}
	return image, nil
}

// ReadProgramSymbols bounds and decodes a detached symbol sidecar. Validate it
// against the matching execution image before attaching it to a program.
func ReadProgramSymbols(r io.Reader, maxBytes int64) (ProgramSymbols, error) {
	data, err := readInput(r, maxBytes)
	if err != nil {
		return ProgramSymbols{}, err
	}
	var symbols ProgramSymbols
	if err := DecodeWireJSON(data, &symbols); err != nil {
		return ProgramSymbols{}, err
	}
	return symbols, nil
}

func readInput(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes == 0 {
		maxBytes = DefaultInputBytes
	}
	if r == nil || maxBytes < 0 || uint64(maxBytes) >= uint64(^uint(0)>>1) {
		return nil, errors.New("invalid bytecode reader or input byte limit")
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if int64(len(data)) > maxBytes {
		return nil, inputByteLimit(maxBytes)
	}
	return data, err
}

func inputByteLimit(maxBytes int64) error {
	return newCodedValidationError(ValidationLimitExceeded, "input_bytes", fmt.Errorf("bytecode input byte limit exceeded: max %d", maxBytes))
}

func decodeAndValidateJSON(data []byte, limits ValidationLimits) (Artifact, error) {
	artifact, err := decodeArtifactJSON(data)
	if err != nil {
		return Artifact{}, err
	}
	if err := ValidateArtifactWithLimits(&artifact, limits); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

func decodeArtifactJSON(data []byte) (Artifact, error) {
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
