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
			a.Instructions[desc.Index].Key += "#"
		case 1:
			desc.Index = uint32(len(a.Instructions)) + delta%1024
		case 2:
			op.Mode = uint16(delta)
		case 3:
			// Keep the enclosing block consistent so only the instruction cost is invalid.
			extra := delta % 1024
			op.Cost += extra
			for i, block := range code.Blocks {
				if block.First <= uint32(pc) && uint32(pc) < block.First+block.Count {
					code.Blocks[i].Cost += extra
					break
				}
			}
		case 4:
			a.Instructions[desc.Index].Inputs[0] = a.Instructions[desc.Index].Outputs[0]
		case 5:
			code.Descriptors.OpSet[0].Ops = []string{"missing#op@1"}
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

// Compare overlapping page writes with Go's copy in both directions.
func FuzzInstructionRanges(f *testing.F) {
	set, err := runtime.NewInstructionSet(instructionBindings(&atomic.Int64{})...)
	if err != nil {
		f.Fatal(err)
	}
	var programs [3]*runtime.Program
	for i := range programs {
		programs[i], err = runtime.LoadExecutionImage(instructionImage(f, i))
		if err != nil {
			f.Fatal(err)
		}
	}
	for i, seed := range [][3]byte{{1, 0, 20}, {0, 1, 20}, {4, 4, 0}, {0, 0, 32}} {
		f.Add(seed[0], seed[1], seed[2], byte(i))
	}
	f.Fuzz(func(t *testing.T, d, s, n, level byte) {
		var xs [32]int
		for i := range xs {
			xs[i] = i + 1
		}
		dst, src := int(d)%33, int(s)%33
		count := int(n) % (33 - max(dst, src))
		want := copy(xs[dst:dst+count], xs[src:src+count])
		for i, v := range xs {
			want += (i + 1) * v
		}
		vm, err := programs[level%3].Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set})
		if err != nil {
			t.Fatal(err)
		}
		defer vm.Close()
		out, err := vm.Call(t.Context(), "move", runtime.HostInt("Int", int64(dst)), runtime.HostInt("Int", int64(src)), runtime.HostInt("Int", int64(count)))
		if err != nil {
			t.Fatal(err)
		}
		requireIntegrationInt(t, out.Values[0], int64(want))
	})
}

// Patch between grants while two tasks share writable rows. The old revision
// retains its handlers, the next call observes the target program's policy.
func FuzzInstructionScheduling(f *testing.F) {
	current, err := runtime.LoadExecutionImage(instructionImage(f, 0))
	if err != nil {
		f.Fatal(err)
	}
	image := instructionImage(f, 2)
	var next [2]*runtime.Program
	for i, key := range []string{ops.BumpNSpec.Key, "vm/asm/ops#find_byte@1"} {
		off, err := ir.ParseExtensions([]string{key})
		if err != nil {
			f.Fatal(err)
		}
		next[i], err = runtime.LoadExecutionImageWithOptions(image, runtime.LoadOptions{DisabledExtensions: off})
		if err != nil {
			f.Fatal(err)
		}
	}
	f.Add(uint8(1), uint16(4), false)
	f.Add(uint8(64), uint16(135), true)
	f.Add(uint8(217), uint16(340), false)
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
		for paid := 0; paid < 1+int(stop)%512; {
			state, used, err := ex.PollSteps(1 + int(grant))
			if err != nil || used == 0 {
				t.Fatalf("poll after %d: %s %d %v", paid, state, used, err)
			}
			paid += used
			if state == runtime.ExecutionCompleted {
				cancel = false
				break
			}
		}
		patch, err := vm.PreparePatch(t.Context(), next[stop%2])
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
			// Only the transferred references keep the source values alive across collection.
			requireIntegrationInt(t, result.Values[0], 4145+12+9)
		}
		before := bumps.Load()
		result, err = vm.Call(t.Context(), "shared")
		if err != nil {
			t.Fatal(err)
		}
		requireIntegrationInt(t, result.Values[0], 1+12+9)
		stats, err := vm.RuntimeStats(t.Context())
		if err != nil || stats.ReservedGuestBytes != 0 || stats.ActiveScopes != 0 || stats.RetainedRevisions != 1 || bumps.Load() != before || stats.MajorCollections+stats.MinorCollections == 0 {
			t.Fatalf("revision cleanup: %+v %v", stats, err)
		}
	})
}
