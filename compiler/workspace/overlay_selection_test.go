package workspace

import (
	"testing"
	"testing/fstest"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

func TestOverlayPreservesOriginAndUnselectedCandidates(t *testing.T) {
	selected, diagnostics, err := SelectPackage(SourcePackage{ModulePath: "sample", Files: []source.File{
		{Path: "main.mgo", OriginPath: "original/main.go", Text: "package sample\nfunc Answer() int { return 1 }"},
		{Path: "optional.mgo", Text: "//go:build optional\n\npackage sample\n"},
	}}, target.Target{})
	if err != nil || source.HasErrors(diagnostics) {
		t.Fatalf("select: %v %v", err, diagnostics)
	}
	base, err := NewMemorySourceSet([]SourcePackage{selected})
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := Overlay(base, []SourceChange{{ModulePath: "sample", Path: "main.mgo", Text: "package sample\nfunc Answer() int { return 2 }"}})
	if err != nil {
		t.Fatal(err)
	}
	changed, _, err := overlay.Package("sample")
	if err != nil {
		t.Fatal(err)
	}
	if changed.Files[0].OriginPath != "original/main.go" {
		t.Fatalf("origin: %q", changed.Files[0].OriginPath)
	}
	before, after := selected.SourceCandidates, changed.SourceCandidates
	if len(after) != 2 || after[0].Path != before[0].Path || after[0].Hash == before[0].Hash || after[1] != before[1] {
		t.Fatalf("candidate identities: %v -> %v", before, after)
	}
	original, _, _ := base.Package("sample")
	if original.Files[0].Text != selected.Files[0].Text {
		t.Fatal("base snapshot mutated")
	}
}

func TestOverlayExplicitFilesMatchesFreshSelection(t *testing.T) {
	files := []source.File{
		{Path: "a.mgo", Text: "package main\nconst X = 1\n"},
		{Path: "main.mgo", Text: "package main\n//go:embed a.mgo\nvar text string\n"},
	}
	build := func() SourceSet {
		set, err := NewExplicitSourceSet(fstest.MapFS{}, files, target.Target{})
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	view := build()
	for _, text := range []string{"//go:build optional\n\npackage main\nconst X = 2\n", files[0].Text} {
		files[0].Text = text
		changed, err := Overlay(view, []SourceChange{{ModulePath: CommandLinePackage, Path: "a.mgo", Text: text}})
		if err != nil {
			t.Fatal(err)
		}
		view = changed
		got, _, err := loadSourceSnapshot(view, CommandLinePackage, false)
		if err != nil {
			t.Fatal(err)
		}
		want, _, err := loadSourceSnapshot(build(), CommandLinePackage, false)
		if err != nil || got.Identity() != want.Identity() {
			t.Fatalf("edited: %+v, fresh: %+v, err: %v", got.Copy(), want.Copy(), err)
		}
	}
}
