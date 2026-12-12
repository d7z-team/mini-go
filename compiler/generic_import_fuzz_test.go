package compiler_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func FuzzGenericImportCache(f *testing.F) {
	f.Add(int16(3), false)
	f.Add(int16(-7), true)
	f.Fuzz(func(t *testing.T, value int16, reverse bool) {
		declaration := "rows :="
		if reverse {
			declaration = "var rows ="
		}
		files := []source.File{
			{Path: "a.mgo", Text: "package main\nimport dep \"example/lib\"\nimport \"example/producer\"\nfunc Result() int { return Local(dep.Value()) + Imported() + Unbox(producer.Value()) + producer.FromDot(3)[0] }"},
			{Path: "b.mgo", Text: fmt.Sprintf("package main\nimport . \"example/lib\"\nfunc Local[T any](v T) int { { type T = int; return T(Value()) } }\nfunc Imported() int { %s Wrap([]int{%d}); return Identity(rows[0])[0] }\nfunc Unbox(value Box[int]) int { return value.Data }", declaration, value)},
		}
		if reverse {
			files[0], files[1] = files[1], files[0]
		}
		packages := []workspace.SourcePackage{
			{ModulePath: "example/main", Files: files},
			{ModulePath: "example/lib", Files: []source.File{{Path: "lib.mgo", Text: "package lib\nfunc Value() int { return 3 }\nfunc Identity[T any](v T) T { return v }\ntype List[T any] = []T\nfunc Wrap[T any](v T) List[T] { return List[T]{v} }\ntype Box[T any] struct { Data T }"}}},
			{ModulePath: "example/producer", Files: []source.File{{Path: "producer.mgo", Text: "package producer\nimport . \"example/lib\"\ntype Number = int\nfunc Value() Box[Number] { return Box[Number]{Data: 42} }\nfunc FromDot[T any](value T) List[T] { return Wrap(value) }"}}},
		}
		sources, err := workspace.NewMemorySourceSet(packages)
		if err != nil {
			t.Fatal(err)
		}
		request := compiler.Request{Root: "example/main", Sources: sources, Cache: cache.New(cache.NewMemoryBackend()), Symbols: true}
		checked, err := compiler.Check(request)
		if err != nil || !checked.OK() {
			t.Fatalf("check: %v %v", err, checked.Diagnostics)
		}
		cold, err := compiler.Compile(request)
		if err != nil || !cold.OK() {
			t.Fatalf("cold: %v %v", err, cold.Diagnostics)
		}
		warm, err := compiler.Compile(request)
		if err != nil || !warm.OK() || warm.Stats.PackagesCompiled != 0 || warm.Stats.PackageCacheHits == 0 {
			t.Fatalf("warm: %v %v %+v", err, warm.Diagnostics, warm.Stats)
		}
		for path, artifact := range cold.Packages {
			cached := warm.Packages[path]
			if artifact.Hash() != cached.Hash() {
				t.Fatalf("artifact %s: fresh=%s, cached=%s", path, artifact.Hash(), cached.Hash())
			}
		}
		freshMetadata, cachedMetadata := make(map[string]any), make(map[string]any)
		for path, pkg := range cold.Packages {
			freshMetadata[path] = pkg.CopySymbols()
			cachedMetadata[path] = warm.Packages[path].CopySymbols()
		}
		freshSymbols, err := json.Marshal(freshMetadata)
		if err != nil {
			t.Fatal(err)
		}
		cachedSymbols, err := json.Marshal(cachedMetadata)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(freshSymbols, cachedSymbols) || !reflect.DeepEqual(cold.ExportHashes, warm.ExportHashes) {
			t.Fatal("cached generics changed artifacts, symbols or source exports")
		}
		library := &packages[1].Files[0]
		original := library.Text
		library.Text = strings.Replace(original, "Identity[T any]", "Identity[T ~int]", 1)
		invalid, err := workspace.NewMemorySourceSet(packages)
		if err != nil {
			t.Fatal(err)
		}
		request.Sources = invalid
		rejected, err := compiler.Compile(request)
		if err != nil || rejected.OK() || len(rejected.Diagnostics) == 0 {
			t.Fatalf("invalid specialization: %v %v", err, rejected.Diagnostics)
		}
		library.Text = original
		// A changed caller must instantiate against the cached dependency's
		// source signatures, rather than relying on a retained checked AST.
		files[0].Text += "\nfunc Extra() {}\n"
		changed, err := workspace.NewMemorySourceSet(packages)
		if err != nil {
			t.Fatal(err)
		}
		request.Sources = changed
		rebuilt, err := compiler.Compile(request)
		if err != nil || !rebuilt.OK() || rebuilt.Stats.PackageCacheHits == 0 || rebuilt.Stats.PackagesCompiled == 0 {
			t.Fatalf("cached dependency: %v %v %+v", err, rebuilt.Diagnostics, rebuilt.Stats)
		}
	})
}
