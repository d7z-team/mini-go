package integrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/d7z-team/mini-go/runtime"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
	ops "github.com/d7z-team/mini-go/testdata/asm/generated"
)

// Recompute both outer hashes so mutations reach the instruction verifier.
func FuzzInstructionImage(f *testing.F) {
	base := instructionImage(f, 2)
	pkg, err := base.Packages[base.Root].Open(ir.DefaultValidationLimits())
	if err != nil {
		f.Fatal(err)
	}
	functions := pkg.Copy().Functions
	fn := slices.IndexFunc(functions, func(fn ir.Function) bool { return fn.ID == "fn.Mixed" })
	if fn < 0 || functions[fn].Code == nil {
		f.Fatal("missing Mixed code")
	}
	pc := slices.IndexFunc(functions[fn].Code.Instructions, func(inst ir.MicroInstruction) bool { return inst.Op == ir.OpExtension })
	if pc < 0 {
		f.Fatal("missing extension in Mixed")
	}
	for i := range 7 {
		f.Add(byte(i), uint32(7))
	}
	f.Fuzz(func(t *testing.T, what byte, delta uint32) {
		a := pkg.Copy()
		code := a.Functions[fn].Code
		op := &code.Instructions[pc]
		desc := &code.Descriptors.Extension[op.Descriptor]
		delta |= 1
		switch what % 7 {
		case 0:
			a.Instructions[desc.Index].Cost ^= delta
		case 1:
			desc.Index = uint32(len(a.Instructions)) + delta%1024
		case 2:
			op.Mode = uint16(delta)
		case 3:
			op.Cost ^= delta
		case 4:
			a.Instructions[desc.Index].Inputs[0].Type = a.Instructions[desc.Index].Outputs[0]
		case 5:
			code.Descriptors.OpSet[0].Ops = []string{ops.SumU32Spec.Key}
		case 6:
			a.Instructions[desc.Index].Fingerprint = strings.Repeat("0", 64)
		}
		data, hash, err := ir.EncodeValidatedJSONAndHash(&a)
		if err != nil {
			t.Fatal(err)
		}
		image := ir.CloneExecutionImage(base)
		image.Packages[base.Root] = ir.PackageArchive{Artifact: data, ArtifactHash: hash}
		image.Hash, err = ir.HashExecutionImage(image)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runtime.LoadExecutionImage(image); err == nil {
			t.Fatalf("accepted variant %d", what%7)
		}
	})
}

// Patch between grants while two tasks share writable rows. The old revision
// retains its handlers, the next call observes the target program's policy.
func FuzzInstructionScheduling(f *testing.F) {
	current, err := runtime.LoadExecutionImage(instructionImage(f, 0))
	if err != nil {
		f.Fatal(err)
	}
	off, err := ir.ParseExtensions([]string{ops.BumpNSpec.Key})
	if err != nil {
		f.Fatal(err)
	}
	next, err := runtime.LoadExecutionImageWithOptions(instructionImage(f, 2), runtime.LoadOptions{DisabledExtensions: off})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(uint8(1), uint16(4), false)
	f.Add(uint8(64), uint16(1220), true)
	f.Add(uint8(217), uint16(1940), false)
	f.Fuzz(func(t *testing.T, grant uint8, stop uint16, cancel bool) {
		var moves, bumps atomic.Int64
		handlers := instructionBindings(&atomic.Int64{})
		for i, b := range handlers {
			switch b.Spec.Key {
			case ops.BumpNSpec.Key:
				handlers[i].Execute = func(frame runtime.OpFrame) { bumps.Add(1); b.Execute(frame) }
			case ops.MoveU32Spec.Key:
				handlers[i].Execute = func(frame runtime.OpFrame) { moves.Add(1); b.Execute(frame) }
			}
		}
		set, err := runtime.NewInstructionSet(handlers...)
		if err != nil {
			t.Fatal(err)
		}
		vm, err := current.Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set, Parallelism: 2, Limits: runtime.Limits{MaxGuestBytes: 12 << 10}})
		if err != nil {
			t.Fatal(err)
		}
		defer vm.Close()
		ex, err := vm.Start("shared")
		if err != nil {
			t.Fatal(err)
		}
		for paid := 0; paid < 1+int(stop)%2800; {
			state, used, err := ex.PollSteps(1 + int(grant))
			if err != nil || used == 0 || state == runtime.ExecutionCompleted {
				t.Fatalf("poll after %d: %s %d %v", paid, state, used, err)
			}
			paid += used
		}
		patch, err := vm.PreparePatch(t.Context(), next)
		if err != nil {
			t.Fatal(err)
		}
		defer patch.Close()
		if _, err := vm.ApplyPatch(patch); err != nil {
			t.Fatal(err)
		}
		if cancel {
			ex.Cancel()
		}
		result, err := ex.Wait(t.Context())
		if cancel {
			if !errors.Is(err, context.Canceled) || bumps.Load() > 16 || moves.Load() > 16 {
				t.Fatalf("cancel: %v, bumps=%d moves=%d", err, bumps.Load(), moves.Load())
			}
		} else {
			if err != nil || bumps.Load() != 16 || moves.Load() != 16 {
				t.Fatalf("old revision: %v, bumps=%d moves=%d", err, bumps.Load(), moves.Load())
			}
			requireIntegrationInt(t, result.Values[0], 4145)
		}
		before := bumps.Load()
		result, err = vm.Call(t.Context(), "shared")
		if err != nil {
			t.Fatal(err)
		}
		requireIntegrationInt(t, result.Values[0], 1)
		stats, err := vm.RuntimeStats(t.Context())
		if err != nil || stats.ReservedGuestBytes != 0 || stats.ActiveScopes != 0 || stats.RetainedRevisions != 1 || bumps.Load() != before || stats.MajorCollections+stats.MinorCollections == 0 {
			t.Fatalf("revision cleanup: %+v %v", stats, err)
		}
	})
}
