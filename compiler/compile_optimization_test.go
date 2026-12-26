package compiler

import (
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestCompileOptimizationLevelsPreserveExportsAndSymbols(t *testing.T) {
	input := SourcePackage{
		ModulePath: "example/main",
		Files: []SourceFile{{Path: "main.mgo", Text: `package main
func target() int { return 1 }
func Wrapper() int {
	value := target()
	if value > 0 {
		inner := value + 1
		return inner
	}
	return value
}
`}},
	}
	var exportHash string
	for level := OptimizationNone; level <= OptimizationFull; level++ {
		result, err := compileTestPackageAtLevel(input, level)
		if err != nil || !result.OK() {
			t.Fatalf("compile O%d: diagnostics=%#v err=%v", level, result.Diagnostics, err)
		}
		data := result.Cached.CopyExports()
		if want := level == OptimizationFull; (len(data.InlineBodies) > 0) != want || (len(data.FunctionEffects) > 0) != want {
			t.Fatalf("O%d exported %d bytes of inline bodies and %d effect summaries", level, len(data.InlineBodies), len(data.FunctionEffects))
		}
		if err := ir.ValidateArtifact(&result.Artifact); err != nil {
			t.Fatalf("validate O%d: %v", level, err)
		}
		if level == OptimizationNone {
			exportHash = data.ExportHash
		} else if data.ExportHash != exportHash {
			t.Fatalf("O%d changed export hash: %s != %s", level, data.ExportHash, exportHash)
		}
		wrapper, wrapperSymbols, ok := artifactFunctionByName(result.Artifact, result.Cached.CopySymbols(), "Wrapper")
		if !ok || wrapperSymbols.Declaration == nil || len(wrapperSymbols.Scopes) < 2 {
			t.Fatalf("O%d wrapper symbol metadata = %#v", level, wrapperSymbols)
		}
		foundScopedLocal := false
		for _, local := range wrapperSymbols.Locals {
			if local.Name == "inner" && local.Scope != 0 && local.Declaration != nil {
				foundScopedLocal = true
			}
		}
		if !foundScopedLocal {
			t.Fatalf("O%d nested local metadata = %#v; code=%#v", level, wrapperSymbols.Locals, wrapper.Locals)
		}
	}
}
