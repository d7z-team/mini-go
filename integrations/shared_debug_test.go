package integrations_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/d7z-team/mini-go/compiler/service"
	miniruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestSharedSourceBuildAndBreakpoint(t *testing.T) {
	data, err := os.ReadFile("../testdata/debug/breakpoint.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Source     string
		Line       int
		StopReason string
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	var image bytecode.ExecutionImage
	var symbols bytecode.ProgramSymbols
	var sources map[string]service.BuildSource
	for name, dest := range map[string]any{"image": &image, "symbols": &symbols, "sources": &sources} {
		data, err := os.ReadFile("../testdata/debug/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dest); err != nil {
			t.Fatal(err)
		}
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
	for i := 0; i < 100; i++ {
		state, _, err := execution.PollSteps(100)
		if err != nil {
			t.Fatal(err)
		}
		if state == miniruntime.ExecutionPaused {
			break
		}
	}
	event, ok := execution.PauseEvent()
	if !ok {
		t.Fatal("expected breakpoint")
	}
	if string(event.Kind) != fixture.StopReason {
		t.Fatalf("stop reason: %s", event.Kind)
	}
	if _, err = execution.Continue(); err != nil {
		t.Fatal(err)
	}
	if _, err = execution.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
