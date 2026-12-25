package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestASMGenerateMaterializedContract(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "ops/ops.mgo", `package ops
type Pair[T any] struct{ Left, Right T }
asm op double(rows []Pair[int])
`)
	writeCommandFile(t, dir, "app.mgo", `package app
import v "example.org/test/ops"
func Main() int {
	rows := []v.Pair[int]{{Right: 7}}
	asm v.double rows
	return rows[0].Right
}
`)
	var diagnostics bytes.Buffer
	for _, args := range [][]string{
		{"asm", "generate", "-module", "example.org/test", "-go-out", "ops.go", "-rust-out", "ops.rs", "-ts-out", "ops.ts", "./ops"},
		{"build", "-module", "example.org/test", "-entry", "main=Main", "-o", "app.json", "."},
	} {
		if err := runCLI(append([]string{"-C", dir}, args...), io.Discard, &diagnostics); err != nil {
			t.Fatalf("%v: %v %s", args, err, diagnostics.String())
		}
	}
	file, err := os.Open(filepath.Join(dir, "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	image, err := bytecode.ReadExecutionImage(file, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := bytecode.DecodeJSON(image.Packages[image.Root].Artifact)
	if err != nil || len(pkg.Instructions) != 1 {
		t.Fatalf("contract: %v %v", pkg.Instructions, err)
	}
	c := pkg.Instructions[0]
	for name, slot := range map[string]string{"ops.go": "DoubleInputRows = 0", "ops.rs": "DOUBLE_INPUT_ROWS: usize = 0", "ops.ts": "DoubleInputRows = 0"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Contains(data, []byte(c.Key)) || !bytes.Contains(data, []byte(c.Fingerprint)) || !bytes.Contains(data, []byte(slot)) {
			t.Fatalf("%s: %v\n%s", name, err, data)
		}
	}
}

func TestASMGenerateRuntimeBindings(t *testing.T) {
	dir := t.TempDir()
	args := []string{"-C", dir, "asm", "generate", "-runtime", "-go-out", "ops.go", "-rust-out", "ops.rs", "-ts-out", "ops.ts", "vm/asm/ops"}
	if err := runCLI(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"ops.go": "runtime/standard_generated.go",
		"ops.rs": "playground/runtime-rust/src/standard_generated.rs",
		"ops.ts": "playground/runtime-typescript/src/vm/standard.generated.ts",
	} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join("../..", path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date, run make generate", path)
		}
	}
}

func TestASMGenerateTargetNames(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "ops.mgo", `package ops
asm op sum_u32(x int) int
asm op SUM_U32(x int) int
`)
	args := []string{"-C", dir, "asm", "generate", "-module", "example/ops"}
	if err := runCLI(append(args, "-go-out", "ops.go", "."), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCLI(append(args, "-rust-out", "ops.rs", "."), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "SUM_U32_SPEC") {
		t.Fatalf("Rust identifier collision: %v", err)
	}
}
