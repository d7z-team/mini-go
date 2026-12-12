package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestAdaptStandardSourcePreservesNonImports(t *testing.T) {
	const input = `// Copyright example
//go:build purego

// Package sample mentions "internal/reflectlite".
package sample
import (
	"internal/reflectlite"
	alias "internal/byteorder"
	_ "example/notinternal/helper"
	_ "runtime"
)
const example = "internal/byteorder"
`
	const want = `// Copyright example
// Package sample mentions "internal/reflectlite".
package sample
import (
	reflectlite "reflect"
	alias "goimpl/byteorder"
	_ "example/notinternal/helper"
	_ "goimpl/runtime"
)
const example = "internal/byteorder"
`
	got, err := adaptStandardSource("sample.go", []byte(input))
	if err != nil || string(got) != want {
		t.Fatalf("adapt imports: %v\n%s", err, got)
	}
}

func TestPublishStandardLibraryChecksLocalChangesBeforeWriting(t *testing.T) {
	t.Chdir(t.TempDir())
	const previous = "package sample\n"
	const next = "package sample\nconst Value = 1\n"
	const local = "package sample\nconst Local = 2\n"
	const manifest = "stdlib/upstream/files.sha256"
	digest := sha256.Sum256([]byte(previous))
	initial := fmt.Sprintf("%x  a.mgo\n%x  b.mgo\n%x  old.mgo\n", digest, digest, digest)
	for path, data := range map[string]string{
		manifest:      initial,
		"stage/a.mgo": next, "stage/b.mgo": next,
		"stdlib/src/a.mgo": previous, "stdlib/src/b.mgo": local, "stdlib/src/old.mgo": previous,
	} {
		if err := writeGeneratedFile(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	publish := func() error {
		return publishStandardLibrary("stage", []string{"a.mgo", "b.mgo"}, []byte("license"))
	}
	if err := publish(); err == nil || !strings.Contains(err.Error(), "b.mgo") {
		t.Fatalf("local edit conflict: %v", err)
	}
	for path, want := range map[string]string{
		manifest: initial, "stdlib/src/a.mgo": previous, "stdlib/src/b.mgo": local, "stdlib/src/old.mgo": previous,
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("after conflict %s = %q, %v", path, got, err)
		}
	}
	if err := os.WriteFile("stdlib/src/b.mgo", []byte(next), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile("stdlib/src/a.mgo"); err != nil || string(got) != next {
		t.Fatalf("updated source = %q, %v", got, err)
	}
	if _, err := os.Stat("stdlib/src/old.mgo"); !os.IsNotExist(err) {
		t.Fatalf("retire unchanged source: %v", err)
	}
	if err := publish(); err != nil {
		t.Fatalf("replay: %v", err)
	}
}
