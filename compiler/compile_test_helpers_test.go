package compiler

import (
	"context"
	"testing"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/compiler/workspace"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type (
	SourceFile    = source.File
	SourcePackage = workspace.SourcePackage
)

func functionOperations(t *testing.T, function ir.Function) []ir.Instruction {
	t.Helper()
	operations, err := function.Operations()
	if err != nil {
		t.Fatal(err)
	}
	return operations
}

type testCompilation struct {
	compiledPackage
	Artifact ir.Artifact
}

func requireArtifactHash(t *testing.T, result testCompilation) {
	t.Helper()
	hash, err := ir.Hash(&result.Artifact)
	if err != nil || hash != result.Cached.Hash() {
		t.Fatalf("artifact hash = %q, cached = %q, err = %v", hash, result.Cached.Hash(), err)
	}
}

func compileTestPackage(pkg SourcePackage) (testCompilation, error) {
	return compileTestPackageAtLevel(pkg, OptimizationDefault)
}

func compileTestPackageAtLevel(pkg SourcePackage, level OptimizationLevel) (testCompilation, error) {
	parsed, diagnostics, err := workspace.ParseOwnedPackageWithLimits(pkg, workspace.Limits{})
	if err != nil {
		return testCompilation{}, err
	}
	if len(diagnostics) != 0 {
		return testCompilation{compiledPackage: compiledPackage{Diagnostics: diagnostics}}, nil
	}
	c := workspaceCompiler{request: Request{Context: context.Background(), Limits: normalizeCompilerLimits(Limits{}), Optimization: level}}
	result, err := c.compileParsedPackage(parsed, nil)
	return testCompilation{compiledPackage: result, Artifact: result.Cached.Code().Copy()}, err
}

func compileTestSource(modulePath, path, source string) (testCompilation, error) {
	return compileTestPackage(SourcePackage{ModulePath: modulePath, Files: []SourceFile{{Path: path, Text: source}}})
}

func compileTestWorkspace(packages []SourcePackage) (Result, error) {
	sources, err := workspace.NewMemorySourceSet(packages)
	if err != nil {
		return Result{}, err
	}
	root := packages[len(packages)-1].ModulePath
	imported := map[string]struct{}{}
	packageNames := map[string]string{}
	for _, source := range packages {
		parsed, diagnostics, err := workspace.ParsePackage(source)
		if err != nil {
			return Result{}, err
		}
		if len(diagnostics) != 0 {
			return Result{Diagnostics: diagnostics}, nil
		}
		packageNames[source.ModulePath] = parsed.Program.Package
		for _, dependency := range parsed.Imports {
			imported[dependency] = struct{}{}
		}
	}
	var candidates []string
	for _, source := range packages {
		if _, ok := imported[source.ModulePath]; !ok {
			candidates = append(candidates, source.ModulePath)
		}
	}
	if len(candidates) == 1 {
		root = candidates[0]
	} else {
		for _, candidate := range candidates {
			if packageNames[candidate] == "main" {
				root = candidate
				break
			}
		}
	}
	return Compile(Request{Root: root, Sources: sources})
}

func artifactType(artifact ir.Artifact, name string) (types.TypeNode, bool) {
	for _, typ := range artifact.TypeTable.DefinedNamed(artifact.Module.Path) {
		if string(typ.Identity.DeclID) == name {
			return typ, true
		}
	}
	return types.TypeNode{}, false
}

func artifactFunctionByName(artifact ir.Artifact, symbols ir.PackageSymbols, name string) (ir.Function, ir.FunctionSymbols, bool) {
	functionID := ""
	var functionSymbols ir.FunctionSymbols
	for _, symbol := range symbols.Functions {
		if symbol.Name == name {
			functionID, functionSymbols = symbol.ID, symbol
			break
		}
	}
	for _, function := range artifact.Functions {
		if function.ID == functionID {
			return function, functionSymbols, true
		}
	}
	return ir.Function{Code: &ir.MicroCode{}}, ir.FunctionSymbols{}, false
}

func packageGlobalNames(symbols ir.PackageSymbols) map[string]string {
	out := make(map[string]string, len(symbols.Globals))
	for _, global := range symbols.Globals {
		out[global.ID] = global.Name
	}
	return out
}

func functionLocalNames(symbols ir.FunctionSymbols) map[string]string {
	out := make(map[string]string, len(symbols.Locals))
	for _, local := range symbols.Locals {
		out[local.ID] = local.Name
	}
	return out
}

func requireCompileDiagnostic(t *testing.T, diagnostics []source.Diagnostic, code string) {
	t.Helper()
	for _, diagnostic := range diagnostics {
		if string(diagnostic.Code) == code {
			return
		}
	}
	t.Fatalf("missing diagnostic %q: %#v", code, diagnostics)
}
