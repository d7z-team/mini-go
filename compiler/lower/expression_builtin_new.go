package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	check "github.com/d7z-team/mini-go/compiler/semantic"
)

func (l *lowerer) lowerNewBuiltin(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	if l.semantic.IsNil(expr.Args[0]) {
		l.add("hirgen.builtin.new.nil", "new builtin cannot allocate untyped nil", expr.Args[0].Span)
		return ir.Expression{}, false
	}
	arg := expr.Args[0]
	var targetType string
	if l.semantic != nil {
		if info := l.semantic.Exprs[arg.NodeID]; info.Mode == check.ExprType {
			targetType = l.formatSemanticType(info.Type)
		}
	}
	if targetType == "" {
		if isTypeArgumentExpression(arg) {
			targetType = l.resolveSourceTypePtr(arg.Type, nil)
		} else if typ, ok := l.resolveNamedTypeArgument(arg, scope); ok {
			targetType = typ
		}
	}
	typeArgument := targetType != ""
	if targetType == "" {
		targetType = l.defaultedExpressionType(arg, scope)
	}
	if strings.TrimSpace(targetType) == "" || targetType == "Void" {
		l.add("hirgen.builtin.new.type", "new builtin requires a concrete type or typed expression", arg.Span)
		return ir.Expression{}, false
	}
	value := ir.Expression{Kind: ir.ExprZero, Type: l.hirType(targetType)}
	if !typeArgument {
		var ok bool
		value, ok = l.lowerExpressionInType(arg, targetType, scope)
		if !ok {
			return ir.Expression{}, false
		}
	}
	local := l.newSyntheticLocal(scope, "new.object", targetType)
	addr := ir.Expression{Kind: ir.ExprAddressOf, Local: local}
	return ir.Expression{Kind: ir.ExprLet, Local: local, Bind: &value, Body: &addr}, true
}

func isTypeArgumentExpression(expr ast.Expression) bool {
	return expr.Kind == ast.ExprIdent && strings.TrimSpace(expr.Name) == "type" && expr.Type != nil && expr.Type.Kind != ast.TypeInvalid
}
