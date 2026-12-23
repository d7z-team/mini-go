package workspace

import (
	"io/fs"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/d7z-team/mini-go/compiler/target"
)

type countingFS struct {
	fs.FS
	reads map[string]int
}

func (s *countingFS) Open(name string) (fs.File, error) {
	file, err := s.FS.Open(name)
	if err == nil {
		if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
			s.reads[name]++
		}
	}
	return file, err
}

func TestDiscoverSourceTreeSnapshotsSourceTree(t *testing.T) {
	tree := &countingFS{FS: fstest.MapFS{
		"project/main.mgo":          {Data: []byte("package main\n")},
		"project/main_test.mgo":     {Data: []byte("package main\n")},
		"project/lib/value.mgo":     {Data: []byte("package lib\n")},
		"project/.cache/hidden.mgo": {Data: []byte("package hidden\n")},
		"project/README.md":         {Data: []byte("ignored")},
	}, reads: map[string]int{}}

	snapshot, err := DiscoverSourceTree(tree, "project", "example.com/project")
	if err != nil {
		t.Fatalf("DiscoverSourceTree failed: %v", err)
	}
	paths, err := snapshot.PackagePaths()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com/project", "example.com/project/lib"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("package paths = %v, want %v", paths, want)
	}
	for _, name := range []string{"project/main.mgo", "project/main_test.mgo", "project/lib/value.mgo"} {
		if tree.reads[name] != 1 {
			t.Fatalf("%s read %d times, want once", name, tree.reads[name])
		}
	}
}

func TestIndexedPackageTreeLoadsOnlyRequestedPackageOnce(t *testing.T) {
	tree := &countingFS{FS: fstest.MapFS{
		"alpha/alpha.mgo":         {Data: []byte("package alpha\n")},
		"alpha/data.txt":          {Data: []byte("alpha")},
		"alpha/assets/.hidden":    {Data: []byte("hidden")},
		"alpha/_ignored/code.mgo": {Data: []byte("package ignored\n")},
		"beta/beta.mgo":           {Data: []byte("package beta\n")},
	}, reads: map[string]int{}}
	sources, err := DiscoverIndexedPackageTree(tree, ".")
	if err != nil {
		t.Fatal(err)
	}
	if tree.reads["alpha/alpha.mgo"] != 0 || tree.reads["beta/beta.mgo"] != 0 {
		t.Fatalf("indexing read source contents: %v", tree.reads)
	}
	pkg, ok, err := sources.Package("alpha")
	if err != nil || !ok {
		t.Fatalf("load alpha: ok=%t err=%v", ok, err)
	}
	foundHidden := false
	for _, resource := range pkg.Resources {
		foundHidden = foundHidden || resource.Path == "assets/.hidden"
	}
	if !foundHidden {
		t.Fatalf("hidden embed resource missing from indexed package: %#v", pkg.Resources)
	}
	if _, ok, err := sources.Package("alpha/_ignored"); err != nil || ok {
		t.Fatalf("hidden source directory became a package: ok=%t err=%v", ok, err)
	}
	if tree.reads["alpha/alpha.mgo"] != 1 || tree.reads["alpha/data.txt"] != 1 || tree.reads["beta/beta.mgo"] != 0 {
		t.Fatalf("unexpected package reads after alpha: %v", tree.reads)
	}
	if _, ok, err := sources.Package("alpha"); err != nil || !ok {
		t.Fatalf("reload alpha: ok=%t err=%v", ok, err)
	}
	if tree.reads["alpha/alpha.mgo"] != 1 || tree.reads["alpha/data.txt"] != 1 {
		t.Fatalf("cached package was read again: %v", tree.reads)
	}
}

func TestFilesystemDiscoverySharesFileBoundaries(t *testing.T) {
	for _, discover := range []struct {
		name string
		load func(fs.FS, string, string) (SourceSet, error)
	}{{"eager", DiscoverSourceTree}, {"indexed", DiscoverIndexedSourceTree}} {
		t.Run(discover.name, func(t *testing.T) {
			snapshot, err := discover.load(fstest.MapFS{
				"main.mgo":        {Mode: fs.ModeSymlink},
				"pipe.mgo":        {Mode: fs.ModeNamedPipe},
				".git/hidden.mgo": {Data: []byte("package hidden\n")},
				".cache/data.bin": {Data: []byte{0, 255}},
				"real.mgo":        {Data: []byte("package main\n")},
			}, ".", "example.com/project")
			if err != nil {
				t.Fatal(err)
			}
			pkg, ok, err := snapshot.Package("example.com/project")
			if err != nil || !ok || len(pkg.Files) != 1 || pkg.Files[0].Path != "real.mgo" {
				t.Fatalf("source boundaries: ok=%t err=%v package=%#v", ok, err, pkg)
			}
			var resources []string
			for _, resource := range pkg.Resources {
				resources = append(resources, resource.Path)
			}
			if !reflect.DeepEqual(resources, []string{".cache/data.bin", "real.mgo"}) {
				t.Fatalf("resources: %v", resources)
			}
		})
	}
}

func TestIndexedTreeSharesNestedResourcesWithinReadBudget(t *testing.T) {
	tree := &countingFS{FS: fstest.MapFS{
		"main.mgo":      {Data: []byte("package main\n")},
		"lib/lib.mgo":   {Data: []byte("package lib\n")},
		"lib/data.txt":  {Data: []byte("asset")},
		"skip/data.txt": {Data: []byte("x")},
	}, reads: map[string]int{}}
	sources, err := DiscoverIndexedSourceTreeWithLimits(tree, ".", "example", Limits{MaxResourceBytes: 6})
	if err != nil {
		t.Fatal(err)
	}
	root, found, err := sources.Package("example")
	if err != nil || !found {
		t.Fatalf("root: %t, %v", found, err)
	}
	for _, resource := range root.Resources {
		clear(resource.Data)
	}
	child, found, err := sources.Package("example/lib")
	if err != nil || !found || len(child.Resources) != 2 || string(child.Resources[0].Data) != "asset" {
		t.Fatalf("child resources: %+v, %t, %v", child.Resources, found, err)
	}
	if tree.reads["lib/data.txt"] != 1 || tree.reads["lib/lib.mgo"] != 1 {
		t.Fatalf("overlapping package sources were read again: %v", tree.reads)
	}
}

func TestBuildIndexFreezesOnlySelectedInputs(t *testing.T) {
	disk := fstest.MapFS{
		"main.mgo":      {Data: []byte("package main\nimport _ \"app/lib\"\n//go:embed lib/lib.mgo lib/data.txt\nvar files string\n")},
		"main_test.mgo": {Data: []byte("package main\n//go:embed tests.txt\nvar data string\n")},
		"other.mgo":     {Data: []byte("//go:build extra\n\npackage main\n//go:embed other.txt\nvar extra string\n")},
		"lib/lib.mgo":   {Data: []byte("package lib\n//go:embed data.txt\nvar data string\n")},
		"lib/data.txt":  {Data: []byte("value")},
		"bad/bad.mgo":   {Data: []byte("not a package")},
		"other.txt":     {Data: []byte("disabled")},
		"tests.txt":     {Data: []byte("tests")},
	}
	tree := &countingFS{FS: disk, reads: map[string]int{}}
	index, err := IndexLibrary(tree, "app")
	if err != nil {
		t.Fatal(err)
	}
	limits := Limits{MaxResourceBytes: 5, MaxFiles: 4}
	graph := func() string {
		sources, err := index.ForBuild(target.Target{}, limits)
		if err != nil {
			t.Fatal(err)
		}
		result, err := LoadHeadersWithLimits("app", sources, target.Target{}, limits)
		if err != nil || len(result.Diagnostics) != 0 {
			t.Fatalf("headers %v %v", err, result.Diagnostics)
		}
		if _, _, err = sources.Package("app/lib"); err != nil {
			t.Fatal(err)
		}
		return result.Hash
	}
	original := graph()
	if !reflect.DeepEqual(tree.reads, map[string]int{"main.mgo": 1, "other.mgo": 1, "lib/lib.mgo": 1, "lib/data.txt": 1}) {
		t.Fatalf("read count %v", tree.reads)
	}
	disk["bad/bad.mgo"].Data = []byte("package bad\n")
	if graph() != original {
		t.Fatal("unrelated package changed graph identity")
	}
	disk["lib/data.txt"].Data = []byte("new")
	if graph() == original {
		t.Fatal("embedded resource did not invalidate graph")
	}
	sources, err := index.ForBuild(target.Target{}, Limits{MaxResourceBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	pkg, _, err := PackageWithTests(sources, "app")
	if err != nil || len(pkg.TestFiles) != 1 || tree.reads["tests.txt"] != 1 || tree.reads["other.txt"] != 0 {
		t.Fatalf("test variant %v %v", tree.reads, err)
	}
}

func TestOverlaySelectsResourcesBeforeFirstRead(t *testing.T) {
	tree := &countingFS{FS: fstest.MapFS{
		"main.mgo":    {Data: []byte("package main\n//go:embed old.txt\nvar f string\n")},
		"old.txt":     {Data: []byte("larger than the current budget")},
		"new.txt":     {Data: []byte("new")},
		"new/sub.txt": {Data: []byte("sub")},
	}, reads: map[string]int{}}
	index, err := IndexLibrary(tree, "app")
	if err != nil {
		t.Fatal(err)
	}
	sources, err := index.ForBuild(target.Target{}, Limits{MaxResourceBytes: 6})
	if err != nil {
		t.Fatal(err)
	}
	view, err := Overlay(sources, []SourceChange{
		{ModulePath: "app", Path: "main.mgo", Text: "package main\n//go:embed new.txt new/new.mgo\nvar f string\n"},
		{ModulePath: "app/new", Path: "new/new.mgo", Text: "package new\n//go:embed sub.txt\nvar f string\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for module, count := range map[string]int{"app": 2, "app/new": 1} {
		pkg, ok, err := view.Package(module)
		if err != nil || !ok || len(pkg.Resources) != count {
			t.Fatalf("%s resources=%v, %v", module, pkg.Resources, err)
		}
	}
	root, _, _ := view.Package("app")
	child, _, _ := view.Package("app/new")
	if string(root.Resources[1].Data) != child.Files[0].Text {
		t.Fatal("embedded source differs from the unsaved buffer")
	}
	if !reflect.DeepEqual(tree.reads, map[string]int{"new.txt": 1, "new/sub.txt": 1}) {
		t.Fatal(tree.reads)
	}
}

func TestOverlayUpdatesEmbeddedSourceInUneditedPackage(t *testing.T) {
	tree := &countingFS{FS: fstest.MapFS{
		"main.mgo":        {Data: []byte("package main\nimport _ \"embed\"\n//go:embed lib/*.mgo\nvar f string\n")},
		"lib/lib.mgo":     {Data: []byte("package lib\n")},
		"other/other.mgo": {Data: []byte("package other\n")},
	}, reads: map[string]int{}}
	index, err := IndexLibrary(tree, "app")
	if err != nil {
		t.Fatal(err)
	}
	base, err := index.ForBuild(target.Target{}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	const edit = "package lib\nconst Value = 42\n"
	view, err := Overlay(base, []SourceChange{{ModulePath: "app/lib", Path: "lib/lib.mgo", Text: edit}})
	if err != nil {
		t.Fatal(err)
	}
	pkg, _, err := view.Package("app")
	if err != nil || len(pkg.Resources) != 1 || string(pkg.Resources[0].Data) != edit {
		t.Fatalf("embedded file %v, %v", pkg.Resources, err)
	}
	if tree.reads["lib/lib.mgo"] != 0 || tree.reads["other/other.mgo"] != 0 {
		t.Fatal(tree.reads)
	}
	clear(pkg.Resources[0].Data)
	again, _, err := view.Package("app")
	if err != nil || string(again.Resources[0].Data) != edit {
		t.Fatal(again.Resources, err)
	}
	original, _, err := base.Package("app")
	if err != nil || string(original.Resources[0].Data) != "package lib\n" {
		t.Fatal(original.Resources, err)
	}
}
