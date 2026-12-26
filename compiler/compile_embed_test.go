package compiler

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func TestCompileBinaryEmbedUsesByteSliceConstant(t *testing.T) {
	data := []byte{0, 0xb8, 0xff, '\n'}
	compiled, err := compileTestPackage(workspace.SourcePackage{
		ModulePath: "example/embed",
		Files:      []source.File{{Path: "embed.mgo", Text: "package embedded\nimport _ \"embed\"\n//go:embed data.bin\nvar Data []byte\n"}},
		Resources:  []workspace.ResourceFile{{Path: "data.bin", Data: data}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !compiled.OK() {
		t.Fatalf("binary embed diagnostics = %#v", compiled.Diagnostics)
	}
	for _, constant := range compiled.Artifact.Constants {
		view := types.View(&compiled.Artifact.TypeTable, constant.Type)
		elem, ok := view.Elem()
		primitive, primitiveOK := types.View(&compiled.Artifact.TypeTable, elem).Primitive()
		if view.Shape() != types.Slice || !ok || !primitiveOK || primitive != types.PrimitiveUint8 {
			continue
		}
		var encoded string
		if err := json.Unmarshal(constant.Value, &encoded); err != nil {
			t.Fatal(err)
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if string(decoded) != string(data) {
			t.Fatalf("embedded bytes = %v, want %v", decoded, data)
		}
		return
	}
	t.Fatal("compiled package has no byte slice constant")
}

func TestOverlayEmbedMatchesFreshBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	const main = "package main\nimport _ \"embed\"\n//go:embed sub/value.mgo\nvar msg string\nfunc main(){_ = msg}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.mgo"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	const original = "package sub\nconst Value=1\n"
	file := filepath.Join(dir, "sub", "value.mgo")
	if err := os.WriteFile(file, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	frozen, err := workspace.LoadSources(t.Context(), dir, "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	indexed, err := workspace.IndexSources(t.Context(), dir, "app", nil, workspace.IndexOptions{})
	if err != nil {
		t.Fatal(err)
	}
	views := []workspace.SourceSet{frozen.Sources, indexed.Sources}
	for _, text := range []string{"package sub\nconst Value=2\n", "package sub\nconst Value=3\n", original, ""} {
		for i, base := range views {
			views[i], err = workspace.Overlay(base, []workspace.SourceChange{{ModulePath: "app/sub", Path: "sub/value.mgo", Text: text, Deleted: text == ""}})
			if err != nil {
				t.Fatal(err)
			}
		}
		files := []workspace.TreeFile{{Path: "main.mgo", Text: main}}
		if text != "" {
			files = append(files, workspace.TreeFile{Path: "sub/value.mgo", Text: text})
		}
		fresh, err := workspace.NewTreeSourceSet("app", files)
		if err != nil {
			t.Fatal(err)
		}
		want, err := Compile(Request{Root: "app", Sources: fresh})
		if err != nil || source.HasErrors(want.Diagnostics) != (text == "") {
			t.Fatalf("fresh build: %v, %v", want.Diagnostics, err)
		}
		for i, view := range views {
			got, err := Compile(Request{Root: "app", Sources: view})
			if err != nil || got.ArtifactHashes["app"] != want.ArtifactHashes["app"] || !reflect.DeepEqual(got.Diagnostics, want.Diagnostics) {
				t.Fatalf("view %d for %q: %v %v %v, want %v %v", i, text, got.ArtifactHashes, got.Diagnostics, err, want.ArtifactHashes, want.Diagnostics)
			}
		}
	}
}
