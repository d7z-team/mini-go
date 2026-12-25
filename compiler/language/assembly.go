package language

import (
	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
)

// assemblyContext identifies a mnemonic or a capability query.
func assemblyContext(pkg analysis.Package, file string, offset int) (bool, *ast.Expression) {
	var inside bool
	var word *ast.Expression
	contains := func(s source.Span) bool {
		return s.Start.File == file && s.Start.Offset <= offset && offset <= s.End.Offset
	}
	for _, f := range pkg.Checked.Program.Files {
		if f.Path != file {
			continue
		}
		p := ast.Program{Files: []ast.File{f}}
		ast.WalkExpressions(&p, func(e *ast.Expression) {
			if !contains(e.Span) {
				return
			}
			switch e.Kind {
			case ast.ExprCall:
				if e.Callee != nil && !contains(e.Callee.Span) && pkg.Checked.Info != nil {
					s := pkg.Checked.Info.Selections[e.Callee.NodeID]
					if s.ModulePath == "vm/asm" && s.Name == "Has" {
						inside = true
					}
				}
			case ast.ExprInstruction:
				if offset <= e.NameID.Span.End.Offset {
					inside = true
					word = e
				}
			}
		})
	}
	return inside, word
}

func matchesAssemblyOperands(pkg analysis.Package, key string, word *ast.Expression) bool {
	if word == nil || len(word.Args) == 0 {
		return true
	}
	info := pkg.Checked.Info
	contract, ok := info.Instructions[key]
	if !ok || len(word.Args) != len(contract.Inputs) {
		return false
	}
	for i, arg := range word.Args {
		source := info.Exprs[arg.NodeID]
		if source.Type.Valid() && !source.Untyped && !info.TypeTable.Assignable(source.Type, contract.Inputs[i]) {
			return false
		}
	}
	return true
}
