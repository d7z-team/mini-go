package workspace

import (
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

func TestOverlayAddsChangesAndDeletesFiles(t *testing.T) {
	base, err := NewMemorySourceSet([]SourcePackage{
		{ModulePath: "example.com/app", Files: []source.File{{Path: "main.mgo", Text: "package main\n"}}, TestFiles: []source.File{{Path: "main_test.mgo", Text: "package main\n"}}},
		{ModulePath: "example.com/app/old", Files: []source.File{{Path: "old/old.mgo", Text: "package old\n"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := Overlay(base, []SourceChange{
		{ModulePath: "example.com/app", Path: "main.mgo", Text: "package main\nfunc main() {}\n"},
		{ModulePath: "example.com/app", Path: "extra_test.mgo", Text: "package main\n"},
		{ModulePath: "example.com/app/new", Path: "new/new.mgo", Text: "package new\n"},
		{ModulePath: "example.com/app/old", Path: "old/old.mgo", Deleted: true},
	})
	if err != nil {
		t.Fatalf("Overlay failed: %v", err)
	}
	paths, _ := overlay.PackagePaths()
	want := []string{"example.com/app", "example.com/app/new"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("overlay paths = %v, want %v", paths, want)
	}
	pkg, _, _ := overlay.Package("example.com/app")
	if pkg.Files[0].Text != "package main\nfunc main() {}\n" || len(pkg.TestFiles) != 2 {
		t.Fatalf("unexpected overlay package: %#v", pkg)
	}
	basePackage, _, _ := base.Package("example.com/app")
	if basePackage.Files[0].Text != "package main\n" || len(basePackage.TestFiles) != 1 {
		t.Fatalf("base source set was modified: %#v", basePackage)
	}
}

func TestOverlayNewPackageTreeChild(t *testing.T) {
	base, err := NewPackageTreeSourceSet([]TreeFile{{Path: "pkg/a.mgo", Text: "package pkg\n"}})
	if err != nil {
		t.Fatal(err)
	}
	child := SourceChange{ModulePath: "pkg/child", Path: "pkg/child/b.mgo", Text: "package child\n"}
	view, err := Overlay(base, []SourceChange{child})
	if err != nil {
		t.Fatal(err)
	}
	pkg, _, err := view.Package(child.ModulePath)
	if err != nil || pkg.ID != (PackageID{Namespace: "std", Path: child.ModulePath}) {
		t.Fatalf("child identity: %v, %v", pkg.ID, err)
	}
	parent, _, err := view.Package("pkg")
	if err != nil || len(parent.Resources) != 2 || parent.Resources[1].Path != "child/b.mgo" {
		t.Fatalf("parent resources: %v, %v", parent.Resources, err)
	}
}

func TestOverlayRejectsDuplicateChange(t *testing.T) {
	base, err := NewMemorySourceSet([]SourcePackage{{ModulePath: "example", Files: []source.File{{Path: "main.mgo", Text: "package main\n"}}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Overlay(base, []SourceChange{
		{ModulePath: "example", Path: "main.mgo", Text: "package main\n"},
		{ModulePath: "example", Path: "main.mgo", Deleted: true},
	})
	if err == nil {
		t.Fatal("Overlay accepted duplicate changes")
	}
}

func FuzzOverlayEmbeddedSources(f *testing.F) {
	f.Add([]byte{0, 1, 1, 2, 3, 4, 0})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 24 {
			t.Skip()
		}
		const main = "package main\nimport _ \"embed\"\n//go:embed b.mgo sub/*.mgo\nvar files string\n"
		const local = "package main\n"
		const sub = "package sub\n"
		tree := fstest.MapFS{"main.mgo": {Data: []byte(main)}, "b.mgo": {Data: []byte(local)}, "sub/a.mgo": {Data: []byte(sub)}}
		frozen, err := DiscoverSourceTree(tree, ".", "app")
		if err != nil {
			t.Fatal(err)
		}
		lib, err := IndexLibrary(tree, "app")
		if err != nil {
			t.Fatal(err)
		}
		indexed, err := lib.ForBuild(target.Target{}, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		views := []SourceSet{frozen, indexed}
		want := map[string]string{"b.mgo": local, "sub/a.mgo": sub}
		for step, op := range ops {
			change := SourceChange{ModulePath: "app/sub", Path: "sub/a.mgo", Text: sub + "//" + string(rune('A'+step))}
			switch op % 5 {
			case 0:
				change.ModulePath, change.Path, change.Text = "app", "b.mgo", local+"//"+string(rune('A'+step))
			case 2:
				change.Deleted = true
			case 3:
				change.Text = sub
			case 4:
				change.Path = "sub/added.mgo"
			}
			if change.Deleted {
				delete(want, change.Path)
			} else {
				want[change.Path] = change.Text
			}
			for i, view := range views {
				views[i], err = Overlay(view, []SourceChange{change})
				if err != nil {
					t.Fatal(err)
				}
				pkg, _, err := views[i].Package("app")
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]string{}
				for _, res := range pkg.Resources {
					if res.Path != "main.mgo" {
						if res.Hash != source.HashText(string(res.Data)) {
							t.Fatalf("hash: %v", res)
						}
						got[res.Path] = string(res.Data)
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("view %d step %d: %v, want %v", i, step, got, want)
				}
			}
		}
	})
}

func TestOverlayMappedRootsAndTestResources(t *testing.T) {
	tree := fstest.MapFS{
		"main.mgo":      {Data: []byte("package main\n//go:embed sub/file.mgo\nvar f string\n")},
		"main_test.mgo": {Data: []byte("package main\n")},
		"sub/file.mgo":  {Data: []byte("package sub\n")},
	}
	lib, err := IndexLibrary(tree, "app")
	if err != nil {
		t.Fatal(err)
	}
	index, err := lib.ForBuild(target.Target{}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := NewTreeSourceSet("app/dep", []TreeFile{{Path: "main.mgo", Text: "package dep\n"}})
	if err != nil {
		t.Fatal(err)
	}
	base, err := MergeSourceSets(index, dep)
	if err != nil {
		t.Fatal(err)
	}
	const local = "//go:build optional\n\npackage sub\n"
	const remote = "package sub\n// dependency\n"
	view, err := Overlay(base, []SourceChange{
		{ModulePath: "app/sub", Path: "sub/file.mgo", Text: local},
		{ModulePath: "app/dep/sub", Path: "sub/file.mgo", Text: remote},
		{ModulePath: "app/sub", Path: "sub/file_test.mgo", Text: "package sub\n"},
		{ModulePath: "app", Path: "main_test.mgo", Text: "package main\n//go:embed sub/file_test.mgo\nvar g string\n"},
		{ModulePath: "app", Path: "extra.mgo", Text: "package main\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for module, want := range map[string]string{"app": local, "app/dep": remote} {
		pkg, _, err := view.Package(module)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, resource := range pkg.Resources {
			if resource.Path == "sub/file.mgo" {
				found = string(resource.Data) == want
			}
			if resource.Path == "sub/file_test.mgo" {
				t.Fatal("test-only pattern applied to production files")
			}
		}
		if !found {
			t.Fatalf("resources of %s: %v", module, pkg.Resources)
		}
	}
	pkg, _, err := PackageWithTests(view, "app")
	if err != nil || len(pkg.TestFiles) != 1 || len(pkg.Resources) != 2 {
		t.Fatalf("test view: %v %v", pkg, err)
	}
}
