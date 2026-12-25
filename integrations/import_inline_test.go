package integrations_test

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestImportedInlineBodyInvalidatesCachedCaller(t *testing.T) {
	const root = "test/inline"
	var files, edited []workspace.TreeFile
	for _, path := range []string{"main.mgo", "state/state.mgo", "lib/lib.mgo"} {
		data, err := os.ReadFile("testdata/import_inline/" + path)
		if err != nil {
			t.Fatal(err)
		}
		file := workspace.TreeFile{Path: path, Text: string(data)}
		files = append(files, file)
		if path == "lib/lib.mgo" {
			file.Text = strings.Replace(file.Text, "a + b", "a + b + 1", 1)
		}
		edited = append(edited, file)
	}
	transient := cache.NewTransient(cache.TransientConfig{})
	defer transient.Close()
	for name, store := range map[string]cache.Cache{"memory": cache.New(cache.NewMemoryBackend()), "transient": transient} {
		t.Run(name, func(t *testing.T) {
			var hash string
			for _, build := range []struct {
				files []workspace.TreeFile
				reuse bool
				want  int64
			}{{files, false, 41}, {files, true, 41}, {edited, false, 42}} {
				sources, err := workspace.NewTreeSourceSet(root, build.files)
				if err != nil {
					t.Fatal(err)
				}
				expanded, rebuilt := false, false
				prepared, err := compiler.Prepare(compiler.Request{
					Context: t.Context(), Root: root, Sources: sources, Cache: store,
					Symbols: true, Optimization: compiler.OptimizationFull,
					EntryPoints: []compiler.EntryPoint{{Name: "run", Function: "Run"}},
					TraceInline: func(d compiler.InlineDecision) {
						expanded = expanded || d.Expanded && d.CalleeModule == root+"/lib" && d.Callee == "fn.Add"
					},
					TraceCache: func(event cache.Event) {
						rebuilt = rebuilt || event.Kind == "miss" && event.ModulePath == root
					},
				})
				if err != nil || prepared.Image == nil || prepared.Symbols == nil {
					t.Fatalf("prepare: %v %+v", err, prepared.Checked.Diagnostics)
				}
				if expanded == build.reuse || rebuilt == build.reuse || (hash == prepared.Image.Hash) != build.reuse {
					t.Fatalf("want reuse=%t: expanded=%t rebuilt=%t hash=%s previous=%s", build.reuse, expanded, rebuilt, prepared.Image.Hash, hash)
				}
				hash = prepared.Image.Hash
				artifact, err := bytecode.DecodeJSON(prepared.Image.Packages[root].Artifact)
				if err != nil {
					t.Fatal(err)
				}
				symbols := prepared.Symbols.Packages[root]
				var listing bytes.Buffer
				if err := bytecode.WriteDisassemblyWithSymbols(&listing, &artifact, &symbols); err != nil || !strings.Contains(listing.String(), root+"/lib.fn.Add at main.mgo:") {
					t.Fatalf("inline listing: %v\n%s", err, listing.String())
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
				requireIntegrationInt(t, result.Values[0], build.want)
			}
		})
	}
}
