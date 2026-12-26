package bytecode

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const DefaultInputBytes int64 = 64 << 20

// EncodeJSON validates the artifact and encodes its binary package as a Base64 JSON string.
func EncodeJSON(a *Artifact) ([]byte, error) {
	if err := ValidateArtifact(a); err != nil {
		return nil, err
	}
	return encodePackagePayload(a)
}

// Hash returns the SHA-256 digest of the bytes produced by EncodeJSON.
func Hash(a *Artifact) (string, error) {
	_, hash, err := EncodeJSONAndHash(a)
	return hash, err
}

// HashValidated hashes build data that has already passed validation.
func HashValidated(a *Artifact) (string, error) {
	_, hash, err := EncodeValidatedJSONAndHash(a)
	return hash, err
}

// EncodeJSONAndHash validates and encodes a package with its content digest.
func EncodeJSONAndHash(a *Artifact) ([]byte, string, error) {
	if err := ValidateArtifact(a); err != nil {
		return nil, "", err
	}
	return EncodeValidatedJSONAndHash(a)
}

// EncodeValidatedJSONAndHash encodes a previously validated package with its content digest.
func EncodeValidatedJSONAndHash(a *Artifact) ([]byte, string, error) {
	data, err := encodePackagePayload(a)
	if err != nil {
		return nil, "", err
	}
	return data, sha256Hex(data), nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Only JSON whitespace outside the token is excluded from its identity.
func trimJSONSpace(data []byte) []byte {
	return bytes.Trim(data, " \n\t\r")
}

// DecodeJSON reads a package produced by EncodeJSON with the default limits.
func DecodeJSON(data []byte) (Artifact, error) {
	if int64(len(data)) > DefaultInputBytes {
		return Artifact{}, inputByteLimit(DefaultInputBytes)
	}
	return decodeArtifact(trimJSONSpace(data), DefaultValidationLimits(), nil)
}

// ReadJSON decodes a package from a bounded stream using the default limits.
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
	return decodeArtifact(trimJSONSpace(data), limits, nil)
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

func decodeArtifact(data []byte, limits ValidationLimits, facts *packageFacts) (Artifact, error) {
	artifact, err := decodePackagePayload(data)
	if err != nil {
		return Artifact{}, err
	}
	if err := validateArtifact(&artifact, limits, facts); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}
