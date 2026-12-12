package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	check "github.com/d7z-team/mini-go/compiler/semantic"
)

// A direct method takes its receiver as the first argument. An interface
// dispatch reads it from the operand, including when a wrapper captures it.
func (m methodInfo) call(receiver ir.Expression) ir.Expression {
	call := ir.Expression{ResultCount: len(m.Signature.Results), ResultTypes: m.Signature.Results}
	if m.InterfaceMethod != "" {
		call.Kind, call.Type, call.Field = ir.ExprCallInterface, m.Receiver, m.InterfaceMethod
		call.Operand = &receiver
	} else {
		call.Kind, call.ModulePath, call.Function = ir.ExprCallDirect, m.ModulePath, m.FunctionID
		call.Args = []ir.Expression{receiver}
	}
	return call
}

func (l *lowerer) lowerSelectedMethod(selector ast.Expression, scope *funcScope) (methodInfo, ir.Expression, bool) {
	selection, ok := l.semanticSelection(selector)
	if !ok || selection.Kind != check.SelectionMethod || selector.Operand == nil {
		return methodInfo{}, ir.Expression{}, false
	}
	return l.lowerMethodReceiver(selection, *selector.Operand, scope)
}

func (l *lowerer) lowerMethodReceiver(selection check.Selection, source ast.Expression, scope *funcScope) (methodInfo, ir.Expression, bool) {
	path, selectedType, ok := l.semanticSelectionPath(selection)
	if !ok {
		return methodInfo{}, ir.Expression{}, false
	}
	method, ok := l.methodInfoFromSelection(selection)
	if !ok {
		return methodInfo{}, ir.Expression{}, false
	}
	var receiver ir.Expression
	if selection.Indirect && !selection.Interface {
		receiver, ok = l.lowerAddressableReceiver(selectorPathExpression(source, path), scope)
	} else {
		receiver, ok = l.lowerExpression(source, scope)
		if ok {
			receiver = projectSelectorPath(receiver, path)
		}
	}
	if !ok {
		return methodInfo{}, ir.Expression{}, false
	}
	if !selection.Interface {
		receiver = l.autoDerefMethodReceiver(receiver, selectedType, method)
	}
	return method, receiver, true
}

func (l *lowerer) lowerMethodCall(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	method, receiver, ok := l.lowerSelectedMethod(*expr.Callee, scope)
	if !ok {
		return ir.Expression{}, false
	}
	call := method.call(receiver)
	call.Args, ok = l.lowerCallArguments(expr, scope, l.signatureParamTypes(method.Signature), method.Signature.Variadic, call.Args)
	return call, ok
}

func (l *lowerer) lowerOperatorCall(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	operator, ok := l.semanticOperator(expr.NodeID)
	if !ok {
		return ir.Expression{}, false
	}
	source, argument := expr.Left, expr.Right
	if expr.Kind == ast.ExprUnary {
		source, argument = expr.Operand, nil
	}
	if source == nil {
		return ir.Expression{}, false
	}
	method, receiver, ok := l.lowerMethodReceiver(operator.Selection, *source, scope)
	if !ok {
		return ir.Expression{}, false
	}
	call := method.call(receiver)
	call.Args, ok = l.lowerOperatorArguments(argument, l.signatureParamTypes(method.Signature), scope, call.Args)
	return call, ok
}

func (l *lowerer) lowerOperatorArguments(argument *ast.Expression, params []string, scope *funcScope, args []ir.Expression) ([]ir.Expression, bool) {
	if argument == nil {
		return args, len(params) == 0
	}
	if len(params) != 1 {
		return nil, false
	}
	value, ok := l.lowerExpressionInType(*argument, params[0], scope)
	if !ok {
		return nil, false
	}
	return append(args, value), true
}

func selectorPathExpression(base ast.Expression, path []string) ast.Expression {
	for _, field := range path {
		operand := base
		base = ast.Expression{Kind: ast.ExprSelector, Operand: &operand, Field: field, Span: base.Span}
	}
	return base
}

func projectSelectorPath(receiver ir.Expression, path []string) ir.Expression {
	for _, field := range path {
		operand := receiver
		receiver = ir.Expression{Kind: ir.ExprLoadField, Operand: &operand, Field: field}
	}
	return receiver
}

func (l *lowerer) autoDerefMethodReceiver(receiver ir.Expression, receiverType string, method methodInfo) ir.Expression {
	base, ok := l.pointerElementType(strings.TrimSpace(receiverType))
	if !ok || l.typeRefString(method.Receiver) != base {
		return receiver
	}
	return ir.Expression{Kind: ir.ExprLoadIndirect, Operand: &receiver}
}

func (l *lowerer) lowerAddressableReceiver(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	target, ok := l.lowerAddressTarget(expr, scope)
	if !ok {
		return ir.Expression{}, false
	}
	return wrapAddressLets(target.expr, target.lets), true
}

func wrapAddressLets(expr ir.Expression, lets []addressLet) ir.Expression {
	for i := len(lets) - 1; i >= 0; i-- {
		bind := lets[i].value
		body := expr
		expr = ir.Expression{Kind: ir.ExprLet, Local: lets[i].local, Bind: &bind, Body: &body}
	}
	return expr
}
