package integrations_test

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/extension"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
	"github.com/d7z-team/mini-go/stdlib"
	ops "github.com/d7z-team/mini-go/testdata/asm/generated"
)

func instructionImage(t testing.TB, level int) bytecode.ExecutionImage {
	t.Helper()
	file, err := os.Open(fmt.Sprintf("../testdata/asm/o%d.json", level))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	image, err := bytecode.ReadExecutionImage(file, 1<<24)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func instructionBindings(n *atomic.Int64) []runtime.InstructionBinding {
	return []runtime.InstructionBinding{
		{Spec: ops.RelaySpec, Execute: func(f runtime.OpFrame) {
			dst, src := f.View(0), f.View(1)
			dst.CopyFrom(0, src, 0)
			if !dst.Field(1).Same(0, src.Field(1), 0) || dst.Field(3).IsNil(0) || !dst.Field(3).SameDynamicType(0, src.Field(3), 0) {
				panic("lost channel identity or typed nil")
			}
			for i := range 5 {
				f.SetFrom(i, src.Field(i), 0)
			}
		}},
		{Spec: ops.InspectSpec, Execute: func(f runtime.OpFrame) {
			v := f.View(1)
			v.SetBits(0, v.Bits(0)+f.View(0).Bits(0)+f.View(2).Bits(0)*f.Bits(3))
			f.SetComplex(0, f.View(5).Complex(0)+complex(float64(math.Float32frombits(uint32(f.Bits(4)))), 0))
			f.CopyResult(1, 2)
		}},
		{Spec: ops.SumU32Spec, Execute: func(f runtime.OpFrame) {
			n.Add(1)
			v := f.View(0)
			var total uint64
			for i := range v.Len() {
				total += uint64(v.Uint32(i))
			}
			f.SetBits(0, total)
		}},
		{Spec: ops.BumpNSpec, Execute: func(f runtime.OpFrame) {
			col := f.View(0).Field(ops.BumpNFieldRowsN)
			for i := range col.Len() {
				col.SetUint32(i, col.Uint32(i)+uint32(f.Bits(1)))
			}
		}},
		{Spec: ops.ReplaceByteSpec, Execute: func(f runtime.OpFrame) {
			buf := f.Bytes(0)
			if cap(buf) != len(buf) {
				panic("uncapped byte view")
			}
			var count uint64
			for i, b := range buf {
				if b == byte(f.Bits(1)) {
					buf[i] = byte(f.Bits(2))
					count++
				}
			}
			f.SetBits(0, count)
		}},
		{Spec: ops.MulWideSpec, Execute: func(f runtime.OpFrame) {
			hi, lo := bits.Mul64(f.Bits(0), f.Bits(1))
			f.SetBits(0, hi)
			f.SetBits(1, lo)
		}},
		{Spec: ops.RotateLeftSpec, Execute: func(f runtime.OpFrame) { f.SetBits(0, bits.RotateLeft64(f.Bits(0), int(f.Bits(1)))) }},
		{Spec: ops.MoveU32Spec, Execute: func(f runtime.OpFrame) {
			dst, src := f.View(0), f.View(1)
			for i := range src.Len() {
				dst.CopyFrom(i, src, i)
			}
			f.SetBits(0, uint64(src.Len()))
		}},
		{Spec: ops.TransferSpec, Execute: func(f runtime.OpFrame) {
			dst, src := f.View(0), f.View(1)
			for _, field := range []int{ops.TransferFieldDstV, ops.TransferFieldDstP} {
				if !dst.Field(field).IsNil(0) || src.Field(field).IsNil(0) {
					panic("unexpected reference state")
				}
				dst.Field(field).CopyFrom(0, src.Field(field), 0)
			}
		}},
		{Spec: ops.PeekSpec, Execute: func(f runtime.OpFrame) { f.SetBits(0, 4) }},
		{Spec: ops.OffsetSpec, Execute: func(f runtime.OpFrame) { f.SetBits(0, f.Bits(0)) }},
	}
}

func TestInstructionLibrary(t *testing.T) {
	var entered atomic.Int64
	set := extension.Set{{Instructions: func() ([]runtime.InstructionBinding, error) { return instructionBindings(&entered), nil }}}
	bindings, err := set.Instructions()
	if err != nil {
		t.Fatal(err)
	}
	off, err := bytecode.ParseExtensions([]string{ops.SumU32Spec.Key})
	if err != nil {
		t.Fatal(err)
	}
	for level := 0; level <= 2; level++ {
		image := instructionImage(t, level)
		for _, policy := range []struct {
			name     string
			load     runtime.LoadOptions
			instance runtime.InstanceOptions
		}{
			{"enabled", runtime.LoadOptions{}, runtime.InstanceOptions{Instructions: bindings}},
			{"missing", runtime.LoadOptions{}, runtime.InstanceOptions{}},
			{"instance disabled", runtime.LoadOptions{}, runtime.InstanceOptions{Instructions: bindings, DisabledExtensions: off}},
			{"load disabled", runtime.LoadOptions{DisabledExtensions: off}, runtime.InstanceOptions{Instructions: bindings}},
		} {
			p, err := runtime.LoadExecutionImageWithOptions(image, policy.load)
			if err != nil {
				t.Fatal(err)
			}
			vm, err := p.Instantiate(t.Context(), policy.instance)
			if err != nil {
				t.Fatal(err)
			}
			entered.Store(0)
			result, err := vm.Call(t.Context(), "main")
			if err != nil {
				t.Fatal(err)
			}
			want, calls := int64(6), int64(0)
			if policy.name == "enabled" {
				want, calls = 106, 1
			}
			requireIntegrationInt(t, result.Values[0], want)
			if entered.Load() != calls {
				t.Fatalf("handler entered %d times", entered.Load())
			}
			query, err := vm.Call(t.Context(), "available")
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := query.Values[0].Bool(); !ok || got != (policy.name == "enabled") {
				t.Fatalf("O%d %s: available = %v", level, policy.name, got)
			}
			for entry, value := range map[string]int64{"mixed": 58, "references": 34, "values": 271, "relay": 30} {
				out, err := vm.Call(t.Context(), entry)
				if err != nil {
					t.Fatalf("O%d %s: %v", level, entry, err)
				}
				if policy.instance.Instructions == nil {
					value = 0
				}
				requireIntegrationInt(t, out.Values[0], value)
			}
			if policy.name == "enabled" {
				for entry, key := range map[string]string{"tooLong": ops.SumU32Spec.Key, "aliased": ops.TransferSpec.Key} {
					var failure runtime.Error
					if _, err := vm.Call(t.Context(), entry); !errors.As(err, &failure) || failure.Op != key || failure.PC < 0 {
						t.Fatalf("%s invalid extent: %v", entry, err)
					}
				}
				if entered.Load() != 1 || vm.State() != runtime.InstanceOpen {
					t.Fatal("preflight executed handler or faulted instance")
				}
			}
			for _, size := range []int64{0, 1024, 1025} {
				entered.Store(0)
				out, err := vm.Call(t.Context(), "blocks", runtime.HostInt("Int", size))
				if err != nil {
					t.Fatalf("O%d %s size=%d: %v", level, policy.name, size, err)
				}
				requireIntegrationInt(t, out.Values[0], size*(size+1)/2)
				if want := calls * ((size + 1023) / 1024); entered.Load() != want {
					t.Fatalf("O%d %s size=%d: calls=%d want %d", level, policy.name, size, entered.Load(), want)
				}
			}
			if err := vm.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Formatting a panic executes host code after the handler has unwound.
type instructionViewError struct{ view runtime.OpView }

func (e instructionViewError) Error() (message string) {
	defer func() {
		if recover() != nil {
			message = "expired view"
		}
	}()
	return fmt.Sprintf("read %d after return", e.view.Uint32(0))
}

func TestInstructionBindingFailure(t *testing.T) {
	p, err := runtime.LoadExecutionImage(instructionImage(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want    string
		execute func(runtime.OpFrame)
	}{
		{"invalid instruction view access", func(f runtime.OpFrame) { f.View(0).SetUint32(0, 12) }},
		{"expected scalar", func(f runtime.OpFrame) { f.SetBits(0, f.Bits(0)) }},
		{"expired view", func(f runtime.OpFrame) { panic(instructionViewError{f.View(0)}) }},
	} {
		t.Run(tc.want, func(t *testing.T) {
			set, err := runtime.NewInstructionSet(runtime.InstructionBinding{Spec: ops.SumU32Spec, Execute: tc.execute})
			if err != nil {
				t.Fatal(err)
			}
			vm, err := p.Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set})
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			var failure runtime.Error
			if _, err := vm.Call(t.Context(), "main"); !errors.As(err, &failure) || failure.Op != ops.SumU32Spec.Key || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("handler failure: %v", err)
			}
			if _, err := vm.Call(t.Context(), "main"); !errors.Is(err, runtime.ErrInstanceFaulted) {
				t.Fatalf("faulted instance: %v", err)
			}
		})
	}
	bad := runtime.InstructionBinding{Spec: ops.SumU32Spec, Execute: func(runtime.OpFrame) {}}
	bad.Spec.Fingerprint = ops.PeekSpec.Fingerprint
	set, err := runtime.NewInstructionSet(bad)
	if err != nil {
		t.Fatal(err)
	}
	disabled, _ := bytecode.ParseExtensions([]string{bad.Spec.Key})
	if _, err = p.Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set, DisabledExtensions: disabled}); err == nil {
		t.Fatal("accepted conflicting binding")
	}
}

func TestInstructionCacheAndPatch(t *testing.T) {
	const root = "example/app"
	const library = `package ops
type Pair[T any] struct{ N T }
asm op double(rows []Pair[int]) { version 1; cost %d; limit rows, 128; write rows.N }
`
	const app = `package app
import "vm/asm"
import v "example/ops"
func Available() bool { return asm.Has(v.double) }
func Main() int {
	rows := []v.Pair[int]{{N:7}}
	return asm {
		v.double rows
		yield rows[0].N
	} else { yield 0 }
}
`
	std, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		t.Fatal(err)
	}
	store := cache.NewTransient(cache.TransientConfig{})
	defer store.Close()
	var programs []*runtime.Program
	var spec runtime.InstructionSpec
	const originalCost = 8
	for i, cost := range []int{originalCost, originalCost, originalCost + 1} {
		modules, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{
			{ModulePath: root, Files: []source.File{{Path: "app.mgo", Text: app}}},
			{ModulePath: "example/ops", Files: []source.File{{Path: "ops.mgo", Text: fmt.Sprintf(library, cost)}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sources, err := workspace.MergeSourceSets(modules, std)
		if err != nil {
			t.Fatal(err)
		}
		req := compiler.Request{Root: root, Sources: sources, Cache: store, Symbols: true, CodeMode: compiler.CodeReloadable, Optimization: compiler.OptimizationFull}
		for _, target := range []compiler.EntryPoint{{Name: "available", Function: "Available"}, {Name: "main", Function: "Main"}} {
			entry := target.Name
			req.EntryPoints = []compiler.EntryPoint{target}
			result, err := compiler.Prepare(req)
			if err != nil || result.Image == nil || result.Symbols == nil {
				t.Fatalf("compile %s: %v %v", entry, err, result.Checked.Diagnostics)
			}
			if i == 1 && result.Checked.Stats.PrepareCacheHits != 1 {
				t.Fatalf("%s: expected warm preparation, got %+v", entry, result.Checked.Stats)
			}
			p, err := runtime.LoadExecutionImage(*result.Image)
			if err != nil {
				t.Fatal(err)
			}
			p, err = p.WithSymbols(*result.Symbols)
			if err != nil {
				t.Fatal(err)
			}
			a, err := bytecode.DecodeJSON(result.Image.Packages[root].Artifact)
			if err != nil || len(a.Instructions) != 1 || int(a.Instructions[0].Cost) != cost {
				t.Fatalf("%s stale contract: %v %v", entry, a.Instructions, err)
			}
			c := a.Instructions[0]
			if i == 0 && entry == "available" {
				spec = runtime.InstructionSpec{Key: c.Key, Fingerprint: c.Fingerprint}
			}
			if (c.Fingerprint == spec.Fingerprint) != (i != 2) {
				t.Fatalf("unexpected fingerprint for %s cost %d", entry, cost)
			}
			if entry == "main" {
				var listing strings.Builder
				symbols := result.Symbols.Packages[root]
				if err := bytecode.WriteDisassemblyWithSymbols(&listing, &a, &symbols); err != nil || !strings.Contains(listing.String(), c.Key) || !strings.Contains(listing.String(), "app.mgo:") {
					t.Fatalf("listing: %v\n%s", err, listing.String())
				}
				programs = append(programs, p)
			}
		}
	}
	if programs[0].Hash() != programs[1].Hash() || programs[1].Hash() == programs[2].Hash() {
		t.Fatal("unexpected warm cache identity")
	}
	var calls atomic.Int64
	set, err := runtime.NewInstructionSet(runtime.InstructionBinding{Spec: spec, Execute: func(f runtime.OpFrame) {
		calls.Add(1)
		n := f.View(0).Field(0)
		n.SetBits(0, 2*n.Bits(0))
	}})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := programs[0].Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set, Debugger: runtime.NewDebugger()})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	before, _, _ := strings.Cut(app, "v.double rows")
	line := 1 + strings.Count(before, "\n")
	if bp, err := vm.SetBreakpoints(root, "app.mgo", []int{line}); err != nil || len(bp) != 1 || !bp[0].Verified {
		t.Fatalf("instruction breakpoint: %v %v", bp, err)
	}
	ex, err := vm.Start("main")
	if err != nil {
		t.Fatal(err)
	}
	state, beforeOp, err := ex.PollSteps(1024)
	if err != nil || state != runtime.ExecutionPaused || calls.Load() != 0 {
		t.Fatalf("instruction pause: %s %v, calls=%d", state, err, calls.Load())
	}
	var mismatch runtime.PatchError
	if _, err := vm.PreparePatch(t.Context(), programs[2]); !errors.As(err, &mismatch) || mismatch.Code != "instruction_mismatch" {
		t.Fatalf("patch conflict: %v", err)
	}
	if _, err := vm.SetBreakpoints(root, "app.mgo", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Continue(); err != nil {
		t.Fatal(err)
	}
	out, err := ex.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	requireIntegrationInt(t, out.Values[0], 14)
	if calls.Load() != 1 || vm.Revision().Generation != 1 {
		t.Fatalf("after rejected patch: %v, calls=%d", vm.Revision(), calls.Load())
	}

	// Repeat the same path with a grant one step short of the instruction.
	ex, err = vm.Start("main")
	if err != nil {
		t.Fatal(err)
	}
	budget := beforeOp + originalCost - 1
	if state, used, err := ex.PollSteps(budget); err != nil || used != budget || calls.Load() != 1 {
		t.Fatalf("partial cost: %s %d/%d %v calls=%d", state, used, budget, err, calls.Load())
	}
	if state, used, err := ex.PollSteps(1); err != nil || used != 1 || calls.Load() != 2 {
		t.Fatalf("full cost: %s %d %v calls=%d", state, used, err, calls.Load())
	}
	if _, err := ex.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
