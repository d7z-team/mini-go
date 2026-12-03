package cache

import (
	"bytes"
	"testing"

	"github.com/d7z-team/mini-go/compiler/target"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestPreparedActionOwnsIdentityAndInlineInputs(t *testing.T) {
	input := testCacheAction("example/main", "main", []SourceFile{{Path: "main.mgo", Hash: "original", Selected: true}}, nil)
	input.Target = target.Target{Tags: []string{"minigo"}}
	input.ResourceFiles = []SourceFile{{Path: "data.bin", Hash: "resource", Selected: true}}
	input.DependencyHashes = []Dependency{{ModulePath: "lib", ExportHash: "export"}}
	reference := InlineReference{ModulePath: "lib", Function: "helper"}
	input.InlineInputs = map[InlineReference]string{reference: "original"}
	action := input.Prepare()
	id, err := action.ID()
	if err != nil {
		t.Fatal(err)
	}
	material, err := input.MaterialJSON()
	if err != nil {
		t.Fatal(err)
	}
	input.SourceFiles[0].Hash = "changed"
	input.ResourceFiles[0].Hash = "changed"
	input.DependencyHashes[0].ExportHash = "changed"
	input.Target.Tags[0] = "changed"
	input.InlineInputs[reference] = "changed"
	exposed, err := action.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if exposed.SourceFiles[0].Hash != "original" || exposed.ResourceFiles[0].Hash != "resource" ||
		exposed.DependencyHashes[0].ExportHash != "export" || exposed.Target.Tags[0] != "minigo" || exposed.InlineInputs[reference] != "original" {
		t.Fatal("prepared action borrowed mutable builder inputs")
	}
	exposed.SourceFiles[0].Hash = "edited"
	exposed.ResourceFiles[0].Hash = "edited"
	exposed.DependencyHashes[0].ExportHash = "edited"
	exposed.Target.Tags[0] = "edited"
	exposed.InlineInputs[reference] = "edited"
	again, err := action.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	next, err := action.ID()
	if err != nil || next != id || again.SourceFiles[0].Hash != "original" || again.ResourceFiles[0].Hash != "resource" ||
		again.DependencyHashes[0].ExportHash != "export" || again.Target.Tags[0] != "minigo" || again.InlineInputs[reference] != "original" {
		t.Fatal("exported inputs changed action identity")
	}
	preparedMaterial, err := action.MaterialJSON()
	if err != nil || !bytes.Equal(preparedMaterial, material) {
		t.Fatalf("prepared action material changed: %s, %v", preparedMaterial, err)
	}
	store := New(NewMemoryBackend())
	pkg := mustCompiledPackage(t, ir.NewArtifact("example/main", "main"))
	if _, err := store.StoreCompile(action, pkg); err != nil {
		t.Fatal(err)
	}
	lookup, err := store.LookupCompile(action)
	if err != nil || !lookup.Hit {
		t.Fatalf("prepared action lookup: %v", err)
	}
}
