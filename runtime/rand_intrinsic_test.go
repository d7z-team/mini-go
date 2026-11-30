package runtime

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"io"
	"testing"
)

type invalidEntropyReader struct {
	n   int
	err error
}

func (reader invalidEntropyReader) Read([]byte) (int, error) {
	return reader.n, reader.err
}

func TestEntropyReadReturnsOnlyTheReportedBytes(t *testing.T) {
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   []byte
		failed bool
	}{
		{"complete", bytes.NewReader([]byte{1, 2, 3, 4}), []byte{1, 2, 3, 4}, false},
		{"short", bytes.NewReader([]byte{1, 2}), []byte{1, 2}, false},
		{"negative", invalidEntropyReader{n: -1}, nil, true},
		{"oversized", invalidEntropyReader{n: 5}, nil, true},
		{"no progress", invalidEntropyReader{}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := readEntropy(t.Context(), test.reader, 4)
			if !bytes.Equal(result.Payload, test.want) || (result.Err != nil) != test.failed {
				t.Fatalf("read = %v, %v", result.Payload, result.Err)
			}
		})
	}
}

func TestInstanceEntropyDefaultsAndSurvivesPatch(t *testing.T) {
	program := patchTestProgram(t, patchGlobalArtifact(1), "entropy")
	defaultInstance, err := program.Instantiate(context.Background(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if defaultInstance.vm.entropy != cryptorand.Reader {
		t.Fatal("default entropy source is not crypto/rand.Reader")
	}
	cleanupTestInstance(t, defaultInstance)

	entropy := bytes.NewReader([]byte{1, 2, 3, 4})
	instance, err := program.Instantiate(context.Background(), InstanceOptions{Entropy: entropy})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	plan, err := instance.PreparePatch(context.Background(), patchTestProgram(t, patchGlobalArtifact(2), "entropy-patched"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.ApplyPatch(plan); err != nil {
		t.Fatal(err)
	}
	if instance.vm.entropy != entropy {
		t.Fatal("patch replaced the injected entropy source")
	}
}
