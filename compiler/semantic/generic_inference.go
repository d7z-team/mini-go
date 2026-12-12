package semantic

import (
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

// inferConcreteCall records type arguments that can be resolved using the
// checked signature and values. Calls with a provisional argument shape or
// parameters still dependent on an enclosing instance are completed when
// materializing that instance.
func (a *analyzer) inferConcreteCall(expr *ast.Expression) types.TypeRef {
	if expr.Kind != ast.ExprCall || expr.Callee == nil {
		return types.TypeRef{}
	}
	callee := expr.Callee
	explicit := a.info.Instances[callee.NodeID].TypeArgs
	if (callee.Kind == ast.ExprIndex || callee.Kind == ast.ExprIndexList) && callee.Operand != nil {
		callee = callee.Operand
	}
	facts := a.info.Exprs[callee.NodeID]
	params := a.genericParameters(facts.Object, a.info.Selections[callee.NodeID])
	if facts.Mode != ExprValue || len(params) == 0 {
		return types.TypeRef{}
	}
	if len(explicit) < len(params) {
		a.inferCallArguments(expr, facts, params, explicit)
	}
	// Layout queries need the result before the call is specialized, e.g.
	// when computing the bound in [unsafe.Sizeof(id(uint16(0)))]byte.
	args := a.info.Calls[expr.NodeID].TypeArgs
	if !a.inLayout || len(args) != len(params) {
		return types.TypeRef{}
	}
	bindings := make(map[types.TypeRef]types.TypeRef, len(args))
	for i, param := range params {
		bindings[param] = args[i]
	}
	prefix := "call." + strconv.FormatUint(uint64(expr.NodeID), 10)
	resolved, _ := a.substituteType(facts.Type, bindings, prefix, make(map[types.TypeID]types.TypeRef))
	return resolved
}

func (a *analyzer) inferCallArguments(expr *ast.Expression, facts ExprInfo, params, explicit []types.TypeRef) {
	signature, ok := a.info.Relations.View(facts.Type).Function()
	if !ok {
		return
	}
	positions := make(map[types.TypeRef]int, len(params))
	args := make([]types.TypeRef, len(params))
	for i, param := range params {
		positions[param] = i
		if i < len(explicit) {
			if !a.info.TypeExact(explicit[i]) {
				return
			}
			args[i] = explicit[i]
		}
	}
	actuals := a.expressionListTypes(expr.Args)
	if len(signature.Params) == 0 || len(actuals) < len(signature.Params)-1 {
		return
	}
	var constants []int
	var unify func(types.TypeRef, types.TypeRef, int) bool
	unify = func(pattern, actual types.TypeRef, depth int) bool {
		pattern = a.info.Relations.ResolveAlias(pattern)
		actual = a.info.Relations.ResolveAlias(actual)
		if index, isParameter := positions[pattern]; isParameter {
			if !a.info.TypeExact(actual) {
				return false
			}
			if !args[index].Valid() {
				args[index] = actual
			}
			return index < len(explicit) || a.info.Relations.Identical(args[index], actual).OK
		}
		if a.info.TypeExact(pattern) {
			return true
		}
		if depth == 128 || !a.info.TypeExact(actual) {
			return false
		}
		table := a.info.TypeTable
		expected, ok := table.Node(pattern)
		if !ok {
			return false
		}
		got, ok := table.Node(table.Underlying(actual))
		if !ok || expected.Kind != got.Kind {
			return false
		}
		switch expected.Kind {
		case types.Pointer, types.Slice, types.Waitable:
			return unify(expected.Elem, got.Elem, depth+1)
		case types.Array:
			return expected.Length == got.Length && unify(expected.Elem, got.Elem, depth+1)
		case types.Map:
			return unify(expected.Key, got.Key, depth+1) && unify(expected.Elem, got.Elem, depth+1)
		case types.Function:
			left, right := expected.Signature, got.Signature
			if left == nil || right == nil || left.Variadic != right.Variadic || len(left.Params) != len(right.Params) || len(left.Results) != len(right.Results) {
				return false
			}
			for i, param := range left.Params {
				if !unify(param.Type, right.Params[i].Type, depth+1) {
					return false
				}
			}
			for i, result := range left.Results {
				if !unify(result, right.Results[i], depth+1) {
					return false
				}
			}
			return true
		}
		return false
	}
	target := func(i int) types.TypeRef {
		last := len(signature.Params) - 1
		if signature.Variadic && i >= last && !expr.Ellipsis {
			element, _ := a.info.Relations.View(signature.Params[last].Type).Elem()
			return element
		}
		if i <= last {
			return signature.Params[i].Type
		}
		return types.TypeRef{}
	}
	for i, actual := range actuals {
		if len(actuals) == len(expr.Args) {
			arg := expr.Args[i]
			if a.info.IsNil(arg) {
				continue
			}
			if a.info.Exprs[arg.NodeID].Untyped {
				constants = append(constants, i)
				continue
			}
		}
		if !unify(target(i), actual, 0) {
			return
		}
	}
	// A singleton exact type set determines the parameter before defaulting
	// untyped operands. Approximation terms leave defaulting to the operands.
	for i, param := range params {
		if args[i].Valid() {
			continue
		}
		constraint, ok := a.info.Relations.View(param).Constraint()
		if ok {
			if terms, resolved := a.constraintTerms(constraint); resolved && len(terms) == 1 && !terms[0].Approx && a.info.TypeExact(terms[0].Type) {
				args[i] = terms[0].Type
			}
		}
	}
	untyped := make(map[int]types.TypeRef)
	for _, i := range constants {
		index, isParameter := positions[target(i)]
		if !isParameter || args[index].Valid() {
			continue
		}
		actual := actuals[i]
		if !a.info.TypeExact(actual) {
			return
		}
		if previous := untyped[index]; previous.Valid() && !a.info.Relations.Identical(previous, actual).OK {
			left, leftOK := a.info.Relations.View(previous).NumericInfo()
			right, rightOK := a.info.Relations.View(actual).NumericInfo()
			if !leftOK || !rightOK {
				return
			}
			if previous.Primitive == types.PrimitiveInt32 || actual.Primitive != types.PrimitiveInt32 {
				actual = promoteUntypedType(previous, left, right, true, true)
			} else {
				actual = promoteUntypedType(actual, right, left, true, true)
			}
		}
		untyped[index] = actual
	}
	for index, actual := range untyped {
		args[index] = actual
	}
	for _, arg := range args {
		if !arg.Valid() {
			return
		}
	}
	a.validateTypeArguments(expr.NodeID, params, args, expr.Span)
	call := a.info.Calls[expr.NodeID]
	call.Callee, call.TypeArgs = facts.Object, args
	a.info.Calls[expr.NodeID] = call
}
