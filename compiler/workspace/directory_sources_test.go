package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDirectorySourcesIndexOwnersAndSnapshot(t *testing.T) {
	app, dependency := t.TempDir(), t.TempDir()
	for _, root := range []string{app, dependency} {
		if err := os.Mkdir(filepath.Join(root, "nested"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "nested/value.mgo"), []byte("package nested\nconst Value = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := LoadSources(t.Context(), app, "app", []DirectorySource{{Module: "rules", Directory: dependency}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dependency, "nested/value.mgo")
	canonicalFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := loaded.Locations.Identity(file)
	if !ok || identity.ModulePath != "rules/nested" || identity.Path != "nested/value.mgo" {
		t.Fatalf("identity: %+v %v", identity, ok)
	}
	if got, ok := loaded.Locations.File(identity.ModulePath, identity.Path); !ok || got != canonicalFile {
		t.Fatalf("file: %q %v", got, ok)
	}
	if _, editable, _ := loaded.Documents.Package("rules/nested"); editable {
		t.Fatal("dependency is editable")
	}
	if err := os.WriteFile(file, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg, _, err := loaded.Sources.Package("rules/nested")
	if err != nil || pkg.Files[0].Text != "package nested\nconst Value = 1\n" {
		t.Fatalf("snapshot changed: %+v %v", pkg, err)
	}
	for _, source := range []DirectorySource{{Module: "other", Directory: app}, {Module: "other", Directory: filepath.Join(app, "nested")}, {Module: "app", Directory: dependency}} {
		if _, err := LoadSources(t.Context(), app, "app", []DirectorySource{source}); err == nil {
			t.Fatalf("ambiguous source accepted: %+v", source)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := LoadSources(canceled, app, "app", nil); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}

func TestLinkedWorkspaceKeepsProjectPaths(t *testing.T) {
	root, link := t.TempDir(), filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.mgo"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := IndexSources(t.Context(), link, "app", nil, IndexOptions{})
	if err != nil {
		t.Fatal(err)
	}
	file, ok := dir.Locations.File("app", "main.mgo")
	if !ok || dir.Root != link || file != filepath.Join(link, "main.mgo") {
		t.Fatalf("project root %q, file %q", dir.Root, file)
	}
	for _, path := range []string{file, filepath.Join(root, "main.mgo")} {
		if id, ok := dir.Locations.Identity(path); !ok || id != (SourceLocation{"app", "main.mgo"}) {
			t.Fatalf("identity for %s: %+v", path, id)
		}
	}
	if _, err := IndexSources(t.Context(), link, "app", []DirectorySource{{Module: "dep", Directory: root}}, IndexOptions{}); err == nil {
		t.Fatal("two modules claimed the same physical directory")
	}
	// A debugger can launch a named file and set a breakpoint by its real path.
	if err := os.Symlink(file, filepath.Join(root, "entry.mgo")); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}
	files, err := NewTreeSourceSet(CommandLinePackage, []TreeFile{{Path: "entry.mgo", Text: "package main\n"}})
	if err != nil {
		t.Fatal(err)
	}
	var locations SourceLocations
	if err := locations.Add(link, files); err != nil {
		t.Fatal(err)
	}
	if id, ok := locations.Identity(filepath.Join(root, "main.mgo")); !ok || id != (SourceLocation{CommandLinePackage, "entry.mgo"}) {
		t.Fatalf("named file identity: %+v", id)
	}
}

func TestDirectoryLoadsOnlySelectedResources(t *testing.T) {
	root := t.TempDir()
	pkgDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(filepath.Join(pkgDir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{
		"main.mgo":       "package sub\nimport _ \"embed\"\n//go:embed data/*.txt\nvar msg string\n",
		"main_test.mgo":  "package sub\nimport _ \"embed\"\n//go:embed data/.hidden\nvar secret string\n",
		"data/value.txt": "selected", "data/.hidden": "hidden", "data/output.bin": "",
	} {
		if err := os.WriteFile(filepath.Join(pkgDir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(pkgDir, "data/output.bin")
	if err := os.Truncate(output, DefaultMaxResourceBytes+1); err != nil {
		t.Fatal(err)
	}
	dir, err := LoadSources(t.Context(), root, "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	pkg, ok, err := dir.Sources.Package("app/sub")
	if !ok || err != nil {
		t.Fatalf("load sub: %v, %v", ok, err)
	}
	got := make(map[string]string)
	for _, file := range pkg.Resources {
		got[file.Path] = string(file.Data)
	}
	if got["data/value.txt"] != "selected" || got["data/.hidden"] != "hidden" {
		t.Fatalf("embedded files: %v", got)
	}
	if err := os.Rename(output, filepath.Join(pkgDir, "data/output.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSources(t.Context(), root, "app", nil); err == nil {
		t.Fatal("selected embedded data exceeded the resource budget")
	}
}

func TestSourcePrefixesRejectAmbiguousPaths(t *testing.T) {
	for _, prefix := range []string{"", "/root", "a/../b", "a//b", "a\\b", "a b", "a\x00b"} {
		if _, err := NewTreeSourceSet(prefix, nil); err == nil {
			t.Fatalf("invalid prefix accepted: %q", prefix)
		}
	}
	for _, prefix := range []string{"app", "company/rules", "rules/v2"} {
		if _, err := NewTreeSourceSet(prefix, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExactIndexFollowsProductionAndTestImports(t *testing.T) {
	root := t.TempDir()
	for file, text := range map[string]string{
		"cmd/main.mgo":      "package main\nimport _ \"app/lib\"\n",
		"cmd/main_test.mgo": "package main\nimport _ \"app/helper\"\n",
		"lib/lib.mgo":       "package lib\n",
		"lib/lib_test.mgo":  "package lib\nimport _ \"app/other\"\n",
		"helper/value.mgo":  "package helper\n",
		"other/unused.mgo":  "package other\n",
	} {
		name := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		opts  IndexOptions
		paths []string
	}{
		{IndexOptions{Patterns: []string{"./cmd"}}, []string{"app/cmd", "app/lib"}},
		{IndexOptions{Patterns: []string{"app/cmd"}, Tests: true}, []string{"app/cmd", "app/helper", "app/lib"}},
		{IndexOptions{Patterns: []string{"./cmd"}, Exclude: []string{"lib"}}, []string{"app/cmd"}},
		{IndexOptions{Patterns: []string{"./cmd"}, ExcludeChildren: []string{"."}}, nil},
		{IndexOptions{Exclude: []string{"other"}}, []string{"app/cmd", "app/helper", "app/lib"}},
	} {
		dir, err := IndexSources(t.Context(), root, "app", nil, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		got, err := dir.Sources.PackagePaths()
		if err != nil || !slices.Equal(got, tc.paths) {
			t.Fatalf("%+v => %v, %v", tc.opts, got, err)
		}
	}
}
