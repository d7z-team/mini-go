package compiler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/target"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func linkProgram(ctx context.Context, action cache.PrepareAction, packages map[string]cache.CompiledPackage, optimization OptimizationLevel, includeSymbols bool) (ir.ExecutionImage, *ir.ProgramSymbols, error) {
	if err := ctx.Err(); err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	normalizedTarget, err := target.Normalize(action.Target)
	if err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	root := action.Root
	if root == "" {
		return ir.ExecutionImage{}, nil, errors.New("linker requires root module")
	}
	if _, ok := packages[root]; !ok {
		return ir.ExecutionImage{}, nil, fmt.Errorf("linker root module %q is missing", root)
	}
	selections := slices.Clone(action.Entries)
	slices.SortFunc(selections, func(a, b cache.EntryPoint) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ModulePath, b.ModulePath), strings.Compare(a.Function, b.Function))
	})
	entries := make([]ir.Entry, 0, len(selections))
	for i, entry := range selections {
		if entry.Name == "" || entry.ModulePath == "" || entry.Function == "" {
			return ir.ExecutionImage{}, nil, fmt.Errorf("entry %d is incomplete", i)
		}
		if entry.ModulePath != root {
			return ir.ExecutionImage{}, nil, fmt.Errorf("entry %q must belong to root module %q", entry.Name, root)
		}
		functionID, ok := packages[entry.ModulePath].FunctionID(entry.Function)
		if !ok {
			return ir.ExecutionImage{}, nil, fmt.Errorf("entry %q references unknown function %s.%s", entry.Name, entry.ModulePath, entry.Function)
		}
		if i != 0 && selections[i-1].Name == entry.Name {
			return ir.ExecutionImage{}, nil, fmt.Errorf("duplicate entry name %q", entry.Name)
		}
		entries = append(entries, ir.Entry{Name: entry.Name, ModulePath: entry.ModulePath, FunctionID: functionID})
	}

	modules := make(map[string]ir.Artifact, len(packages))
	for path, pkg := range packages {
		if err := ctx.Err(); err != nil {
			return ir.ExecutionImage{}, nil, err
		}
		modules[path] = pkg.Code().Copy()
	}
	if err := validateLinkedReferences(ctx, modules, false); err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	artifacts, err := retainReachableCode(ctx, modules, entries)
	if err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	// A caller needs only its own references. Each defining package also
	// supplies the contracts referenced by the rest of the reachable program.
	usedOps := make(map[string]map[string]bool)
	methods := make(map[string][]string, len(artifacts))
	for path, artifact := range artifacts {
		if len(artifact.Instructions) > 0 {
			usedOps[path] = artifact.InstructionReferences()
		}
		for _, function := range artifact.Functions {
			methods[path] = append(methods[path], function.ID)
		}
	}
	for path, ops := range usedOps {
		for key := range ops {
			if owner, _, ok := strings.Cut(key, "#"); ok && owner != path && usedOps[owner] != nil {
				usedOps[owner][key] = true
			}
		}
	}
	methodTargets, err := ir.NewFunctionSet(methods)
	if err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	archives := make(map[string]ir.PackageArchive, len(artifacts))
	linked := make(map[string]ir.Package, len(artifacts))
	_, reflectUsed := artifacts["reflect"]
	for _, item := range action.Artifacts {
		if err := ctx.Err(); err != nil {
			return ir.ExecutionImage{}, nil, err
		}
		modulePath := item.ModulePath
		artifact := artifacts[modulePath]
		selection := ir.PackageSelection{
			Methods: methodTargets, Reflection: reflectUsed, Instructions: usedOps[modulePath],
			Requirements: make(map[string][]string, len(artifact.Requirements)),
		}
		for _, function := range artifact.Functions {
			selection.Functions = append(selection.Functions, function.ID)
		}
		for _, export := range artifact.Exports {
			selection.Exports = append(selection.Exports, export.Name)
		}
		for _, requirement := range artifact.Requirements {
			selection.Requirements[requirement.ModulePath] = requirement.Exports
		}
		pkg, err := packages[modulePath].Code().Select(selection)
		if err != nil {
			return ir.ExecutionImage{}, nil, err
		}
		linked[modulePath] = pkg
		archives[modulePath] = pkg.Archive()
	}
	if err := ir.ValidatePackageAssembly(linked, entries); err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	image := ir.ExecutionImage{
		Format: ir.ExecutionFormat, Version: ir.ExecutionVersion,
		CompilerID: action.Compiler, ContractID: action.Contract,
		CodeMode: ir.CodeMode(action.CodeMode),
		Target:   normalizedTarget,
		Root:     root,
		Entries:  entries, Capabilities: action.Capabilities, Packages: archives,
	}
	if image.CompilerID == "" || image.ContractID == "" {
		return ir.ExecutionImage{}, nil, errors.New("linker requires compiler and contract identities")
	}
	image.Hash, err = ir.HashExecutionImage(image)
	if err != nil {
		return ir.ExecutionImage{}, nil, err
	}
	if !includeSymbols {
		return image, nil, nil
	}
	symbols, err := linkProgramSymbols(ctx, image, artifacts, packages, optimization)
	return image, symbols, err
}

func linkProgramSymbols(ctx context.Context, image ir.ExecutionImage, artifacts map[string]ir.Artifact, source map[string]cache.CompiledPackage, optimization OptimizationLevel) (*ir.ProgramSymbols, error) {
	symbols := ir.ProgramSymbols{
		Format: ir.SymbolsFormat, Version: ir.SymbolsVersion, CompilerID: image.CompilerID,
		ContractID: ir.SymbolsContract, ProgramHash: image.Hash, Optimization: uint8(optimization),
		Packages: make(map[string]ir.PackageSymbols, len(image.Packages)),
	}
	for modulePath, archive := range image.Packages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		artifact, ok := artifacts[modulePath]
		if !ok {
			var err error
			artifact, err = ir.DecodeJSON(archive.Artifact)
			if err != nil {
				return nil, fmt.Errorf("decode linked package %s: %w", modulePath, err)
			}
		}
		pkg := retainPackageSymbols(source[modulePath].CopySymbols(), artifact)
		pkg.CodeHash = archive.ArtifactHash
		symbols.Packages[modulePath] = pkg
	}
	var err error
	symbols.Hash, err = ir.HashProgramSymbols(symbols)
	if err != nil {
		return nil, err
	}
	if err := ir.ValidateProgramSymbols(&image, &symbols); err != nil {
		return nil, err
	}
	return &symbols, nil
}

func retainPackageSymbols(symbols ir.PackageSymbols, artifact ir.Artifact) ir.PackageSymbols {
	functions := make(map[string]struct{}, len(artifact.Functions))
	for _, function := range artifact.Functions {
		functions[function.ID] = struct{}{}
	}
	globals := make(map[string]struct{}, len(artifact.Globals))
	for _, global := range artifact.Globals {
		globals[global.ID] = struct{}{}
	}
	out := symbols
	out.Functions = make([]ir.FunctionSymbols, 0, len(artifact.Functions))
	for _, function := range symbols.Functions {
		if _, ok := functions[function.ID]; ok {
			out.Functions = append(out.Functions, function)
		}
	}
	out.Globals = make([]ir.GlobalSymbol, 0, len(artifact.Globals))
	for _, global := range symbols.Globals {
		if _, ok := globals[global.ID]; ok {
			out.Globals = append(out.Globals, global)
		}
	}
	return out
}

func retainReachableModules(ctx context.Context, source map[string]cache.CompiledPackage, root string) (map[string]cache.CompiledPackage, error) {
	retained := make(map[string]cache.CompiledPackage)
	queue := []string{root}
	for next := 0; next < len(queue); next++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		modulePath := queue[next]
		if _, ok := retained[modulePath]; ok {
			continue
		}
		artifact, ok := source[modulePath]
		if !ok {
			return nil, fmt.Errorf("linked package %q is missing", modulePath)
		}
		retained[modulePath] = artifact
		for _, requirement := range artifact.Code().Requirements() {
			if requirement.Kind == ir.RequirementSource {
				queue = append(queue, requirement.ModulePath)
			}
		}
	}
	return retained, nil
}
