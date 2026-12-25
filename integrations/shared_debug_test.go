package integrations_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/service"
	"github.com/d7z-team/mini-go/compiler/workspace"
	miniruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestSharedSourceBuildAndBreakpoint(t *testing.T) {
	var fixture struct {
		Source     string
		Line       int
		StopReason string
	}
	var image bytecode.ExecutionImage
	var symbols bytecode.ProgramSymbols
	var sources map[string]service.BuildSource
	for name, dest := range map[string]any{
		"image": &image, "symbols": &symbols, "sources": &sources, "breakpoint": &fixture,
	} {
		data, err := os.ReadFile("../testdata/debug/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dest); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := workspace.DiscoverIndexedSourceTree(os.DirFS("../testdata/debug/source"), ".", "sample")
	if err != nil {
		t.Fatal(err)
	}
	request := compiler.Request{
		Context: t.Context(), Root: "sample", Sources: tree, Cache: cache.New(cache.NewMemoryBackend()),
		Optimization: compiler.OptimizationFull, CodeMode: compiler.CodeReloadable,
		EntryPoints: []compiler.EntryPoint{{Name: "default", Function: "Answer"}},
	}
	cold, err := compiler.Prepare(request)
	if err != nil || cold.Image == nil || cold.Symbols != nil {
		t.Fatalf("compile: %v %v", err, cold.Checked.Diagnostics)
	}
	request.Symbols = true
	warm, err := compiler.Prepare(request)
	if err != nil || warm.Symbols == nil || warm.Checked.Stats.PackagesCompiled != 0 {
		t.Fatalf("cached symbols: %v %+v", err, warm.Checked)
	}
	if cold.Image.Hash != image.Hash || warm.Symbols.Hash != symbols.Hash {
		t.Fatalf("shared build mismatch: image %s vs %s, symbols %s vs %s", cold.Image.Hash, image.Hash, warm.Symbols.Hash, symbols.Hash)
	}

	program, err := miniruntime.LoadExecutionImage(image)
	if err != nil {
		t.Fatal(err)
	}
	program, err = program.WithSymbols(symbols)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := program.Instantiate(t.Context(), miniruntime.InstanceOptions{Debugger: miniruntime.NewDebugger()})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	bound := sources[fixture.Source]
	breakpoints, err := instance.SetBreakpoints(bound.Module, bound.Path, []int{fixture.Line})
	if err != nil {
		t.Fatal(err)
	}
	if len(breakpoints) != 1 || !breakpoints[0].Verified {
		t.Fatalf("breakpoints: %+v", breakpoints)
	}
	execution, err := instance.Start("default")
	if err != nil {
		t.Fatal(err)
	}
	if state, _, err := execution.PollSteps(1000); err != nil || state != miniruntime.ExecutionPaused {
		t.Fatalf("stop in twice: %v %v", state, err)
	}
	event, ok := execution.PauseEvent()
	if !ok {
		t.Fatal("expected breakpoint")
	}
	if string(event.Kind) != fixture.StopReason {
		t.Fatalf("stop reason: %s", event.Kind)
	}
	snapshot, err := execution.DebugSnapshot()
	if err != nil || len(snapshot.Frames) != 3 {
		t.Fatalf("stack: %+v %v", snapshot.Frames, err)
	}
	for i, want := range []miniruntime.DebugFrame{
		{ModulePath: bound.Module, FunctionID: "fn.twice", File: bound.Path, Line: fixture.Line, Column: 1},
		{ModulePath: bound.Module, FunctionID: "fn.Match", File: bound.Path, Line: 4, Column: 8},
		{ModulePath: "sample", FunctionID: "fn.Answer", File: "main.mgo", Line: 6, Column: 13},
	} {
		got := snapshot.Frames[i]
		if got.ModulePath != want.ModulePath || got.FunctionID != want.FunctionID || got.File != want.File || got.Line != want.Line || got.Column != want.Column {
			t.Errorf("frame %d: %+v, want %+v", i, got, want)
		}
	}
	if _, err = execution.Continue(); err != nil {
		t.Fatal(err)
	}
	result, err := execution.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	requireIntegrationInt(t, result.Values[0], 42)
}
