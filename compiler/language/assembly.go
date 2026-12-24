package language

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

// assemblyContext distinguishes instruction positions from ordinary source and fallback arms.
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
		for _, d := range f.Decls {
			if d.Func != nil && d.Func.Assembly && contains(d.Func.Body.Span) {
				inside = true
			}
		}
		p := ast.Program{Files: []ast.File{f}}
		ast.WalkExpressions(&p, func(e *ast.Expression) {
			if !contains(e.Span) {
				return
			}
			switch e.Kind {
			case ast.ExprFunc:
				inside = false
			case ast.ExprAssembly:
				for i, b := range e.AsmBlocks {
					if contains(b.Span) {
						inside = i == 0
					}
				}
			case ast.ExprCall:
				if e.Callee != nil && pkg.Checked.Info != nil {
					s := pkg.Checked.Info.Selections[e.Callee.NodeID]
					if s.ModulePath == "vm/asm" && s.Name == "Has" {
						inside = true
					}
				}
			case ast.ExprInstruction:
				if offset <= e.NameID.Span.End.Offset {
					word = e
				}
			}
		})
	}
	return inside, word
}

func matchesAssemblyOperands(pkg analysis.Package, op bytecode.OpcodeSpec, word *ast.Expression) bool {
	if word == nil || len(word.Args) == 0 || op.Op == "has_ops" {
		return true
	}
	code, _ := bytecode.ParseOpcode(op.Op)
	contract, ok := (bytecode.Instruction{Op: code}).OperationContract()
	if !ok || len(word.Args) != len(contract.Inputs) {
		return false
	}
	info := pkg.Checked.Info
	parser := types.NewParser("", types.NewTable())
	for i, arg := range word.Args {
		source := info.Exprs[arg.NodeID]
		if !source.Type.Valid() || source.Untyped {
			continue
		}
		target, err := parser.Parse(contract.Inputs[i])
		if err != nil || !info.TypeTable.Assignable(source.Type, target) {
			return false
		}
	}
	return true
}

func instructionCompletion(op bytecode.OpcodeSpec) CompletionItem {
	signature := "(operations...) bool"
	if code, ok := bytecode.ParseOpcode(op.Op); ok {
		if d, ok := (bytecode.Instruction{Op: code}).OperationContract(); ok {
			signature = d.Signature
		}
	}
	return CompletionItem{Label: op.Op, Kind: 12, SortText: op.Op, Detail: signature, Documentation: MarkupContent{Kind: "markdown", Value: strings.TrimSpace(op.Operands + "\n\n" + op.Notes)}}
}
