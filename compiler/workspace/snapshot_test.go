package workspace

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

func TestSourceSnapshotRefreshesInputIdentity(t *testing.T) {
	file := source.NewFile("input", "main.mgo", "package main\nfunc Value() int {return 1}\n")
	oldHash := file.Hash
	file.Text = "package main\n\nfunc Value() int {return 2}\n"
	input := SourcePackage{ModulePath: "example/main", Files: []source.File{file}, Resources: []ResourceFile{{Path: "value.txt", Data: []byte("new"), Hash: "stale"}}, SourceCandidates: []SourceCandidate{{Path: "main.mgo", Hash: oldHash, Selected: true}}}
	snapshot, err := FreezeSourcePackage(input)
	if err != nil {
		t.Fatal(err)
	}
	pkg := snapshot.Copy()
	if pkg.Files[0].Hash != source.HashText(file.Text) || pkg.SourceCandidates[0].Hash != pkg.Files[0].Hash || pkg.Resources[0].Hash != source.HashText("new") {
		t.Fatalf("stale input identity: %+v", pkg)
	}
	if position, ok := pkg.Files[0].Position(len("package main\n\n")); !ok || position.Line != 3 {
		t.Fatalf("stale line metadata: %+v %v", position, ok)
	}
	before := snapshot.Identity()
	input.Resources[0].Data[0] = '!'
	pkg.Files[0].LineStarts[0] = 100
	pkg.Resources[0].Data[0] = '!'
	if snapshot.Identity() != before || string(snapshot.Copy().Resources[0].Data) != "new" || snapshot.Copy().Files[0].LineStarts[0] != 0 {
		t.Fatal("snapshot retained caller-owned metadata")
	}
}

func TestSourceSnapshotSelectionIdentity(t *testing.T) {
	input := SourcePackage{ModulePath: "sample", Files: []source.File{{Path: "main.mgo", Text: "package sample"}}}
	base, err := FreezeSourcePackage(input)
	if err != nil {
		t.Fatal(err)
	}
	input.SelectionTarget = target.Target{Tags: []string{"debug"}}
	selected, err := FreezeSourcePackage(input)
	if err != nil {
		t.Fatal(err)
	}
	input.SourceCandidates = []SourceCandidate{{Path: "other.mgo", Hash: source.HashText("excluded"), Size: 8}}
	candidate, err := FreezeSourcePackage(input)
	if err != nil {
		t.Fatal(err)
	}
	if base.Identity() == selected.Identity() || selected.Identity() == candidate.Identity() {
		t.Fatal("selection inputs share an identity")
	}
}

func TestHeaderParsesItsSourceSnapshot(t *testing.T) {
	header, diagnostics, err := ScanPackageHeader(SourcePackage{ModulePath: "example/main", Files: []source.File{{Path: "main.mgo", Text: "package main\nfunc Value() int {return 42}\n"}}})
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("header: %v %v", diagnostics, err)
	}
	header.Source.Files[0].Text = "broken input"
	header.Source.Files[0].LineStarts[0] = 100
	parsed, diagnostics, err := header.ParseSnapshotWithLimits(Limits{})
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("parse snapshot: %v %v", diagnostics, err)
	}
	program, _, transferred := parsed.Syntax.Take(ast.Limits{})
	if len(transferred) != 0 || program.Package != "main" || parsed.Hash != header.Hash {
		t.Fatalf("snapshot changed: %+v %v", program, transferred)
	}
}
