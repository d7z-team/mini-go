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
asm op double(rows []Pair[int]) { version 1; cost 8; limit rows, 128; write rows.Right }
`)
	writeCommandFile(t, dir, "app.mgo", `package app
import v "example.org/test/ops"
func Main() int {
 rows:=[]v.Pair[int]{{Right: 7}}
 return asm { v.double rows; yield rows[0].Right } else { yield 0 }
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
	for name, field := range map[string]string{"ops.go": "DoubleFieldRowsRight = 1", "ops.rs": "DOUBLE_FIELD_ROWS_RIGHT: usize = 1", "ops.ts": "DoubleFieldRowsRight = 1"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Contains(data, []byte(c.Key)) || !bytes.Contains(data, []byte(c.Fingerprint)) || !bytes.Contains(data, []byte(field)) {
			t.Fatalf("%s: %v\n%s", name, err, data)
		}
	}
}

func TestASMGenerateTargetNames(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "ops.mgo", `package ops
asm op sum_u32(x int) int { version 1; cost 1 }
asm op SUM_U32(x int) int { version 1; cost 1 }
`)
	args := []string{"-C", dir, "asm", "generate", "-module", "example/ops"}
	if err := runCLI(append(args, "-go-out", "ops.go", "."), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCLI(append(args, "-rust-out", "ops.rs", "."), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "SUM_U32_SPEC") {
		t.Fatalf("Rust identifier collision: %v", err)
	}
}

func TestASMGenerateProjectionNames(t *testing.T) {
	dir := t.TempDir()
	const decl = `package ops
type Nested struct { P int; B int }
type Row struct { P int; A Nested; A_B int }
asm op total(rows []Row) int { version 1; cost 8; limit rows, 128; read rows.A.B; read rows.A.P }`
	args := []string{"-C", dir, "asm", "generate", "-module", "example/ops", "-go-out", "ops.go", "."}
	writeCommandFile(t, dir, "ops.mgo", decl)
	if err := runCLI(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	writeCommandFile(t, dir, "ops.mgo", strings.Replace(decl, "rows.A.P", "rows.A_B", 1))
	if err := runCLI(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "TotalFieldRowsAB") {
		t.Fatalf("ambiguous generated field: %v", err)
	}
}
