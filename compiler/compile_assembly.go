package compiler

import (
	"errors"

	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// Check library bodies before the linker prunes unused functions. Dependency
// entry requirements suffice here; each defining package checked its own body.
func assemblyDiagnostics(artifact ir.Artifact, symbols ir.PackageSymbols, dependencies []check.DependencyPackage, files []source.File) []source.Diagnostic {
	at := func(p ir.Location) source.Span {
		pos := source.Position{File: p.File, Line: p.Line, Column: p.Column}
		for _, f := range files {
			if f.Path != p.File && f.OriginPath != p.File {
				continue
			}
			f = source.InitializeFile(f)
			if p.Line > 0 && p.Line <= len(f.LineStarts) {
				pos.Offset = f.LineStarts[p.Line-1] + p.Column
			}
			break
		}
		return source.Span{Start: pos, End: pos}
	}
	modules := map[string]*ir.Artifact{artifact.Module.Path: &artifact}
	for _, dep := range dependencies {
		stub := &ir.Artifact{}
		for _, member := range dep.Members {
			if member.ID != "" && len(member.RequiredOps) > 0 {
				stub.Functions = append(stub.Functions, ir.Function{ID: member.ID, RequiredOps: member.RequiredOps})
				stub.Exports = append(stub.Exports, ir.Export{Name: member.Name, ID: member.ID, Kind: "function"})
			}
		}
		if len(stub.Functions) > 0 {
			modules[dep.ModulePath] = stub
		}
	}
	if err := ir.ValidateAssembly(modules, nil); err != nil {
		d := diagnostic("compiler.asm.guard", err.Error())
		var guard *ir.GuardError
		if errors.As(err, &guard) {
			d.ModulePath = guard.Module
			for _, fn := range symbols.Functions {
				if fn.ID != guard.Function {
					continue
				}
				for i := len(fn.Locations) - 1; i >= 0; i-- {
					loc := fn.Locations[i]
					if loc.PC > guard.PC {
						continue
					}
					p := loc.Points[0]
					for site := loc.Inline; site > 0; {
						s := fn.InlineSites[site-1]
						d.Related = append(d.Related, source.RelatedDiagnostic{Message: "inlined " + s.Module + "." + s.Function, Span: at(p)})
						p, site = s.Call, s.Parent
					}
					d.Primary = at(p)
					break
				}
			}
		}
		return []source.Diagnostic{d}
	}
	return nil
}
