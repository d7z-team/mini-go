package bytecode

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func TestBinaryConstantsOwnDecodedBytes(t *testing.T) {
	artifact := NewArtifact("example/constants", "constants")
	artifact.Constants = []Constant{{ID: "answer", Type: testType("Int64"), Value: json.RawMessage(`42`)}}
	raw, err := encodeBinaryArtifact(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeBinaryArtifact(raw)
	if err != nil {
		t.Fatal(err)
	}
	clear(raw)
	if string(decoded.Constants[0].Value) != "42" {
		t.Fatal("constant retained the input buffer")
	}
}

func TestBinaryPackageSectionBoundaries(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	raw, err := encodeBinaryArtifact(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func([]byte){
		func(data []byte) { binary.LittleEndian.PutUint32(data[8:], 99) },
		func(data []byte) { binary.LittleEndian.PutUint32(data[12:], ^uint32(0)) },
	} {
		changed := bytes.Clone(raw)
		mutate(changed)
		if _, err := decodeBinaryArtifact(changed); err == nil {
			t.Fatal("accepted invalid section directory")
		}
	}
}

func TestPackagePayloadUsesUnescapedBase64(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	payload, err := EncodeJSON(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePackage(payload, DefaultValidationLimits()); err != nil {
		t.Fatalf("canonical package rejected: %v", err)
	}
	escaped := append([]byte(`"\u0054`), payload[2:]...)
	if _, err := DecodePackage(escaped, DefaultValidationLimits()); err == nil {
		t.Fatal("accepted an escaped package string")
	}
}

func FuzzBinaryPackageRoundTrip(f *testing.F) {
	artifact := NewArtifact("example/seed", "seed")
	seed, err := encodeBinaryArtifact(&artifact)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	f.Add([]byte(packageBinaryMagic))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		artifact, err := decodeBinaryArtifact(data)
		if err != nil {
			return
		}
		pkg, err := FreezePackage(artifact)
		if err != nil {
			return
		}
		restored, err := DecodePackage(pkg.Encoded(), DefaultValidationLimits())
		if err != nil || restored.Hash() != pkg.Hash() {
			t.Fatalf("valid binary package lost its identity: %v", err)
		}
		editable := restored.Copy()
		editable.Module.Path = "changed"
		if restored.Module().Path != artifact.Module.Path {
			t.Fatal("editable copy changed package")
		}
	})
}
