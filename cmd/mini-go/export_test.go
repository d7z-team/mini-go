package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/service"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestBuildPublishesNamedEntriesAndMatchingDebugFiles(t *testing.T) {
	dir := t.TempDir()
	const source = "package probe\nfunc Answer() int { return 42 }\nfunc Next() int { return 43 }\n"
	writeCommandFile(t, dir, "main.mgo", source)
	args := []string{
		"-C", dir, "build", "-module", "probe", "-O", "0",
		"-o", "out/image", "-symbols-out", "out/symbols", "-sources-out", "out/sources",
		"-entry", "default=Answer", "-entry", "next=Next", ".",
	}
	var stderr bytes.Buffer
	if err := runCLI(args, nil, &stderr); err != nil {
		t.Fatalf("build: %v %s", err, &stderr)
	}
	var image bytecode.ExecutionImage
	var symbols bytecode.ProgramSymbols
	var sources map[string]service.BuildSource
	original := map[string][]byte{}
	for name, dest := range map[string]any{"image": &image, "symbols": &symbols, "sources": &sources} {
		data, err := os.ReadFile(filepath.Join(dir, "out", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dest); err != nil {
			t.Fatal(err)
		}
		original[name] = data
	}
	if sources["mini-go://probe/main.mgo"] != (service.BuildSource{Module: "probe", Path: "main.mgo", Text: source}) {
		t.Fatalf("debug sources: %+v", sources)
	}
	program, err := runtime.LoadExecutionImage(image)
	if err != nil {
		t.Fatal(err)
	}
	program, err = program.WithSymbols(symbols)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	for entry, want := range map[string]int64{"default": 42, "next": 43} {
		result, err := instance.Call(t.Context(), entry)
		if err != nil || len(result.Values) != 1 {
			t.Fatalf("%s: %v, %v", entry, result, err)
		}
		if got, ok := result.Values[0].Int64(); !ok || got != want {
			t.Fatalf("%s = %v, want %v", entry, got, want)
		}
	}
	writeCommandFile(t, dir, "main.mgo", "package probe\nfunc Answer() int { return missing }")
	if err := runCLI(args, nil, &stderr); err == nil || !strings.Contains(stderr.String(), "missing") {
		t.Fatalf("invalid input: %v %s", err, &stderr)
	}
	for name, want := range original {
		got, err := os.ReadFile(filepath.Join(dir, "out", name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("failed build replaced %s: %v", name, err)
		}
	}
}

func TestBuildExplicitFilesExportsDefaultMain(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "main.mgo", "package main\nfunc main() { check() }")
	writeCommandFile(t, dir, "check.mgo", "package main\nfunc check() {}")
	var stderr bytes.Buffer
	if err := runCLI([]string{"-C", dir, "build", "-o", "image", "main.mgo", "check.mgo"}, nil, &stderr); err != nil {
		t.Fatalf("build: %v %s", err, &stderr)
	}
	data, err := os.ReadFile(filepath.Join(dir, "image"))
	if err != nil {
		t.Fatal(err)
	}
	var image bytecode.ExecutionImage
	if err := json.Unmarshal(data, &image); err != nil {
		t.Fatal(err)
	}
	program, err := runtime.LoadExecutionImage(image)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	if _, err := instance.CallMain(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestBuildRejectsAliasedOutputDestinations(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "main.mgo", "package main\nfunc main() {}\n")
	writeCommandFile(t, dir, "out/program.json", "previous deployment")
	output := filepath.Join(dir, "out", "program.json")
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(filepath.Dir(output), alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	err := runCLI([]string{
		"-C", dir, "build", "-o", output,
		"-symbols-out", filepath.Join(alias, "program.json"), "main.mgo",
	}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "duplicate output path") {
		t.Fatalf("build with shared output: %v", err)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "previous deployment" {
		t.Fatalf("build changed the existing output: %q, %v", data, err)
	}
}
