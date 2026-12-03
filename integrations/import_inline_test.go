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

func TestImportedInlineBodyInvalidatesCachedCaller(t *testing.T) {
	main, err := os.ReadFile("testdata/import_inline/main.mgo")
	if err != nil {
		t.Fatal(err)
	}
	library, err := os.ReadFile("testdata/import_inline/lib/lib.mgo")
	if err != nil {
		t.Fatal(err)
	}
	backend := cache.NewMemoryBackend()
	for index, body := range []string{string(library), strings.Replace(string(library), "a + b", "a + b + 1", 1)} {
		sources, err := workspace.NewTreeSourceSet("test/inline", []workspace.TreeFile{{Path: "main.mgo", Text: string(main)}, {Path: "lib/lib.mgo", Text: body}})
		if err != nil {
			t.Fatal(err)
		}
		expanded, rebuilt := false, false
		prepared, err := compiler.Prepare(compiler.Request{
			Context: t.Context(), Root: "test/inline", Sources: sources, Cache: cache.New(backend), Optimization: compiler.OptimizationFull,
			EntryPoints: []compiler.EntryPoint{{Name: "run", Function: "Run"}},
			TraceInline: func(decision compiler.InlineDecision) {
				expanded = expanded || decision.Expanded && decision.CalleeModule == "test/inline/lib"
			},
			TraceCache: func(event cache.Event) {
				rebuilt = rebuilt || event.Kind == "miss" && event.ModulePath == "test/inline"
			},
		})
		if err != nil || prepared.Image == nil {
			t.Fatalf("prepare: %v %+v", err, prepared.Checked.Diagnostics)
		}
		if !expanded || !rebuilt {
			t.Fatalf("build %d: expanded=%t rebuilt=%t", index, expanded, rebuilt)
		}
		program, err := runtime.LoadExecutionImage(*prepared.Image)
		if err != nil {
			t.Fatal(err)
		}
		instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		result, callErr := instance.Call(t.Context(), "run")
		closeErr := instance.Close()
		if callErr != nil || closeErr != nil {
			t.Fatalf("call=%v close=%v", callErr, closeErr)
		}
		requireIntegrationInt(t, result.Values[0], int64(41+index))
	}
}
