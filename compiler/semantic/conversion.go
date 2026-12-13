package semantic

import (
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (a *analyzer) validateConversion(expr *ast.Expression, target types.TypeRef) {
	var operand *ast.Expression
	if expr.Kind == ast.ExprConvert {
		operand = expr.Operand
	} else if expr.Kind == ast.ExprCall && len(expr.Args) == 1 {
		operand = &expr.Args[0]
	}
	if operand == nil {
		return
	}
	if a.validateConstantTarget(*operand, target, true) {
		return
	}
	source := a.resolveAlias(a.info.Exprs[operand.NodeID].Type)
	target = a.resolveAlias(target)
	if source == target || !a.relationTypeKnown(source, expr.NodeID) || !a.relationTypeKnown(target, expr.NodeID) {
		return
	}
	relations := a.info.Relations
	if source.Kind != types.TypeParameter && target.Kind != types.TypeParameter {
		if !relations.Convertible(source, target) {
			a.addDiagnostic("semantic.convert.type", "cannot convert "+types.DisplayType(a.info.TypeTable, source)+
				" to "+types.DisplayType(a.info.TypeTable, target), expr.Span)
		}
		return
	}
	if source.Kind == types.TypeParameter && a.isInterface(target) && relations.Implements(source, target).OK {
		return
	}
	terms := [2][]types.TypeRef{{source}, {target}}
	for i, ref := range []types.TypeRef{source, target} {
		if ref.Kind != types.TypeParameter {
			continue
		}
		var ok bool
		terms[i], ok = a.typeParameterTerms(ref)
		if !ok {
			if !a.deferTypeParameterCheck(ref) {
				a.addDiagnostic("semantic.generic.conversion", "type parameter constraint does not permit conversion", expr.Span)
			}
			return
		}
	}
	for _, from := range terms[0] {
		for _, to := range terms[1] {
			if !relations.Convertible(from, to) {
				a.addDiagnostic("semantic.generic.conversion", "type parameter constraint does not permit conversion", expr.Span)
				return
			}
		}
	}
}
