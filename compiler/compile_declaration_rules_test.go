package compiler

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
)

func TestCompileGlobalTypeFromForwardConstant(t *testing.T) {
	result, err := compileTestSource("example/scope", "scope.mgo", `
package main

const A = B + 1
const B = 41
var V = A

func Main() int64 {
	return int64(V)
}
`)
	if err != nil {
		t.Fatalf("compileTestSource failed: %v", err)
	}
	if len(result.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics, got %#v", result.Diagnostics)
	}
	if got := types.FormatWithTable(&result.Artifact.TypeTable, result.Artifact.Globals[0].Type); got != "Int" {
		t.Fatalf("global V type = %q, want Int", got)
	}
}

func TestCompilePackageRejectsFilePackageBlockConflict(t *testing.T) {
	result, err := compileTestPackage(SourcePackage{
		ModulePath: "example/scope",
		Files: []SourceFile{{
			Path: "a.mgo",
			Text: `package main
import fmt "example/fmt"
func Main() int64 { return 1 }
`,
		}, {
			Path: "b.mgo",
			Text: `package main
var fmt int64
`,
		}},
	})
	if err != nil {
		t.Fatalf("compileTestPackage failed: %v", err)
	}
	requireCompileDiagnostic(t, result.Diagnostics, "semantic.scope.file_package")
}
