package compiler

import (
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func TestGenericMethodConstraintEditInvalidatesCache(t *testing.T) {
	storage := cache.New(cache.NewMemoryBackend())
	var originalHash string
	for _, constraint := range []string{"~int", "~int64", "~int"} {
		sources, err := workspace.NewMemorySourceSet([]SourcePackage{
			{ModulePath: "lib", Files: []SourceFile{{Path: "lib.mgo", Text: "package lib\ntype Box struct{}\nfunc (Box) Echo[T " + constraint + "](x T) T {return x}"}}},
			{ModulePath: "main", Files: []SourceFile{{Path: "main.mgo", Text: "package main\nimport \"lib\"\nfunc Main() int {return lib.Box{}.Echo[int](1)}"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			result, err := Prepare(Request{Root: "main", Sources: sources, Cache: storage, EntryPoints: []EntryPoint{{Name: "main", Function: "Main"}}})
			if err != nil {
				t.Fatal(err)
			}
			if constraint == "~int64" {
				found := false
				for _, diagnostic := range result.Checked.Diagnostics {
					found = found || strings.Contains(string(diagnostic.Code), "constraint")
				}
				if result.Image != nil || !found {
					t.Fatalf("constraint edit accepted: %+v", result.Checked.Diagnostics)
				}
				continue
			}
			if !result.Checked.OK() || result.Image == nil {
				t.Fatalf("valid constraint: %+v", result.Checked.Diagnostics)
			}
			if originalHash != "" && result.Image.Hash != originalHash {
				t.Fatal("restored declaration did not restore image identity")
			}
			originalHash = result.Image.Hash
		}
	}
}
