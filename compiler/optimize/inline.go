package optimize

import (
	"iter"

	"github.com/d7z-team/mini-go/compiler/hir"
)

type inlineCandidate struct {
	parameters []string
	result     hir.Expression
}

// inlineSmallPureCalls substitutes bounded, single-result expression leaves.
// Arguments and the callee body must be side-effect free, every parameter is
// read at most once, and no non-parameter local may escape the callee frame.
// A compiled revision is immutable, so the resulting dependency is naturally
// discarded when a hot patch publishes the next revision.
func inlineSmallPureCalls(functions []hir.Function) ([]hir.Function, map[string]bool) {
	candidates := make(map[string]inlineCandidate)
	for _, function := range functions {
		if function.Assembly || len(function.Upvalues) != 0 || len(function.ResultLocals) != 0 || function.Signature.Variadic ||
			len(function.Body) != 1 || function.Body[0].Kind != hir.StmtReturn || len(function.Body[0].Results) != 1 ||
			len(function.Signature.Results) != 1 || len(function.Signature.Params) > len(function.Locals) {
			continue
		}
		parameters := make([]string, len(function.Signature.Params))
		parameterSet := make(map[string]int, len(parameters))
		for index := range parameters {
			parameters[index] = function.Locals[index].ID
			parameterSet[parameters[index]] = index
		}
		uses := make([]int, len(parameters))
		nodes, safe := inspectInlineExpression(function.Body[0].Results[0], parameterSet, uses)
		if !safe || nodes > 16 {
			continue
		}
		valid := true
		for _, count := range uses {
			if count > 1 {
				valid = false
				break
			}
		}
		if valid {
			candidates[function.ID] = inlineCandidate{parameters: parameters, result: function.Body[0].Results[0]}
		}
	}
	if len(candidates) == 0 {
		return functions, nil
	}
	changedFunctions := make(map[string]bool)
	out := append([]hir.Function(nil), functions...)
	for index := range out {
		for iteration := 0; iteration < 2; iteration++ {
			changed := false
			for statementIndex := range out[index].Body {
				statement := &out[index].Body[statementIndex]
				for expression := range statementExpressions(statement) {
					if rewriteInlineCalls(expression, out[index].ID, candidates) {
						changed = true
						changedFunctions[out[index].ID] = true
					}
				}
			}
			if !changed {
				break
			}
		}
	}
	return out, changedFunctions
}

func inspectInlineExpression(expression hir.Expression, parameters map[string]int, uses []int) (int, bool) {
	switch expression.Kind {
	case hir.ExprLiteral, hir.ExprConst, hir.ExprZero:
	case hir.ExprLocal:
		index, ok := parameters[expression.Local]
		if !ok {
			return 0, false
		}
		uses[index]++
	case hir.ExprUnary:
	case hir.ExprBinary:
		if expression.Operator == "/" || expression.Operator == "%" || expression.Operator == "<<" || expression.Operator == ">>" {
			return 0, false
		}
	default:
		return 0, false
	}
	nodes := 1
	for child := range expressionChildren(&expression) {
		count, ok := inspectInlineExpression(*child, parameters, uses)
		if !ok {
			return 0, false
		}
		nodes += count
	}
	return nodes, true
}

func inlineArgumentSafe(expression hir.Expression) bool {
	switch expression.Kind {
	case hir.ExprLiteral, hir.ExprConst, hir.ExprZero, hir.ExprLocal, hir.ExprUpvalue, hir.ExprGlobal:
		return true
	case hir.ExprUnary, hir.ExprBinary:
		if expression.Operator == "/" || expression.Operator == "%" || expression.Operator == "<<" || expression.Operator == ">>" {
			return false
		}
		for child := range expressionChildren(&expression) {
			if !inlineArgumentSafe(*child) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func rewriteInlineCalls(expression *hir.Expression, owner string, candidates map[string]inlineCandidate) bool {
	changed := false
	for child := range expressionChildren(expression) {
		changed = rewriteInlineCalls(child, owner, candidates) || changed
	}
	if expression.Kind != hir.ExprCallDirect || expression.ModulePath != "" || expression.Function == owner || expression.ResultCount != 1 {
		return changed
	}
	candidate, ok := candidates[expression.Function]
	if !ok || len(candidate.parameters) != len(expression.Args) {
		return changed
	}
	arguments := make(map[string]hir.Expression, len(candidate.parameters))
	for index, parameter := range candidate.parameters {
		if !inlineArgumentSafe(expression.Args[index]) {
			return changed
		}
		arguments[parameter] = expression.Args[index]
	}
	replacement := substituteInlineParameters(cloneExpression(candidate.result), arguments)
	*expression = replacement
	return true
}

func substituteInlineParameters(expression hir.Expression, arguments map[string]hir.Expression) hir.Expression {
	if expression.Kind == hir.ExprLocal {
		if argument, ok := arguments[expression.Local]; ok {
			return cloneExpression(argument)
		}
	}
	for child := range expressionChildren(&expression) {
		*child = substituteInlineParameters(*child, arguments)
	}
	return expression
}

func expressionChildren(e *hir.Expression) iter.Seq[*hir.Expression] {
	return func(yield func(*hir.Expression) bool) {
		for _, child := range [...]*hir.Expression{e.Left, e.Right, e.Operand, e.Bind, e.Body, e.Size, e.Index, e.Start, e.End, e.Max} {
			if child != nil && !yield(child) {
				return
			}
		}
		for _, list := range [...][]hir.Expression{e.Args, e.Elements} {
			for i := range list {
				if !yield(&list[i]) {
					return
				}
			}
		}
		for i := range e.Entries {
			if !yield(&e.Entries[i].Key) || !yield(&e.Entries[i].Value) {
				return
			}
		}
		for i := range e.Fields {
			if !yield(&e.Fields[i].Value) {
				return
			}
		}
	}
}

func statementExpressions(s *hir.Statement) iter.Seq[*hir.Expression] {
	return func(yield func(*hir.Expression) bool) {
		for i := range s.ValueCases {
			if !yield(&s.ValueCases[i].Value) {
				return
			}
		}
		for _, e := range [...]*hir.Expression{&s.Expr, &s.Object, &s.Index} {
			if e.Kind != "" && !yield(e) {
				return
			}
		}
		for _, list := range [...][]hir.Expression{s.Results, s.Values, s.Args} {
			for i := range list {
				if !yield(&list[i]) {
					return
				}
			}
		}
	}
}
