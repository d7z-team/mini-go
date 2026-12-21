package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestContractSpecWritesCurrentContract(t *testing.T) {
	output := filepath.Join(t.TempDir(), "bytecode.json")
	if err := runDevCLI([]string{"contract-spec", "-out", output}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var spec bytecode.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Format != bytecode.Format || spec.Version != bytecode.CurrentVersion || spec.OpcodeSet != bytecode.OpcodeSet {
		t.Fatalf("generated stale contract: %#v", spec)
	}
}

func TestDevCLIRejectsInvalidRequestsBeforeWriting(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "manifest.json")
	for _, name := range []string{"provider", "provider-patch"} {
		dir := filepath.Join(root, "source", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.mgo"), []byte("package main\nfunc Main() int { return 7 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"extra argument", []string{"rpc-fixtures", "-root", root, "extra"}, "positional"},
		{"fixture name", []string{"rpc-fixtures", "-root", root}, "provider-patch"},
		{"contract path", []string{"runtime-contract", "-root", "../..", "-out", path, "-vectors", path}, "duplicate output path"},
		{"unknown command", []string{"unknown"}, "unknown development command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
				t.Fatal(err)
			}
			err := runDevCLI(tc.args, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
				t.Errorf("original output was not preserved (size %d, error %v)", len(data), err)
			}
		})
	}
}
