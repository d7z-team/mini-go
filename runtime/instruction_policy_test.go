package runtime

import (
	"fmt"
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestInstructionPoliciesAcrossRevisions(t *testing.T) {
	var images [3]ir.ExecutionImage
	for vector := range executionVectors(t) {
		if vector.Name == "stdlib_asm_dispatch" {
			if vector.Optimization < 0 || vector.Optimization >= len(images) {
				t.Fatalf("unexpected optimization level O%d", vector.Optimization)
			}
			images[vector.Optimization] = vector.decodeImage(t)
		}
	}
	for level, image := range images {
		if image.Root == "" {
			t.Fatalf("missing stdlib_asm_dispatch O%d", level)
		}
	}
	base, err := LoadExecutionImage(images[0])
	if err != nil {
		t.Fatal(err)
	}
	extra, err := NewInstructionSet(InstructionBinding{Spec: standardFindByteSpec, Execute: findByte})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Instantiate(t.Context(), InstanceOptions{Instructions: extra}); err == nil || !strings.Contains(err.Error(), "duplicate instruction") {
		t.Fatalf("conflicting registration: %v", err)
	}

	find, compress := standardFindByteSpec.Key, standardSha256CompressSpec.Key
	// Bit 0 disables find_byte and bit 1 disables sha256_compress.
	var policies [4]ir.Extensions
	for i, keys := range [][]string{nil, {find}, {compress}, {find, compress}} {
		policies[i], err = ir.ParseExtensions(keys)
		if err != nil {
			t.Fatal(err)
		}
	}
	want := [...]int64{41, 66, 2, 17}
	check := func(t *testing.T, vm *Instance, mask int) {
		t.Helper()
		result, err := vm.Call(t.Context(), "default")
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := result.Values[0].Int64(); !ok || got != want[mask] {
			t.Fatalf("got %d, want %d", got, want[mask])
		}
	}
	for level, image := range images {
		next, err := LoadExecutionImage(images[(level+1)%len(images)])
		if err != nil {
			t.Fatal(err)
		}
		for load, policy := range policies {
			program, err := LoadExecutionImageWithOptions(image, LoadOptions{DisabledExtensions: policy})
			if err != nil {
				t.Fatal(err)
			}
			for instance, disabled := range policies {
				t.Run(fmt.Sprintf("O%d/load%d/instance%d", level, load, instance), func(t *testing.T) {
					vm, err := program.Instantiate(t.Context(), InstanceOptions{DisabledExtensions: disabled})
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := vm.Close(); err != nil {
							t.Error(err)
						}
					}()
					check(t, vm, load|instance)
					plan, err := vm.PreparePatch(t.Context(), next)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := vm.ApplyPatch(plan); err != nil {
						t.Fatal(err)
					}
					check(t, vm, instance)
				})
			}
		}
	}
}
