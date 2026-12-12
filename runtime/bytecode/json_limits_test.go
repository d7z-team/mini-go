package bytecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func encodeArtifactWithText(t testing.TB, length int) []byte {
	t.Helper()
	artifact := NewArtifact("example/text", "text")
	artifact.Constants = []Constant{{
		ID: "const.text", Type: testType("String"),
		Value: json.RawMessage(`"` + strings.Repeat("x", length) + `"`),
	}}
	attachTestTypeNodes(&artifact)
	encoded, err := EncodeJSON(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestReadJSONInputBudgetIncludesWhitespaceAndOwnsData(t *testing.T) {
	encoded := encodeArtifactWithText(t, 32)
	input := append(bytes.Clone(encoded), []byte(" \n\t   ")...)
	reader := bytes.NewReader(input)
	if _, err := ReadJSONWithInputLimit(reader, DefaultValidationLimits(), int64(len(encoded))); err == nil || reader.Len() != len(input)-len(encoded)-1 {
		t.Fatalf("first over-budget byte: remaining=%d err=%v", reader.Len(), err)
	} else if issue, ok := ValidationIssueFromError(err); !ok || issue.Code != ValidationLimitExceeded || issue.Path != "input_bytes" {
		t.Fatalf("input diagnostic: %v", err)
	}
	short := io.MultiReader(bytes.NewReader(input[:1]), bytes.NewReader(input[1:]))
	artifact, err := ReadJSONWithInputLimit(short, DefaultValidationLimits(), int64(len(input)))
	if err != nil {
		t.Fatal(err)
	}
	direct, err := DecodeJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	clear(input)
	clear(encoded)
	for _, result := range []Artifact{artifact, direct} {
		if len(result.Constants) != 1 || string(result.Constants[0].Value) != `"`+strings.Repeat("x", 32)+`"` {
			t.Fatalf("decoded artifact retained input storage: %+v", result.Constants)
		}
	}
	failure := errors.New("input interrupted")
	if _, err := ReadJSONWithInputLimit(failingInput{err: failure}, DefaultValidationLimits(), 64); !errors.Is(err, failure) {
		t.Fatalf("reader failure: %v", err)
	}
}

type failingInput struct{ err error }

func (r failingInput) Read([]byte) (int, error) { return 0, r.err }

func TestReadJSONWithLimitsEnforcesConstantBytes(t *testing.T) {
	const textLength = 16
	encoded := encodeArtifactWithText(t, textLength)
	limits := DefaultValidationLimits()
	limits.MaxConstantBytes = textLength + 2
	if _, err := ReadJSONWithLimits(bytes.NewReader(encoded), limits); err != nil {
		t.Fatalf("read at constant byte limit: %v", err)
	}
	limits.MaxConstantBytes--
	decoded, err := ReadJSONWithLimits(bytes.NewReader(encoded), limits)
	issue, ok := ValidationIssueFromError(err)
	if !ok || issue.Code != ValidationLimitExceeded || issue.Path != "constants[0].value_bytes" || len(decoded.Constants) != 0 {
		t.Fatalf("over constant byte limit: constants=%d err=%v", len(decoded.Constants), err)
	}
}

func BenchmarkReadJSONWithLimitsConstantBytes(b *testing.B) {
	const maxText = 32
	for _, size := range []int{maxText, 1024, 4096} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			encoded := encodeArtifactWithText(b, size)
			limits := DefaultValidationLimits()
			limits.MaxConstantBytes = maxText + 2
			wantError := size > maxText
			var reader bytes.Reader
			b.ReportAllocs()
			for b.Loop() {
				reader.Reset(encoded)
				_, err := ReadJSONWithLimits(&reader, limits)
				if (err != nil) != wantError {
					b.Fatalf("read: %v, want error %t", err, wantError)
				}
			}
			b.ReportMetric(float64(len(encoded)-reader.Len()), "input-bytes/read")
		})
	}
}
