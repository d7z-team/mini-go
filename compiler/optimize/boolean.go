package optimize

import (
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
)

func foldBooleanBranches(body []hir.Statement) {
	for i := range body {
		if body[i].Kind != hir.StmtJumpIf {
			continue
		}
		condition := &body[i].Expr
		if condition.Kind != hir.ExprLocal || i == 0 {
			foldPureBoolean(condition)
			continue
		}
		// A later address or closure can protect the store, but the
		// immediately adjacent read still observes the stored boolean.
		local, value := singleLocalStore(&body[i-1])
		if local == condition.Local && value != nil && booleanValue(value, nil) != nil {
			*condition = *value
		}
	}
}

func booleanValue(e *hir.Expression, constants map[string]*constant.Value) *constant.Value {
	if e.Kind != hir.ExprLiteral && e.Kind != hir.ExprConst {
		return nil
	}
	value := e.Value
	if value == nil && e.Kind == hir.ExprConst {
		value = constants[e.ConstantID]
	}
	if value == nil || value.Kind() != constant.Boolean {
		return nil
	}
	return value
}

func foldPureBoolean(e *hir.Expression) *constant.Value {
	var value constant.Value
	var ok bool
	switch e.Kind {
	case hir.ExprUnary:
		if e.Operator != "!" || e.Operand == nil {
			return nil
		}
		if operand := foldPureBoolean(e.Operand); operand != nil {
			value, ok = constant.Unary(e.Operator, *operand)
		}
	case hir.ExprBinary:
		if e.Left == nil || e.Right == nil {
			return nil
		}
		left, right := foldPureBoolean(e.Left), foldPureBoolean(e.Right)
		if left != nil && right != nil {
			value, ok = constant.Binary(e.Operator, *left, *right)
		}
	default:
		return booleanValue(e, nil)
	}
	if !ok {
		return nil
	}
	setBooleanLiteral(e, value.Text)
	return e.Value
}

func setBooleanLiteral(e *hir.Expression, text string) {
	*e = hir.Expression{Kind: hir.ExprLiteral, Type: e.Type, Untyped: e.Untyped, Value: constant.Scalar(text)}
}
