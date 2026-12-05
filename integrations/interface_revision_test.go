package integrations_test

import (
	"os"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func TestInterfaceDispatchRetainsRunningRevision(t *testing.T) {
	const module = "test/interface"
	text, err := os.ReadFile("testdata/interface_revision/main.mgo")
	if err != nil {
		t.Fatal(err)
	}
	var programs []*runtime.Program
	backend := cache.NewMemoryBackend()
	for _, replacement := range []string{"int(value) + n", "int(value) + n + 100"} {
		sources, err := workspace.NewTreeSourceSet(module, []workspace.TreeFile{{Path: "main.mgo", Text: strings.Replace(string(text), "int(value) + n", replacement, 1)}})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := compiler.Prepare(compiler.Request{
			Context: t.Context(), Root: module, Sources: sources, CodeMode: compiler.CodeReloadable,
			Cache: cache.New(backend), Symbols: true, EntryPoints: []compiler.EntryPoint{{Name: "run", Function: "Run"}},
		})
		if err != nil || prepared.Image == nil || prepared.Symbols == nil {
			t.Fatalf("prepare: %v %+v", err, prepared.Checked.Diagnostics)
		}
		program, err := runtime.LoadExecutionImage(*prepared.Image)
		if err != nil {
			t.Fatal(err)
		}
		program, err = program.WithSymbols(*prepared.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		programs = append(programs, program)
	}
	requirePausedPatchIntResults(t, programs[0], programs[1], module, string(text), 10, 410)
}
