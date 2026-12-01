package lower

import (
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) lowerAssemblyBlock(expr ast.Expression, scope *funcScope) (hir.Expression, bool) {
	info := l.semantic.Exprs[expr.NodeID]
	out := hir.Expression{Kind: hir.ExprBlock, ResultCount: len(info.Results), ResultTypes: info.Results}
	if len(info.Results) == 1 {
		out.Type = info.Results[0]
	}
	exit := l.newLabel("asm.end")
	child := l.childScope(scope)
	child.yieldExit = exit
	child.yieldTypes = l.typeStringsFromRefs(info.Results)
	child.yieldTargets = nil
	for _, typ := range info.Results {
		id := l.newSyntheticLocal(child, "asm", l.typeRefString(typ))
		child.yieldTargets = append(child.yieldTargets, hir.StoreTarget{Kind: "local", Local: id})
		out.Elements = append(out.Elements, hir.Expression{Kind: hir.ExprLocal, Local: id, Type: typ})
	}
	fallback := l.newLabel("asm.fallback")
	if len(expr.AsmBlocks) == 2 {
		query := hir.Expression{Kind: hir.ExprPrimitive, Intrinsic: "has_ops", OpSet: l.semantic.OpSets[expr.NodeID], ResultCount: 1, ResultTypes: []types.TypeRef{types.Builtin(types.PrimitiveBool)}}
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtJumpIf, BranchNegated: true, Label: fallback, Expr: query})
	}
	for i, b := range expr.AsmBlocks {
		if i == 1 {
			out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtJump, Label: exit}, hir.Statement{Kind: hir.StmtLabel, Label: fallback})
		}
		child.labelPrefix = l.newLabel("asm.label") + "."
		statements, ok := l.lowerBlock(b, child)
		if !ok {
			return hir.Expression{}, false
		}
		if len(info.Results) > 0 {
			// The final synthetic statement represents falling off this arm.
			body := make([]hir.Statement, len(statements)+1)
			copy(body, statements)
			labels := map[string]int{exit: len(body)}
			for pc, s := range body {
				if s.Kind == hir.StmtLabel {
					labels[s.Label] = pc
				}
			}
			seen := make([]bool, len(body))
			pending := []int{0}
			for len(pending) > 0 {
				pc := pending[len(pending)-1]
				pending = pending[:len(pending)-1]
				if pc == len(body) || seen[pc] {
					continue
				}
				if pc == len(statements) {
					l.add("hirgen.asm.yield", "assembly result needs a yield on every exit", b.Span)
					return hir.Expression{}, false
				}
				seen[pc] = true
				pending = append(pending, hir.Successors(body, labels, pc)...)
			}
		}
		out.Statements = append(out.Statements, statements...)
	}
	out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtLabel, Label: exit})
	return out, true
}
