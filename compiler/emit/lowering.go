// Package emit converts typed HIR into validated bytecode artifacts and symbols.
package emit

import (
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/hir"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func Lower(program hir.Program) (ir.Artifact, error) {
	artifact, _, err := LowerUnvalidatedWithSymbols(program)
	if err != nil {
		return ir.Artifact{}, err
	}
	return artifact, ir.ValidateArtifact(&artifact)
}

// LowerUnvalidatedWithSymbols emits executable code and its optional source
// sidecar before catalog requirements are bound to final package hashes.
func LowerUnvalidatedWithSymbols(program hir.Program) (ir.Artifact, ir.PackageSymbols, error) {
	artifact := ir.NewArtifact(program.ModulePath, program.Package)
	artifact.Instructions = program.Instructions
	symbols := ir.PackageSymbols{ModulePath: program.ModulePath, SourceHash: program.DebugSourceHash}
	artifact.TypeTable.Nodes = append(artifact.TypeTable.Nodes, program.TypeTable.Nodes...)
	if err := artifact.TypeTable.Reindex(); err != nil {
		return ir.Artifact{}, ir.PackageSymbols{}, err
	}
	for _, file := range program.DebugFiles {
		symbols.Files = append(symbols.Files, ir.SourceFile{ID: file.ID, Path: file.Path, Hash: file.Hash})
	}
	for _, constant := range program.Constants {
		artifact.Constants = append(artifact.Constants, ir.Constant{
			ID:      constant.ID,
			Type:    constant.Type,
			Value:   constant.Value.Encode(&artifact.TypeTable, constant.Type, constant.Untyped),
			Untyped: constant.Untyped,
		})
	}
	for _, global := range program.Globals {
		artifact.Globals = append(artifact.Globals, ir.Global{
			ID: global.ID, Type: global.Type,
		})
		symbols.Globals = append(symbols.Globals, ir.GlobalSymbol{ID: global.ID, Name: global.Name})
	}
	emitter := newPackageEmitter(&artifact, program.Functions)
	for _, fn := range program.Functions {
		out := ir.Function{
			RequiredOps:  fn.RequiredOps,
			ID:           fn.ID,
			Signature:    fn.Signature,
			ResultLocals: append([]string(nil), fn.ResultLocals...),
			Upvalues:     lowerUpvalues(fn.Upvalues),
		}
		functionSymbols := ir.FunctionSymbols{
			ID: fn.ID, Name: fn.Name, Generated: fn.Generated, Declaration: lowerLocationPtr(fn.Declaration),
			Locals: lowerLocalSymbols(fn.Locals), Upvalues: lowerUpvalueSymbols(fn.Upvalues),
		}
		for _, scope := range fn.DebugScopes {
			functionSymbols.Scopes = append(functionSymbols.Scopes, ir.DebugScope{ID: scope.ID, Parent: scope.Parent})
		}
		code, err := emitter.lowerFunction(&fn, &functionSymbols)
		if err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		if err := forwardLocalOperands(&code, &fn, &artifact.TypeTable, &functionSymbols); err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		if err := directLocalResults(&code, &fn, &artifact.TypeTable, &functionSymbols); err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		flow, err := ir.AnalyzeControlFlow(&code)
		if err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		if err := allocateSlots(&code, flow); err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		if err := finalizeMicrocode(&code, &fn, artifact.Constants, &artifact.TypeTable, flow); err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		out.Code = &code
		out.Locals = lowerLocals(fn.Locals)
		normalizeFunctionSymbols(len(out.Code.Instructions), &functionSymbols)
		artifact.Functions = append(artifact.Functions, out)
		symbols.Functions = append(symbols.Functions, functionSymbols)
	}
	for _, export := range program.Exports {
		artifact.Exports = append(artifact.Exports, ir.Export{
			Name:    export.Name,
			Kind:    export.Kind,
			ID:      export.ID,
			Type:    export.Type,
			Untyped: export.Untyped,
		})
	}
	for _, requirement := range program.Requirements {
		artifact.Requirements = append(artifact.Requirements, ir.Requirement{
			Kind:       ir.RequirementKind(requirement.Kind),
			ModulePath: requirement.ModulePath,
			Exports:    append([]string(nil), requirement.Exports...),
		})
	}
	// Inlining may introduce queries or instruction uses from another package.
	// Keep every local definition for importers, but only referenced imports.
	if len(artifact.Instructions) != 0 {
		keep := artifact.InstructionReferences()
		for _, c := range artifact.Instructions {
			if strings.HasPrefix(c.Key, program.ModulePath+"#") {
				keep[c.Key] = true
			}
		}
		if err := artifact.RetainInstructions(keep); err != nil {
			return ir.Artifact{}, ir.PackageSymbols{}, err
		}
		artifact.Instructions = ir.CloneInstructions(artifact.Instructions)
	}
	return artifact, symbols, nil
}

func lowerLocals(locals []hir.Local) []ir.Local {
	out := make([]ir.Local, 0, len(locals))
	for _, local := range locals {
		out = append(out, ir.Local{ID: local.ID, Type: local.Type})
	}
	return out
}

func lowerLocationPtr(location *hir.Location) *ir.Location {
	if location == nil {
		return nil
	}
	lowered := lowerLocation(*location)
	return &lowered
}

func lowerUpvalues(upvalues []hir.Upvalue) []ir.Upvalue {
	out := make([]ir.Upvalue, 0, len(upvalues))
	for _, upvalue := range upvalues {
		out = append(out, ir.Upvalue{ID: upvalue.ID, Type: upvalue.Type})
	}
	return out
}

func lowerLocalSymbols(locals []hir.Local) []ir.LocalSymbol {
	out := make([]ir.LocalSymbol, 0, len(locals))
	for _, local := range locals {
		out = append(out, ir.LocalSymbol{Optimized: local.Optimized, ID: local.ID, Name: local.Name, Scope: local.Scope, Generated: local.Generated, Declaration: lowerLocationPtr(local.Declaration)})
	}
	return out
}

func lowerUpvalueSymbols(upvalues []hir.Upvalue) []ir.UpvalueSymbol {
	out := make([]ir.UpvalueSymbol, 0, len(upvalues))
	for _, upvalue := range upvalues {
		out = append(out, ir.UpvalueSymbol{ID: upvalue.ID, Name: upvalue.Name})
	}
	return out
}

func normalizeFunctionSymbols(instructionCount int, symbols *ir.FunctionSymbols) {
	if symbols == nil {
		return
	}
	inlineByPC := make(map[int]int)
	locationsByPC := make(map[int][]ir.Location, len(symbols.Locations))
	for _, location := range symbols.Locations {
		finalPC := location.PC
		if location.Inline != 0 {
			inlineByPC[finalPC] = location.Inline
		}
		seen := make(map[ir.Location]struct{}, len(locationsByPC[finalPC])+len(location.Points))
		for _, point := range locationsByPC[finalPC] {
			seen[point] = struct{}{}
		}
		for _, point := range location.Points {
			if _, duplicate := seen[point]; duplicate {
				continue
			}
			locationsByPC[finalPC] = append(locationsByPC[finalPC], point)
			seen[point] = struct{}{}
		}
	}
	symbols.Locations = symbols.Locations[:0]
	for finalPC, points := range locationsByPC {
		if finalPC >= 0 && finalPC < instructionCount && len(points) != 0 {
			symbols.Locations = append(symbols.Locations, ir.InstructionSymbol{PC: finalPC, Points: points, Inline: inlineByPC[finalPC]})
		}
	}
	sort.Slice(symbols.Locations, func(i, j int) bool { return symbols.Locations[i].PC < symbols.Locations[j].PC })
	for scopeIndex := range symbols.Scopes {
		ranges := symbols.Scopes[scopeIndex].Ranges
		normalized := ranges[:0]
		for _, pcRange := range ranges {
			if pcRange.Start >= pcRange.End {
				continue
			}
			if len(normalized) != 0 && pcRange.Start <= normalized[len(normalized)-1].End {
				if pcRange.End > normalized[len(normalized)-1].End {
					normalized[len(normalized)-1].End = pcRange.End
				}
				continue
			}
			normalized = append(normalized, pcRange)
		}
		symbols.Scopes[scopeIndex].Ranges = normalized
	}
}
