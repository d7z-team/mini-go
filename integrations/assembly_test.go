package integrations_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
	"github.com/d7z-team/mini-go/stdlib"
)

func TestAssemblyDispatch(t *testing.T) {
	const root = "example/asm"
	app, err := workspace.DiscoverIndexedSourceTree(os.DirFS("testdata/assembly"), ".", root)
	if err != nil {
		t.Fatal(err)
	}
	std, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		t.Fatal(err)
	}
	sources, err := workspace.MergeSourceSets(app, std)
	if err != nil {
		t.Fatal(err)
	}
	checked, err := compiler.Check(compiler.Request{Root: root, Sources: sources})
	if err != nil || !checked.OK() {
		t.Fatalf("check: %v %v", err, checked.Diagnostics)
	}
	var programs []*runtime.Program
	for level := compiler.OptimizationNone; level <= compiler.OptimizationFull; level++ {
		result, err := compiler.Prepare(compiler.Request{
			Root: root, CodeMode: compiler.CodeReloadable, Symbols: true, Sources: sources, Optimization: level,
			EntryPoints: []compiler.EntryPoint{
				{Name: "save", Function: "Save"},
				{Name: "bad", Function: "BadIndex"},
				{Name: "dispatch", Function: "ImportedDispatch"},
				{Name: "copies", Function: "Copies"},
				{Name: "generic", Function: "Generic"},
				{Name: "count", Function: "Main"},
				{Name: "direct", Function: "Direct"},
				{Name: "combo", Function: "Combo"},
				{Name: "imported", Function: "Imported"},
			},
		})
		if err != nil || result.Image == nil {
			t.Fatalf("O%d: %v %v", level, err, result.Checked.Diagnostics)
		}
		program, err := runtime.LoadExecutionImage(*result.Image)
		if err != nil {
			t.Fatal(err)
		}
		if result.Symbols == nil {
			t.Fatal("missing source symbols")
		}
		program, err = program.WithSymbols(*result.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		programs = append(programs, program)
		if level == compiler.OptimizationFull {
			sites := map[string]bool{}
			for _, fn := range result.Symbols.Packages[root].Functions {
				for _, site := range fn.InlineSites {
					sites[site.Function] = true
				}
			}
			if !sites["fn.Search"] || !sites["fn.index"] || !sites["fn.Dispatch"] {
				t.Fatalf("O%d: missing local or imported inline sites: %v", level, sites)
			}
		}
		for _, test := range []struct {
			disabled                       []string
			count, search, combo, imported int64
		}{
			{nil, 2, 1, 4, 2124},
			{[]string{"vm/asm/ops#find_byte@1"}, 17, 17, 2, 0},
			{[]string{"vm/asm/ops#sha256_compress@1"}, 2, 1, 1, 2124},
			{[]string{"vm/asm/ops#find_byte@1", "vm/asm/ops#sha256_compress@1"}, 17, 17, 0, 0},
		} {
			policy, err := bytecode.ParseExtensions(test.disabled)
			if err != nil {
				t.Fatal(err)
			}
			vm, err := program.Instantiate(t.Context(), runtime.InstanceOptions{DisabledExtensions: policy})
			if err != nil {
				t.Fatal(err)
			}
			for entry, want := range map[string]int64{"count": test.count, "generic": test.search, "copies": 37, "save": 34, "dispatch": test.search, "combo": test.combo, "imported": test.imported} {
				out, err := vm.Call(t.Context(), entry)
				if err != nil {
					t.Fatalf("O%d %v %s: %v", level, policy, entry, err)
				}
				requireIntegrationInt(t, out.Values[0], want)
			}
			direct, err := vm.Call(t.Context(), "direct")
			if test.search == 1 {
				if err != nil {
					t.Fatal(err)
				}
				requireIntegrationInt(t, direct.Values[0], 1)
			} else {
				var failure runtime.Error
				if !errors.As(err, &failure) || failure.Op != "vm/asm/ops#find_byte@1" || failure.PC < 0 || vm.State() != runtime.InstanceOpen {
					t.Fatalf("direct: %v", err)
				}
			}
			if len(test.disabled) == 0 && level == compiler.OptimizationFull {
				steps := 0
				for _, grant := range []int{1, 4096} {
					ex, err := vm.Start("imported")
					if err != nil {
						t.Fatal(err)
					}
					charged := 0
					for {
						state, used, err := ex.PollSteps(grant)
						if err != nil || used > grant {
							t.Fatalf("poll(%d): %s %d %v", grant, state, used, err)
						}
						charged += used
						if state == runtime.ExecutionCompleted {
							break
						}
					}
					r, err := ex.Wait(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					requireIntegrationInt(t, r.Values[0], 2124)
					if steps != 0 && steps != charged {
						t.Fatalf("budget %d charged %d, want %d", grant, charged, steps)
					}
					steps = charged
				}
				_, failure := vm.Call(t.Context(), "bad")
				projection, err := runtime.ProjectExecutionError(failure)
				if err != nil || projection.FunctionID != "fn.At" || len(projection.Stack) < 3 || projection.Stack[0].FunctionID != "fn.At" || projection.Stack[1].FunctionID != "fn.Read" || projection.Stack[2].FunctionID != "fn.BadIndex" {
					t.Fatalf("nested panic stack: %+v, %v", projection, err)
				}
			}
			if err := vm.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("patch while paused in imported kernel", func(t *testing.T) {
		vm, err := programs[2].Instantiate(t.Context(), runtime.InstanceOptions{Debugger: runtime.NewDebugger()})
		if err != nil {
			t.Fatal(err)
		}
		defer vm.Close()
		file, err := os.ReadFile("testdata/assembly/kernel/search.mgo")
		if err != nil {
			t.Fatal(err)
		}
		line := 1 + strings.Count(string(file[:strings.Index(string(file), "found :=")]), "\n")
		bp, err := vm.SetBreakpoints(root+"/kernel", "kernel/search.mgo", []int{line})
		if err != nil || len(bp) != 1 || !bp[0].Verified || bp[0].Line != line {
			t.Fatalf("set breakpoint: %v %v", bp, err)
		}
		ex, err := vm.Start("imported")
		if err != nil {
			t.Fatal(err)
		}
		state, _, err := ex.PollSteps(1000)
		if err != nil || state != runtime.ExecutionPaused {
			t.Fatalf("stop in kernel: %v %v", state, err)
		}
		snapshot, err := ex.DebugSnapshot()
		if err != nil || len(snapshot.Frames) < 2 || snapshot.Frames[0].FunctionID != "fn.Search" || snapshot.Frames[1].FunctionID != "fn.Imported" {
			t.Fatalf("stack: %+v %v", snapshot, err)
		}
		scopes, err := ex.DebugScopes(snapshot.Frames[0].ID)
		if err != nil || len(scopes) == 0 {
			t.Fatalf("inline locals: %v %v", scopes, err)
		}
		values, err := ex.DebugVariables(scopes[0].VariablesReference, 0, 20)
		found := false
		for _, v := range values {
			if v.Name == "key" && v.Value == "98" {
				found = true
			}
		}
		if err != nil || !found {
			t.Fatalf("kernel key: %+v %v", values, err)
		}
		patch, err := vm.PreparePatch(t.Context(), programs[1])
		if err != nil {
			t.Fatal(err)
		}
		defer patch.Close()
		if _, err = vm.ApplyPatch(patch); err != nil {
			t.Fatal(err)
		}
		if _, err = vm.SetBreakpoints(root+"/kernel", "kernel/search.mgo", nil); err != nil {
			t.Fatal(err)
		}
		if _, err = ex.StepOut(); err != nil {
			t.Fatal(err)
		}
		after, err := ex.DebugSnapshot()
		if err != nil || len(after.Frames) == 0 || after.Frames[0].FunctionID != "fn.Imported" || after.Generation != snapshot.Generation {
			t.Fatalf("step out after patch: %+v %v", after, err)
		}
		if _, err = ex.Continue(); err != nil {
			t.Fatal(err)
		}
		result, err := ex.Wait(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		requireIntegrationInt(t, result.Values[0], 2124)
		result, err = vm.Call(t.Context(), "imported")
		if err != nil {
			t.Fatal(err)
		}
		requireIntegrationInt(t, result.Values[0], 2124)
	})
}
