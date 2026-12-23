package minigo_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib"
)

func TestLibraryRequirementsFollowPackageImports(t *testing.T) {
	base, err := minigo.NewStandardLibrary("extras", fstest.MapFS{
		"strings/extra.mgo": {Data: []byte("package strings\nconst Extra = 1\n")},
		"custom/value.mgo":  {Data: []byte("package custom\nfunc Value() int { return 42 }\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	requirements := map[string][]minigo.HostCapability{"custom": {" custom-host ", "shared"}}
	extended, err := base.WithRequirements(requirements)
	if err != nil {
		t.Fatal(err)
	}
	requirements["custom"][0] = "changed"
	metrics, err := minigo.NewStandardLibrary("metrics", fstest.MapFS{
		"custom/metrics.mgo": {Data: []byte("package custom\nconst Metric = 1\n")},
	}, "shared", "telemetry")
	if err != nil {
		t.Fatal(err)
	}
	metrics, err = metrics.WithRequirements(map[string][]minigo.HostCapability{"custom": {"metrics"}})
	if err != nil {
		t.Fatal(err)
	}
	module, err := minigo.NewModuleLibrary("sdk", "example.org/sdk", fstest.MapFS{
		"data/value.mgo": {Data: []byte("package data\nimport \"custom\"\nfunc Value() int { return custom.Value() }\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	module, err = module.WithRequirements(map[string][]minigo.HostCapability{"example.org/sdk/data": {"sdk"}})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := workspace.DiscoverSourceTree(fstest.MapFS{
		"pure/main.mgo": {Data: []byte("package pure\nimport \"strings\"\nfunc Value() string { return strings.TrimSpace(\" x \") }\n")},
		"app/main.mgo":  {Data: []byte("package app\nimport \"example.org/sdk/data\"\nfunc Value() int { return data.Value() }\n")},
	}, ".", "example.org")
	if err != nil {
		t.Fatal(err)
	}
	backend := cache.NewMemoryBackend()
	all := []minigo.Library{metrics, module, extended}
	for _, test := range []struct {
		libs []minigo.Library
		want []string
	}{
		{[]minigo.Library{module, base}, []string{"sdk"}},
		{all, []string{"custom-host", "metrics", "sdk", "shared", "telemetry"}},
		{all[1:], []string{"custom-host", "sdk", "shared"}},
	} {
		libraries, err := minigo.NewLibrarySet(test.libs...)
		if err != nil {
			t.Fatal(err)
		}
		engine, err := minigo.New(minigo.Config{Sources: sources, Libraries: libraries, Cache: backend})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		want := stdlib.HostCapabilities()
		for _, name := range test.want {
			want = append(want, minigo.HostCapability(name))
		}
		slices.Sort(want)
		got := engine.AvailableHostCapabilities()
		if !slices.Equal(got, want) {
			t.Fatalf("available services = %v, want %v", got, want)
		}
		got[0] = "changed"
		if engine.AvailableHostCapabilities()[0] == "changed" {
			t.Fatal("AvailableHostCapabilities exposed mutable engine state")
		}
		checkProgramRequirements(t, engine, "example.org/app", test.want)
		checkProgramRequirements(t, engine, "example.org/pure", nil)
	}
}

func checkProgramRequirements(t *testing.T, engine *minigo.Engine, root string, required []string) {
	t.Helper()
	program, result, err := engine.Compile(root, minigo.EntryPoint{Name: "value", Function: "Value"})
	if err != nil || !result.OK() {
		t.Fatalf("compile %s: %v, %v", root, result.Diagnostics, err)
	}
	if got := program.RequiredHostCapabilities(); !slices.Equal(got, required) {
		t.Fatalf("%s required services = %v, want %v", root, got, required)
	}
}

func TestLibraryRequirementsValidatePackageAndService(t *testing.T) {
	module, err := minigo.NewModuleLibrary("sdk", "example.org/sdk", fstest.MapFS{
		"client.mgo": {Data: []byte("package sdk\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []map[string][]minigo.HostCapability{
		{"sdk": {"data"}},
		{"example.org/sdk": {" "}},
		{"example.org/sdk": {"data", " data "}},
	} {
		if _, err := module.WithRequirements(req); err == nil {
			t.Errorf("accepted invalid requirements %v", req)
		}
	}
}

func TestEngineTestRequiresLibraryServices(t *testing.T) {
	library, err := minigo.NewStandardLibrary("custom", fstest.MapFS{
		"custom/value.mgo": {Data: []byte("package custom\nfunc Value() int { return 42 }\n")},
		"custom/value_test.mgo": {Data: []byte(`package custom
import "testing"
func TestValue(t *testing.T) { if Value() != 42 { t.Fatal("wrong value") } }
`)},
	}, "custom-host")
	if err != nil {
		t.Fatal(err)
	}
	libraries, err := minigo.NewLibrarySet(library)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := minigo.New(minigo.Config{Sources: workspace.MemorySourceSet{}, Libraries: libraries})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	_, _, err = engine.Test(t.Context(), "custom", nil, runtime.InstanceOptions{})
	if err == nil || !strings.Contains(err.Error(), "custom-host") {
		t.Fatalf("missing test service: %v", err)
	}
	bridge := engineTestBridge{capabilities: []string{"custom-host"}}
	_, result, err := engine.Test(t.Context(), "custom", nil, runtime.InstanceOptions{FFI: bridge})
	if err != nil || !result.OK() || len(result.Tests) != 1 {
		t.Fatalf("test with service: %v, %v, %v", result.Tests, result.Diagnostics, err)
	}
}

func TestEngineRejectsRegisteredPackageOwnershipConflict(t *testing.T) {
	module, err := minigo.NewModuleLibrary("duplicate", "example.com/application", fstest.MapFS{
		"main.mgo": {Data: []byte("package application\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	libraries, err := minigo.NewLibrarySet(module)
	if err != nil {
		t.Fatal(err)
	}
	sources, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{{
		ModulePath: "example.com/application", Files: []source.File{{Path: "main.mgo", Text: "package application\n"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := minigo.New(minigo.Config{Sources: sources, Libraries: libraries}); err == nil {
		t.Fatal("engine accepted two owners for one package")
	}
}

func TestLibraryUsesEachEngineInputBudget(t *testing.T) {
	library, err := minigo.NewModuleLibrary("assets", "assets", fstest.MapFS{
		"lib.mgo":     {Data: []byte("package assets\nimport _ \"embed\"\n//go:embed data.txt\nvar Data string\n")},
		"data.txt":    {Data: []byte("12345")},
		"ignored.bin": {Data: []byte("not an input")},
	})
	if err != nil {
		t.Fatal(err)
	}
	libs, err := minigo.NewLibrarySet(library)
	if err != nil {
		t.Fatal(err)
	}
	app, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{{Path: "main.mgo", Text: "package main\nimport \"assets\"\nfunc main(){println(assets.Data)}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, maxBytes := range []int{4, 5} {
		engine, err := minigo.New(minigo.Config{Sources: app, Libraries: libs, Limits: compiler.Limits{MaxResourceBytes: maxBytes}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := engine.Check("app")
		engine.Close()
		if err != nil || result.OK() != (maxBytes == 5) {
			t.Fatalf("budget %d, diagnostics=%v err=%v", maxBytes, result.Diagnostics, err)
		}
	}
}
