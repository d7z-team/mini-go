package compiler

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
)

func runGoSyntaxCases(t *testing.T, dir string, run func(*testing.T, Request, string)) {
	t.Helper()
	standard, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		t.Fatal(err)
	}
	cacheRoot, err := cache.ResolveDiskRoot("")
	if err != nil {
		t.Fatal(err)
	}
	store := cache.New(cache.NewDiskBackend(cacheRoot))
	files, err := filepath.Glob(filepath.Join("../testdata/syntax/oracle", dir, "*.mgo"))
	if err != nil || len(files) == 0 {
		t.Fatalf("load %s syntax corpus: %v, files=%d", dir, err, len(files))
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			request := syntaxRequest(string(text), Limits{}, standard)
			request.Cache = store
			run(t, request, string(text))
		})
	}
}

func TestGoSyntaxValid(t *testing.T) {
	runGoSyntaxCases(t, "valid", func(t *testing.T, request Request, _ string) {
		prepared, err := Prepare(request)
		if err != nil || !prepared.Checked.OK() || prepared.Image == nil {
			t.Fatalf("valid corpus failed: err=%v diagnostics=%#v", err, prepared.Checked.Diagnostics)
		}
	})
}

// Check the annotated cause and location independently of the CLI comparison.
func TestGoSyntaxDiagnostics(t *testing.T) {
	runGoSyntaxCases(t, "invalid", func(t *testing.T, request Request, text string) {
		checked, err := Check(request)
		if err != nil {
			t.Fatal(err)
		}
		annotated := false
		for i, line := range strings.Split(text, "\n") {
			_, code, ok := strings.Cut(line, "// ERROR ")
			if !ok {
				continue
			}
			annotated = true
			code = strings.TrimSpace(code)
			if !slices.ContainsFunc(checked.Diagnostics, func(d source.Diagnostic) bool {
				return d.Severity == source.SeverityError && d.Primary.Start.Line == i+1 && string(d.Code) == code
			}) {
				t.Errorf("missing %s on line %d: %v", code, i+1, checked.Diagnostics)
			}
		}
		if !annotated {
			t.Fatal("mark the offending line with // ERROR followed by the diagnostic code")
		}
	})
}
