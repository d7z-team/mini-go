package semantic

import (
	"math"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/types"
)

type shapeBinding struct {
	decl  *ast.Decl
	scope ScopeID
}

// Resolve the declared type or signature without evaluating the initializer
// or visiting the function body. An empty binding marks an active declaration.
func (a *analyzer) prepareShape(decl *ast.Decl, scope ScopeID) {
	if a.pendingShapes != nil {
		if a.pendingShapes[decl.NodeID].decl == nil {
			return
		}
		a.pendingShapes[decl.NodeID] = shapeBinding{}
		defer delete(a.pendingShapes, decl.NodeID)
	}
	switch decl.Kind {
	case ast.DeclType:
		a.analyzeDecl(decl, scope, false)
	case ast.DeclFunc:
		if decl.Func.Receiver != nil {
			a.predeclareMethodSignature(decl.Func, scope)
		} else if decl.Func.Name != "init" {
			a.predeclareFunctionSignature(decl.Func, scope)
		}
	case ast.DeclVar:
		a.analyzeType(&decl.Var.Type, scope)
		for _, name := range decl.Var.Names {
			if obj, found := a.info.Lookup(scope, name); found && obj.Node == decl.NodeID {
				obj.Type = a.resolvedType(decl.Var.Type)
				a.info.Objects[obj.ID] = obj
			}
		}
	}
}

func (a *analyzer) resolveShape(id ast.NodeID) {
	if binding := a.pendingShapes[id]; binding.decl != nil {
		a.prepareShape(binding.decl, binding.scope)
	}
}

// Resolve both qualified and dot imports by binding, including when a
// constant is needed before its expression has been visited.
func (a *analyzer) layoutBuiltin(expr *ast.Expression, scope ScopeID) string {
	name := expr.Name
	if expr.Kind == ast.ExprSelector {
		name = expr.Field
	}
	switch name {
	case "Sizeof", "Alignof", "Offsetof":
	default:
		return ""
	}
	switch expr.Kind {
	case ast.ExprSelector:
		if expr.Operand != nil && expr.Operand.Kind == ast.ExprIdent {
			obj, _ := a.info.Lookup(scope, expr.Operand.Name)
			if obj.Kind == ObjectImport && obj.ImportPath == "unsafe" {
				return name
			}
		}
	case ast.ExprIdent:
		obj, _ := a.info.Lookup(scope, name)
		if obj.Kind == ObjectFunc && obj.ModulePath == "unsafe" {
			return name
		}
	}
	return ""
}

// Resolve only types that contribute to the layout. A pointer to a
// not-yet-defined type has a fixed size, including a pointer to itself.
func (a *analyzer) layoutUnderlying(node types.TypeNode) (types.TypeRef, bool) {
	base := node
	if node.Kind == types.Instance {
		var ok bool
		base, ok = a.typeNode(node.Base)
		if !ok {
			return types.TypeRef{}, false
		}
	}
	if base.Kind == types.Named {
		obj, exists := a.info.Lookup(a.info.PackageScope, string(base.Identity.DeclID))
		if exists && obj.Type.Node == base.ID {
			a.resolveShape(obj.Node)
			if node.Kind == types.Named && len(a.info.GenericDecls[obj.ID]) != 0 {
				return types.TypeRef{}, false
			}
			if _, active := a.pendingShapes[obj.Node]; active {
				return types.TypeRef{}, false
			}
			base, _ = a.typeNode(obj.Type)
		}
	}
	shape := base.Underlying
	if base.Alias {
		shape = base.AliasTarget
	}
	if node.Kind != types.Instance {
		return shape, shape.Valid()
	}
	bindings, ok := a.instanceTypeBindings(node)
	if !ok {
		return types.TypeRef{}, false
	}
	return a.substituteType(shape, bindings, "layout."+string(node.ID), make(map[types.TypeID]types.TypeRef))
}

func (a *analyzer) analyzeLayoutCall(expr *ast.Expression, name string) ExprInfo {
	result := ExprInfo{Type: types.Builtin(types.PrimitiveUintptr), Mode: ExprValue, Category: Value}
	if len(expr.Args) != 1 || expr.Ellipsis {
		a.addDiagnostic("semantic.layout.arguments", "unsafe."+name+" requires a single argument", expr.Span)
		return result
	}
	arg := expr.Args[0]
	operand := a.info.Exprs[arg.NodeID]
	if operand.Mode != ExprValue && operand.Mode != ExprConstant || a.info.IsNil(arg) || operand.Category == ValueBlank {
		a.addDiagnostic("semantic.layout.operand", "unsafe."+name+" requires a single typed value", arg.Span)
		return result
	}
	if operand.Mode == ExprConstant {
		a.validateConstantTarget(arg, operand.Type, false)
	}
	if (arg.Kind == ast.ExprIdent || arg.Kind == ast.ExprSelector) && len(a.genericParameters(operand.Object, a.info.Selections[arg.NodeID])) != 0 {
		a.addDiagnostic("semantic.layout.operand", "cannot use generic function without instantiation", arg.Span)
		return result
	}

	ref := operand.Type
	// An instantiated function value always has the layout of its base
	// function. Its specialized signature is only needed for a call.
	if instance, ok := a.info.Instances[arg.NodeID]; ok && instance.Base.Kind == types.Function {
		ref = instance.Base
	}
	var path []int
	if name == "Offsetof" {
		field := a.info.Selections[arg.NodeID]
		if arg.Kind != ast.ExprSelector || field.Kind != SelectionField || len(field.Index) == 0 {
			a.addDiagnostic("semantic.layout.field", "unsafe.Offsetof requires a struct field selector", arg.Span)
			return result
		}
		ref, path = field.Receiver, field.Index
		if view := a.info.Relations.View(ref); view.Shape() == types.Pointer {
			ref, _ = view.Elem()
		}
	}
	variable := false
	layouts := types.ReflectionLayouts{Table: a.info.TypeTable, Resolve: func(node types.TypeNode) (types.TypeRef, bool) {
		if node.Kind == types.TypeParameter {
			variable = true
			return types.TypeRef{}, false
		}
		return a.layoutUnderlying(node)
	}}
	var value uint64
	for {
		layout, ok := layouts.Layout(ref)
		if !ok && !variable || layout.Size > math.MaxInt64 {
			a.addDiagnostic("semantic.layout.type", "cannot determine layout of operand", arg.Span)
			return result
		}
		if name == "Sizeof" {
			value = layout.Size
			break
		}
		if name == "Alignof" {
			value = uint64(layout.Align)
			break
		}
		// Check the entire selector path even when offsets depend on T.
		index := path[0]
		if ok && index >= 0 && index < len(layout.FieldOffsets) {
			value += layout.FieldOffsets[index]
		} else if ok {
			a.addDiagnostic("semantic.layout.field", "invalid field path in unsafe.Offsetof", arg.Span)
			return result
		}
		path = path[1:]
		if len(path) == 0 {
			break
		}
		fields := a.structFields(ref)
		if index < 0 || index >= len(fields) {
			a.addDiagnostic("semantic.layout.field", "invalid field path in unsafe.Offsetof", arg.Span)
			return result
		}
		ref = fields[index].Type
		if a.info.Relations.View(ref).Shape() == types.Pointer {
			a.addDiagnostic("semantic.layout.indirect", "unsafe.Offsetof cannot cross an embedded pointer", arg.Span)
			return result
		}
	}
	if variable {
		// The specialized declaration is checked again with concrete types.
		if a.constIndex >= 0 && !a.inLayout {
			a.addDiagnostic("semantic.layout.constant", "layout depends on a type parameter and is not constant", expr.Span)
		}
		return result
	}
	result.Mode = ExprConstant
	a.info.Constants[expr.NodeID], _ = constant.Integer(strconv.FormatUint(value, 10), "Uintptr", false)
	return result
}
