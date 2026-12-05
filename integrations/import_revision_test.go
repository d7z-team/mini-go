package integrations_test

import (
	"os"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func TestImportedCallRetainsExecutionRevision(t *testing.T) {
	const module = "review/import"
	main, err := os.ReadFile("testdata/import_revision/main.mgo")
	if err != nil {
		t.Fatal(err)
	}
	library, err := os.ReadFile("testdata/import_revision/lib/lib.mgo")
	if err != nil {
		t.Fatal(err)
	}
	original := string(main)
	var programs []*runtime.Program
	for _, text := range []string{original, "package main\nfunc Run() int { return 77 }"} {
		files := []workspace.TreeFile{{Path: "main.mgo", Text: text}}
		if text == original {
			files = append(files, workspace.TreeFile{Path: "lib/lib.mgo", Text: string(library)})
		}
		sources, err := workspace.NewTreeSourceSet(module, files)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := compiler.Prepare(compiler.Request{
			Context: t.Context(), Root: module, Sources: sources, CodeMode: compiler.CodeReloadable,
			Cache: cache.New(cache.NewMemoryBackend()), Symbols: true,
			EntryPoints: []compiler.EntryPoint{{Name: "run", Function: "Run"}},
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
	requirePausedPatchIntResults(t, programs[0], programs[1], module, original, 42, 77)
}
