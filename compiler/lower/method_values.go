package lower

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) lowerMethodExpression(expr ast.Expression) (ir.Expression, bool) {
	selection, selected := l.semanticSelection(expr)
	if !selected || selection.Kind != check.SelectionMethodExpression {
		return ir.Expression{}, false
	}
	method, ok := l.methodInfoFromSelection(selection)
	if !ok || len(selection.Signature.Params) == 0 {
		return ir.Expression{}, false
	}
	if !selection.Interface && len(selection.Index) == 0 && l.semantic.Relations.Identical(selection.Receiver, method.Receiver).OK {
		return ir.Expression{Kind: ir.ExprFunction, ModulePath: method.ModulePath, Function: method.FunctionID}, true
	}
	path, selectedType, ok := l.semanticSelectionPath(selection)
	if !ok {
		return ir.Expression{}, false
	}
	locals := make([]ir.Local, len(selection.Signature.Params))
	args := make([]ir.Expression, len(locals))
	for i, param := range selection.Signature.Params {
		locals[i] = ir.Local{ID: fmt.Sprintf("local.method.expr.arg.%d", i), Name: fmt.Sprintf("arg.%d", i), Type: param.Type, Generated: true}
		args[i] = ir.Expression{Kind: ir.ExprLocal, Local: locals[i].ID}
	}
	receiver := projectSelectorPath(args[0], path)
	if selection.Indirect && !selection.Interface {
		segments := []ir.AddressSegment{}
		typ := selection.Receiver
		for _, index := range selection.Index {
			view := l.semantic.Relations.View(typ)
			if view.Shape() == types.Pointer {
				segments = append(segments, ir.AddressSegment{Kind: "indirect"})
				typ, _ = view.Elem()
			}
			fields, _ := l.semantic.Relations.View(typ).StructFields()
			segments = append(segments, ir.AddressSegment{Kind: "field", Field: fields[index].Name})
			typ = fields[index].Type
		}
		receiver = ir.Expression{Kind: ir.ExprAddressOf, Local: locals[0].ID, Path: segments}
	}
	if !selection.Interface {
		receiver = l.autoDerefMethodReceiver(receiver, selectedType, method)
	}
	call := method.call(receiver)
	recordCallSite(&call, expr.Span)
	call.Args = append(call.Args, args[1:]...)
	l.nextAnonFunc++
	fn := ir.Function{
		ID: fmt.Sprintf("fn.method.expr.%d", l.nextAnonFunc), Name: fmt.Sprintf("method.expr.%d", l.nextAnonFunc),
		Generated: true, Signature: selection.Signature, Locals: locals, Body: methodWrapperBody(call),
		Declaration: hirLocationPtr(expr.Span),
	}
	l.extraFunctions = append(l.extraFunctions, fn)
	return ir.Expression{Kind: ir.ExprFunction, Function: fn.ID}, true
}

func (l *lowerer) methodExpressionReceiverType(expr ast.Expression, scope *funcScope) (string, bool) {
	switch expr.Kind {
	case ast.ExprIdent:
		name := strings.TrimSpace(expr.Name)
		if name == "" {
			return "", false
		}
		if scope != nil {
			if _, _, ok := l.lookupLocalOrConst(name, scope); ok {
				return "", false
			}
			if _, _, ok := l.lookupUpvalue(name, scope); ok {
				return "", false
			}
		}
		receiverType := l.resolveType(name)
		if _, ok := l.typeDecls[receiverType]; !ok {
			if _, ok := l.importedTypeInfo(receiverType); !ok {
				if _, ok := l.interfaceType(receiverType); !ok {
					return "", false
				}
			}
		}
		return receiverType, true
	case ast.ExprDeref:
		if expr.Operand == nil {
			return "", false
		}
		receiverType, ok := l.methodExpressionReceiverType(*expr.Operand, scope)
		if !ok {
			return "", false
		}
		return "Ptr<" + receiverType + ">", true
	case ast.ExprSelector:
		if expr.Operand == nil || strings.TrimSpace(expr.Field) == "" {
			return "", false
		}
		modulePath, ok := l.selectorModulePath(expr, scope)
		if !ok {
			return "", false
		}
		receiverType := strings.TrimSpace(modulePath) + "." + strings.TrimSpace(expr.Field)
		if _, ok := l.importedTypeInfo(receiverType); !ok {
			return "", false
		}
		l.markImportExport(modulePath, expr.Field)
		return receiverType, true
	default:
		return "", false
	}
}

func (l *lowerer) lowerMethodValue(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	method, receiver, ok := l.lowerSelectedMethod(expr, scope)
	if !ok {
		return ir.Expression{}, false
	}
	prefix := "method"
	if method.InterfaceMethod != "" {
		prefix = "interface.method"
	}
	receiverLocal := l.newSyntheticLocal(scope, prefix+".recv", l.typeRefString(method.Receiver))
	receiverRef := ir.Expression{Kind: ir.ExprUpvalue, Upvalue: "up." + prefix + ".recv"}
	call := method.call(receiverRef)
	recordCallSite(&call, expr.Span)
	signature := method.Signature
	locals := make([]ir.Local, 0, len(signature.Params))
	for i, param := range signature.Params {
		local := ir.Local{
			ID: fmt.Sprintf("local.%s.arg.%d", prefix, i), Name: fmt.Sprintf("arg.%d", i),
			Type: param.Type, Generated: true,
		}
		locals = append(locals, local)
		call.Args = append(call.Args, ir.Expression{Kind: ir.ExprLocal, Local: local.ID})
	}
	l.nextAnonFunc++
	fn := ir.Function{
		ID:        fmt.Sprintf("fn.%s.value.%d", prefix, l.nextAnonFunc),
		Name:      fmt.Sprintf("%s.value.%d", prefix, l.nextAnonFunc),
		Generated: true, Signature: signature, Locals: locals,
		Upvalues: []ir.Upvalue{{ID: receiverRef.Upvalue, Name: prefix + ".recv", Type: method.Receiver}},
		Body:     methodWrapperBody(call),
	}
	l.extraFunctions = append(l.extraFunctions, fn)
	fnValue := ir.Expression{
		Kind: ir.ExprFunction, Function: fn.ID,
		Captures: []ir.CaptureTarget{{Kind: "local", Local: receiverLocal}},
	}
	if method.InterfaceMethod != "" {
		statements := []ir.Statement{{Kind: ir.StmtStoreLocal, Local: receiverLocal, Rebind: true, Expr: receiver}}
		statements = append(statements, l.requireInterfaceReceiver(receiverLocal, method.Receiver)...)
		return ir.Expression{Kind: ir.ExprBlock, Statements: statements, Elements: []ir.Expression{fnValue}, ResultCount: 1}, true
	}
	return ir.Expression{Kind: ir.ExprLet, Local: receiverLocal, Bind: &receiver, Body: &fnValue}, true
}

func methodWrapperBody(call ir.Expression) []ir.Statement {
	if call.ResultCount == 0 {
		return []ir.Statement{{Kind: ir.StmtExpr, Expr: call}, {Kind: ir.StmtReturn}}
	}
	return []ir.Statement{{Kind: ir.StmtReturn, Results: []ir.Expression{call}}}
}

// Binding an interface method reads its dynamic receiver immediately.
func (l *lowerer) requireInterfaceReceiver(local string, typ types.TypeRef) []ir.Statement {
	valid := l.newLabel("interface.receiver")
	value := ir.Expression{Kind: ir.ExprLocal, Local: local}
	zero := ir.Expression{Kind: ir.ExprZero, Type: typ}
	return []ir.Statement{
		{Kind: ir.StmtJumpIf, Label: valid, Expr: ir.Expression{Kind: ir.ExprBinary, Operator: "!=", Left: &value, Right: &zero}},
		{Kind: ir.StmtPanic, Expr: ir.Expression{Kind: ir.ExprLiteral, Type: types.Builtin(types.PrimitiveString), Value: constant.Scalar("\"nil interface method receiver\"")}},
		{Kind: ir.StmtLabel, Label: valid},
	}
}
