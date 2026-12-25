package integrations_test

import (
	"encoding/binary"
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
		{Spec: ops.IncrementSpec, Execute: func(f runtime.OpFrame) {
			f.Input(0).Data[1]++
			f.SetBits(0, uint64(f.Input(1).Data[0]))
		}},
		{Spec: ops.RelaySpec, Execute: func(f runtime.OpFrame) {
			dst, src := f.Input(0), f.Input(1)
			copy(dst.Data, src.Data)
			for i, name := range []string{"M", "Full", "Call", "V", "Next"} {
				field := src.Elem.Field(name)
				copy(f.Result(i), src.Data[field.Offset:field.Offset+field.Stride])
			}
		}},
		{Spec: ops.InspectSpec, Execute: func(f runtime.OpFrame) {
			order := binary.LittleEndian
			dst := f.Input(1).Data
			order.PutUint64(dst, order.Uint64(dst)+uint64(f.Input(0).Data[0])+uint64(order.Uint16(f.Input(2).Data))*f.Bits(3))
			z := f.Result(0)
			copy(z, f.Input(5).Raw)
			order.PutUint32(z, math.Float32bits(math.Float32frombits(order.Uint32(z))+math.Float32frombits(uint32(f.Bits(4)))))
			copy(f.Result(1), f.Input(2).Raw)
		}},
		{Spec: ops.SumU32Spec, Execute: func(f runtime.OpFrame) {
			n.Add(1)
			v := f.Input(0)
			var total uint64
			for i := range v.Len {
				total += uint64(binary.LittleEndian.Uint32(v.Data[i*v.Stride:]))
			}
			f.SetBits(0, total)
		}},
		{Spec: ops.BumpNSpec, Execute: func(f runtime.OpFrame) {
			rows := f.Input(ops.BumpNInputRows)
			offset := rows.Elem.Field("N").Offset
			delta := uint32(f.Bits(ops.BumpNInputDelta))
			for i := range rows.Len {
				p := rows.Data[i*rows.Stride+offset:]
				binary.LittleEndian.PutUint32(p, binary.LittleEndian.Uint32(p)+delta)
			}
		}},
		{Spec: ops.ReplaceByteSpec, Execute: func(f runtime.OpFrame) {
			buf := f.Input(0).Data
			old, next := byte(f.Bits(1)), byte(f.Bits(2))
			var count uint64
			for i, b := range buf {
				if b == old {
					buf[i] = next
					count++
				}
			}
			f.SetBits(0, count)
		}},
		{Spec: ops.MulWideSpec, Execute: func(f runtime.OpFrame) {
			hi, lo := bits.Mul64(f.Bits(0), f.Bits(1))
			// Mix raw and typed writes in both orders. The last write wins.
			f.Result(0)[0] = 1
			f.SetBits(0, hi)
			f.SetBits(1, 0)
			binary.LittleEndian.PutUint64(f.Result(1), lo)
		}},
		{Spec: ops.RotateLeftSpec, Execute: func(f runtime.OpFrame) { f.SetBits(0, bits.RotateLeft64(f.Bits(0), int(f.Bits(1)))) }},
		{Spec: ops.MoveU32Spec, Execute: func(f runtime.OpFrame) {
			dst, src := f.Input(0), f.Input(1)
			n := copy(dst.Data, src.Data)
			f.SetBits(0, uint64(n/dst.Stride))
		}},
		{Spec: ops.TransferSpec, Execute: func(f runtime.OpFrame) {
			dst, src := f.Input(0), f.Input(1)
			for _, name := range []string{"V", "P"} {
				field := src.Elem.Field(name)
				copy(dst.Data[field.Offset:], src.Data[field.Offset:field.Offset+field.Stride])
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
	const findKey = "vm/asm/ops#find_byte@1"
	noSum, err := bytecode.ParseExtensions([]string{ops.SumU32Spec.Key})
	if err != nil {
		t.Fatal(err)
	}
	noFind, err := bytecode.ParseExtensions([]string{findKey})
	if err != nil {
		t.Fatal(err)
	}
	for level := range 3 {
		image := instructionImage(t, level)
		for _, test := range []struct {
			name            string
			bindings        *runtime.InstructionSet
			load, instance  bytecode.Extensions
			hasSum, hasFind bool
		}{
			{name: "both", bindings: bindings, hasSum: true, hasFind: true},
			{name: "standard only", hasFind: true},
			{name: "instance disables sum", bindings: bindings, instance: noSum, hasFind: true},
			{name: "load disables find", bindings: bindings, load: noFind, hasSum: true},
			{name: "combined policies", bindings: bindings, load: noSum, instance: noFind},
		} {
			t.Run(fmt.Sprintf("O%d/%s", level, test.name), func(t *testing.T) {
				p, err := runtime.LoadExecutionImageWithOptions(image, runtime.LoadOptions{DisabledExtensions: test.load})
				if err != nil {
					t.Fatal(err)
				}
				vm, err := p.Instantiate(t.Context(), runtime.InstanceOptions{Instructions: test.bindings, DisabledExtensions: test.instance})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := vm.Close(); err != nil {
						t.Error(err)
					}
				}()

				query, err := vm.Call(t.Context(), "available")
				if err != nil {
					t.Fatal(err)
				}
				if got, ok := query.Values[0].Bool(); !ok || got != (test.hasSum && test.hasFind) {
					t.Fatalf("available = %v", got)
				}
				wantMain, wantCalls := int64(6), int64(0)
				if test.hasSum {
					wantMain, wantCalls = 106, 1
				}
				checkSum := func(entry string, want int64, args ...runtime.HostValue) {
					t.Helper()
					entered.Store(0)
					result, err := vm.Call(t.Context(), entry, args...)
					if err != nil {
						t.Fatal(err)
					}
					requireIntegrationInt(t, result.Values[0], want)
					if got := entered.Load(); got != wantCalls {
						t.Fatalf("%s: calls = %d, want %d", entry, got, wantCalls)
					}
				}
				checkSum("main", wantMain)
				// The last sum exceeds uint32 even though every element fits.
				for _, size := range []int64{0, 1, 1 << 17} {
					checkSum("sum", size*(size+1)/2, runtime.HostInt("Int", size))
				}
				for entry, want := range map[string]int64{"mixed": 58, "references": 34, "values": 271, "relay": 30, "aliased": 1, "windows": 455} {
					if test.bindings == nil || entry == "windows" && !test.hasFind {
						want = 0
					}
					out, err := vm.Call(t.Context(), entry)
					if err != nil {
						t.Fatalf("%s: %v", entry, err)
					}
					requireIntegrationInt(t, out.Values[0], want)
				}
				checkDirect := func(entry, key string, enabled bool, want int64) {
					t.Helper()
					out, err := vm.Call(t.Context(), entry)
					if enabled {
						if err != nil {
							t.Fatal(err)
						}
						requireIntegrationInt(t, out.Values[0], want)
						return
					}
					var failure runtime.Error
					if !errors.As(err, &failure) || failure.Op != key || failure.PC < 0 {
						t.Fatalf("%s: %v", entry, err)
					}
				}
				checkDirect("find", findKey, test.hasFind, 2)
				entered.Store(0)
				checkDirect("large", ops.SumU32Spec.Key, test.hasSum, 7)
				if entered.Load() != wantCalls || vm.State() != runtime.InstanceOpen {
					t.Fatalf("large: %d calls, state %v", entered.Load(), vm.State())
				}
			})
		}
	}
}

// Formatting a panic executes host code after the handler has unwound.
type instructionFrameError struct{ frame runtime.OpFrame }

func (e instructionFrameError) Error() (message string) {
	defer func() {
		if recover() != nil {
			message = "expired view"
		}
	}()
	return fmt.Sprintf("read %d after return", e.frame.Input(0).Len)
}

func TestInstructionFrameExpiryOnReuse(t *testing.T) {
	program, err := runtime.LoadExecutionImage(instructionImage(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	var previous runtime.OpFrame
	var calls int
	set, err := runtime.NewInstructionSet(runtime.InstructionBinding{Spec: ops.IncrementSpec, Execute: func(f runtime.OpFrame) {
		if calls > 0 {
			if message := (instructionFrameError{previous}).Error(); message != "expired view" {
				panic(message)
			}
		}
		previous = f
		calls++
		f.Input(0).Data[1]++
		f.SetBits(0, uint64(f.Input(1).Data[0]))
	}})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := program.Instantiate(t.Context(), runtime.InstanceOptions{Instructions: set})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	result, err := vm.Call(t.Context(), "windows")
	if err != nil || calls != 2 {
		t.Fatalf("reused frame: %v, calls=%d", err, calls)
	}
	requireIntegrationInt(t, result.Values[0], 455)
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
		{"missing result", func(runtime.OpFrame) {}},
		{"expected scalar", func(f runtime.OpFrame) { f.SetBits(0, f.Bits(0)) }},
		{"expired view", func(f runtime.OpFrame) { panic(instructionFrameError{f}) }},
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
type Metrics[T any] struct{ _ uint%d; N T }
type Pair[T any] struct{ M T; Stats Metrics[T] }
asm op double(rows []Pair[int])
`
	const app = `package app
import "vm/asm"
import v "example/ops"
func Available() bool { return asm.Has(v.double) }
func Main() int {
	rows := []v.Pair[int]{{M:3, Stats:v.Metrics[int]{N:7}}}
	if asm.Has(v.double){
		asm v.double rows
	}
	return rows[0].Stats.N+rows[0].M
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
	for i, width := range []int{32, 32, 64} {
		modules, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{
			{ModulePath: root, Files: []source.File{{Path: "app.mgo", Text: app}}},
			{ModulePath: "example/ops", Files: []source.File{{Path: "ops.mgo", Text: fmt.Sprintf(library, width)}}},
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
			if err != nil || len(a.Instructions) != 1 {
				t.Fatalf("%s stale contract: %v %v", entry, a.Instructions, err)
			}
			c := a.Instructions[0]
			if i == 0 && entry == "available" {
				spec = runtime.InstructionSpec{Key: c.Key, Fingerprint: c.Fingerprint}
			}
			if (c.Fingerprint == spec.Fingerprint) != (i != 2) {
				t.Fatalf("unexpected fingerprint for %s width %d", entry, width)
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
		rows := f.Input(0)
		n := rows.Data[rows.Elem.Field("Stats").Field("N").Offset:]
		binary.LittleEndian.PutUint64(n, 2*binary.LittleEndian.Uint64(n))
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
	requireIntegrationInt(t, out.Values[0], 17)
	if calls.Load() != 1 || vm.Revision().Generation != 1 {
		t.Fatalf("after rejected patch: %v, calls=%d", vm.Revision(), calls.Load())
	}

	// Repeat the same path with a grant one step short of the instruction.
	ex, err = vm.Start("main")
	if err != nil {
		t.Fatal(err)
	}
	budget := beforeOp
	if state, used, err := ex.PollSteps(budget); err != nil || used != budget || calls.Load() != 1 {
		t.Fatalf("before instruction: %s %d/%d %v calls=%d", state, used, budget, err, calls.Load())
	}
	if state, used, err := ex.PollSteps(1); err != nil || used != 1 || calls.Load() != 2 {
		t.Fatalf("one step: %s %d %v calls=%d", state, used, err, calls.Load())
	}
	if _, err := ex.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
