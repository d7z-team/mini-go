package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
)

func TestProfileIdentityUsesSourceSamples(t *testing.T) {
	a := ProfileSample{Module: "app", FunctionID: "fn.Run", Location: hir.Location{File: "main.mgo", Line: 4, Column: 2}, Count: 8}
	b := a
	b.PC = 999
	b.Generation = 3
	b.Count = 2
	first, hash, err := (&Profile{Samples: []ProfileSample{a, b}}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	a.Count = 10
	_, other, err := (&Profile{Samples: []ProfileSample{a}}).Normalize()
	if err != nil || hash != other || !first.hotSites[inlineTarget{"app", "fn.Run"}][a.Location] {
		t.Fatalf("profile identity: %s %s %v", hash, other, err)
	}
	a.Count++
	_, other, err = (&Profile{Samples: []ProfileSample{a}}).Normalize()
	if err != nil || hash == other {
		t.Fatal("different feedback reused identity")
	}
}

func FuzzProfileNormalization(f *testing.F) {
	f.Add(uint64(1), uint64(2), int32(1))
	f.Add(^uint64(0), uint64(1), int32(0))
	f.Fuzz(func(t *testing.T, a, b uint64, line int32) {
		left := ProfileSample{Module: "app", FunctionID: "fn.Run", Location: hir.Location{Line: int(line)}, Count: a}
		right := left
		right.Count = b
		profile := &Profile{Samples: []ProfileSample{left, right}}
		_, first, err := profile.Normalize()
		if profile.Samples[0].Count != a || profile.Samples[1].Count != b {
			t.Fatal("normalization mutated input")
		}
		profile.Samples[0], profile.Samples[1] = right, left
		_, second, retryErr := profile.Normalize()
		if (err == nil) != (retryErr == nil) || err == nil && first != second {
			t.Fatal("order-dependent profile")
		}
	})
}
