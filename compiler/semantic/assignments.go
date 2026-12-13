package semantic

import (
	"fmt"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

// validateAssignments compares resolved source values. Untyped constants are
// concretized separately; unresolved generic results are checked after specialization.
func (a *analyzer) validateAssignments(values []ast.Expression, targets []types.TypeRef) {
	sources := a.assignmentExpressionTypes(values, len(targets))
	if len(sources) != len(targets) {
		return
	}
	for i, target := range targets {
		expr := values[0]
		if len(values) == len(targets) {
			expr = values[i]
		}
		info := a.info.Exprs[expr.NodeID]
		if !target.Valid() || a.validateConstantTarget(expr, target, false) || info.Untyped {
			continue
		}
		if !a.assignmentAllowed(sources[i], target, expr.NodeID) {
			a.addDiagnostic("semantic.assign.type", fmt.Sprintf("cannot assign %s to %s",
				types.DisplayType(a.info.TypeTable, a.info.Relations.ResolveAlias(sources[i])), types.DisplayType(a.info.TypeTable, a.info.Relations.ResolveAlias(target))), expr.Span)
		}
	}
}

// A type parameter declared in this scope has a stable identity within a
// composite type. Inference variables from other declarations do not.
func (a *analyzer) relationTypeKnown(ref types.TypeRef, node ast.NodeID) bool {
	if a.info.TypeExact(ref) {
		return true
	}
	local := false
	pending := a.info.TypeTable.ContainsReference(ref, func(part types.TypeRef) bool {
		switch part.Kind {
		case types.TypeParameter:
			if !a.typeParameterInScope(part, node) {
				return true
			}
			local = true
		case types.Instance:
			return true
		}
		return false
	})
	return local && !pending
}

func (a *analyzer) assignmentAllowed(src, dst types.TypeRef, node ast.NodeID) bool {
	if !src.Valid() || !dst.Valid() {
		return true
	}
	src, dst = a.resolveAlias(src), a.resolveAlias(dst)
	if !a.relationTypeKnown(src, node) || !a.relationTypeKnown(dst, node) {
		return true
	}
	fromParam := src.Kind == types.TypeParameter
	toParam := dst.Kind == types.TypeParameter
	if fromParam && toParam {
		return src == dst
	}
	if !fromParam && !toParam || fromParam && a.isInterface(dst) {
		return a.info.Relations.Assignable(src, dst).OK
	}
	param, other := src, dst
	if toParam {
		param, other = dst, src
	}
	if other.Kind == types.Named || other.Kind == types.Primitive {
		return false
	}
	terms, ok := a.typeParameterTerms(param)
	if !ok {
		return a.deferTypeParameterCheck(param)
	}
	for _, term := range terms {
		left, right := term, other
		if toParam {
			left, right = other, term
		}
		if !a.info.Relations.Assignable(left, right).OK {
			return false
		}
	}
	return true
}

func (a *analyzer) validateShortDeclaration(left []ast.Expression, scope ScopeID) {
	seen := make(map[string]bool, len(left))
	fresh := false
	for _, expr := range left {
		if expr.Kind != ast.ExprIdent {
			a.addDiagnostic("semantic.short.target", "short declaration target must be an identifier", expr.Span)
			continue
		}
		if expr.Name == "_" {
			continue
		}
		if seen[expr.Name] {
			a.addDiagnostic("semantic.short.duplicate", "short declaration repeats identifier "+expr.Name, expr.Span)
		}
		seen[expr.Name] = true
		if id, exists := a.info.Scopes[scope].Objects[expr.Name]; exists {
			if a.info.Objects[id].Kind != ObjectVar {
				a.addDiagnostic("semantic.short.variable", "short declaration can only reassign variables", expr.Span)
			}
		} else {
			fresh = true
		}
	}
	if !fresh && len(left) != 0 {
		a.addDiagnostic("semantic.short.no_new", "short declaration requires at least one new variable", left[0].Span)
	}
}
