package runtime

import (
	"encoding/json"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestOptionalOperationsIntersectBackendProgramAndInstance(t *testing.T) {
	images := make(map[int]ir.ExecutionImage)
	decoder := openExecutionVectors(t)
	for decoder.More() {
		var vector struct {
			Name         string          `json:"name"`
			Optimization int             `json:"optimization"`
			Image        json.RawMessage `json:"image"`
		}
		if err := decoder.Decode(&vector); err != nil {
			t.Fatal(err)
		}
		if vector.Name == "stdlib_asm_dispatch" {
			var image ir.ExecutionImage
			if err := json.Unmarshal(vector.Image, &image); err != nil {
				t.Fatal(err)
			}
			images[vector.Optimization] = image
		}
	}
	if len(images) != 3 {
		t.Fatal("missing assembly optimization levels")
	}
	originalFind, originalSHA := intrinsicImplementations["bytes.find"], intrinsicImplementations["sha256.compress"]
	t.Cleanup(func() {
		intrinsicImplementations["bytes.find"], intrinsicImplementations["sha256.compress"] = originalFind, originalSHA
	})
	want := [...]int64{17, 2, 66, 41}
	for implemented := 0; implemented < 4; implemented++ {
		intrinsicImplementations["bytes.find"], intrinsicImplementations["sha256.compress"] = originalFind, originalSHA
		if implemented&1 == 0 {
			delete(intrinsicImplementations, "bytes.find")
		}
		if implemented&2 == 0 {
			delete(intrinsicImplementations, "sha256.compress")
		}
		for level := 0; level < 3; level++ {
			for programDisabled := 0; programDisabled < 4; programDisabled++ {
				names := []string{}
				if programDisabled&1 != 0 {
					names = append(names, "find_byte")
				}
				if programDisabled&2 != 0 {
					names = append(names, "sha256_compress")
				}
				policy, err := ir.ParseExtensions(names)
				if err != nil {
					t.Fatal(err)
				}
				program, err := LoadExecutionImageWithOptions(images[level], LoadOptions{DisabledExtensions: policy})
				if err != nil {
					t.Fatal(err)
				}
				for _, instanceDisabled := range []int{0, 3} {
					instancePolicy := ir.Extensions{}
					if instanceDisabled == 3 {
						instancePolicy, _ = ir.ParseExtensions([]string{"find_byte", "sha256_compress"})
					}
					instance, err := program.Instantiate(t.Context(), InstanceOptions{DisabledExtensions: instancePolicy})
					if err != nil {
						t.Fatal(err)
					}
					result, callErr := instance.Call(t.Context(), "default")
					if callErr != nil {
						_ = instance.Close()
						t.Fatal(callErr)
					}
					value, ok := result.Values[0].Int64()
					if !ok || value != want[implemented&^(programDisabled|instanceDisabled)] {
						_ = instance.Close()
						t.Fatalf("backend=%d program=%d instance=%d O%d: %d", implemented, programDisabled, instanceDisabled, level, value)
					}
					patch, err := LoadExecutionImage(images[(level+1)%3])
					if err != nil {
						_ = instance.Close()
						t.Fatal(err)
					}
					plan, err := instance.PreparePatch(t.Context(), patch)
					if err == nil {
						_, err = instance.ApplyPatch(plan)
					}
					if err == nil {
						result, err = instance.Call(t.Context(), "default")
					}
					closeErr := instance.Close()
					if err != nil || closeErr != nil {
						t.Fatalf("patch=%v close=%v", err, closeErr)
					}
					value, ok = result.Values[0].Int64()
					if !ok || value != want[implemented&^instanceDisabled] {
						t.Fatalf("patch policy: got %d", value)
					}
				}
			}
		}
	}
}
