package optimize

import (
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

const maxLeafNodes = 16

// inlineSmallPureCalls rewrites the caller's private HIR in postorder.
// Leaf bodies contain no calls, so substitution cannot expose another call.
func inlineSmallPureCalls(program *hir.Program) map[string]bool {
	candidates := make(map[string]*hir.Function)
	for i := range program.Functions {
		fn := &program.Functions[i]
		if len(fn.Upvalues) != 0 || len(fn.ResultLocals) != 0 || fn.Signature.Variadic ||
			len(fn.Body) != 1 || fn.Body[0].Kind != hir.StmtReturn || len(fn.Body[0].Results) != 1 ||
			len(fn.Signature.Results) != 1 || len(fn.Signature.Params) > len(fn.Locals) {
			continue
		}
		unused := make(map[string]bool, len(fn.Signature.Params))
		for i := range fn.Signature.Params {
			unused[fn.Locals[i].ID] = true
		}
		if n := substitutionCost(&fn.Body[0].Results[0], &program.TypeTable, unused); n > 0 && n <= maxLeafNodes {
			candidates[fn.ID] = fn
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	changed := make(map[string]bool)
	for i := range program.Functions {
		fn := &program.Functions[i]
		for j := range fn.Body {
			for root := range statementExpressions(&fn.Body[j]) {
				visitPostorder(root, func(e *hir.Expression) {
					if e.Kind == hir.ExprCallDirect && e.ModulePath == "" && e.ResultCount == 1 &&
						substituteLeaf(e, candidates[e.Function], &program.TypeTable) {
						changed[fn.ID] = true
					}
				})
			}
		}
	}
	return changed
}

// A zero cost rejects expressions that cannot be reordered or skipped.
// For a callee, unused also limits each parameter to a single read.
func substitutionCost(e *hir.Expression, table *types.TypeTable, unused map[string]bool) int {
	switch e.Kind {
	case hir.ExprLiteral, hir.ExprConst, hir.ExprZero:
		return 1
	case hir.ExprLocal:
		if unused != nil {
			if !unused[e.Local] {
				return 0
			}
			delete(unused, e.Local)
		}
		return 1
	case hir.ExprUpvalue, hir.ExprGlobal:
		if unused != nil {
			return 0
		}
		return 1
	case hir.ExprUnary:
		if e.Operator != "+" && e.Operator != "-" && e.Operator != "!" && e.Operator != "^" {
			return 0
		}
	case hir.ExprBinary:
		switch e.Operator {
		case "/", "%":
			if e.Right == nil || e.Right.Kind != hir.ExprLiteral || e.Right.Value == nil {
				return 0
			}
			info, numeric := types.NumericTypeInfo(table, e.Type)
			divisor, ok := e.Right.Value.Rational()
			if !numeric || info.Kind != types.NumericSigned && info.Kind != types.NumericUnsigned ||
				!ok || divisor.IsZero() || !constant.IntegerRepresentable(divisor, info.Bits, info.Kind == types.NumericSigned) {
				return 0
			}
		case "==", "!=":
			// Interface comparisons can panic, including inside arrays and structs.
			if e.Left == nil || e.Right == nil || types.View(table, e.Left.Type).Shape() != types.Primitive ||
				types.View(table, e.Right.Type).Shape() != types.Primitive {
				return 0
			}
		case "+", "-", "*", "&", "|", "^", "&^", "&&", "||", "<", "<=", ">", ">=":
		default:
			return 0
		}
	default:
		return 0
	}
	nodes := 1
	for child := range expressionChildren(e) {
		n := substitutionCost(child, table, unused)
		if n == 0 {
			return 0
		}
		nodes += n
	}
	return nodes
}

func substituteLeaf(call *hir.Expression, fn *hir.Function, table *types.TypeTable) bool {
	if fn == nil || len(fn.Signature.Params) != len(call.Args) {
		return false
	}
	args := make(map[string]*hir.Expression, len(call.Args))
	for i := range call.Args {
		if substitutionCost(&call.Args[i], table, nil) == 0 {
			return false
		}
		args[fn.Locals[i].ID] = &call.Args[i]
	}
	result := cloneExpression(fn.Body[0].Results[0])
	visitPostorder(&result, func(e *hir.Expression) {
		if e.Kind == hir.ExprLocal {
			*e = *args[e.Local]
		}
	})
	*call = result
	return true
}
