package semantic

import (
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (a *analyzer) analyzeExpr(expr *ast.Expression, scope ScopeID) {
	a.analyzeOperand(expr, scope, false)
}

func (a *analyzer) analyzeOperand(expr *ast.Expression, scope ScopeID, callee bool) {
	if expr == nil || expr.Kind == ast.ExprInvalid {
		return
	}
	a.info.NodeScopes[expr.NodeID] = scope
	info := ExprInfo{Mode: ExprValue, Category: Value}
	if expr.Type != nil {
		info.Type = a.typeOf(*expr.Type)
		if expr.Kind == ast.ExprIdent && expr.Name == "type" {
			info.Mode = ExprType
		}
	}
	if expr.Kind == ast.ExprIdent && expr.FunctionID == "" {
		if expr.Name == "_" {
			info.Category = ValueBlank
		}
		if object, ok := a.info.Lookup(scope, expr.Name); ok {
			if a.inLayout && object.Scope == a.info.PackageScope {
				a.resolveShape(object.Node)
				object = a.info.Objects[object.ID]
				if object.Kind == ObjectConst && !object.Type.Valid() {
					if value, valid := a.evaluateConstantObject(object.ID); valid {
						object.Type, _ = a.parser.Parse(value.Type)
						object.Untyped = value.Untyped
					}
				}
			}
			if object.Kind == ObjectVar && !object.Type.Valid() {
				a.inferVariableObject(object.ID)
				object = a.info.Objects[object.ID]
			}
			a.info.Uses[expr.NodeID] = object.ID
			info.Object = object.ID
			info.Type = object.Type
			info.Untyped = object.Untyped
			switch object.Kind {
			case ObjectType, ObjectTypeParam:
				info.Mode = ExprType
			case ObjectBuiltin:
				info.Mode = ExprBuiltin
			case ObjectInstruction:
				a.addDiagnostic("semantic.asm.reference", "instruction requires assembly position or capability query", expr.Span)
			case ObjectImport:
				info.Mode = ExprPackage
			case ObjectConst:
				info.Mode = ExprConstant
				if object.Scope == a.info.Universe {
					if object.Name == "iota" && a.constIndex < 0 {
						a.addDiagnostic("semantic.identifier.unknown", "iota is only defined in constant declarations", expr.Span)
					}
					a.evaluateConstantExpression(*expr, scope)
				}
			}
			if object.Kind == ObjectVar {
				if index, local := a.localIndex[object.ID]; local && a.writeTarget != expr.NodeID {
					a.localNames[index] = ast.Identifier{}
				}
				info.Category = ValueAddressable
			}
		}
	}
	a.info.Exprs[expr.NodeID] = info
	if expr.Kind == ast.ExprLiteral && expr.Type != nil && expr.Type.Kind == ast.TypeName {
		// Literal annotations are canonical types written by the parser.
		a.info.Types[expr.Type.NodeID] = TypeInfo{Type: info.Type}
	} else {
		a.analyzeType(expr.Type, scope)
	}
	if info.Mode == ExprType && expr.Type != nil {
		info.Type = a.resolvedTypePtr(expr.Type)
		a.info.Exprs[expr.NodeID] = info
	}
	if expr.FunctionID != "" {
		info.Type = a.resolvedTypePtr(expr.Type)
		a.info.Exprs[expr.NodeID] = info
	}
	a.analyzeExpr(expr.Left, scope)
	a.analyzeExpr(expr.Right, scope)
	if expr.Kind != ast.ExprInstruction {
		a.analyzeExpr(expr.Operand, scope)
	}
	a.analyzeOperand(expr.Callee, scope, true)
	var layoutQuery string
	capabilityQuery := expr.Kind == ast.ExprInstruction && expr.Name == "has_ops"
	if expr.Kind == ast.ExprCall && expr.Callee != nil {
		layoutQuery = a.layoutBuiltin(expr.Callee, scope)
		s := a.info.Selections[expr.Callee.NodeID]
		capabilityQuery = s.ModulePath == "vm/asm" && s.Name == "Has"
	}
	previous := a.inLayout
	a.inLayout = previous || layoutQuery != ""
	for i := range expr.Args {
		arg := &expr.Args[i]
		if capabilityQuery && (arg.Kind == ast.ExprSelector || arg.Kind == ast.ExprIdent) {
			if _, ok := a.resolveInstruction(arg, scope); ok {
				a.info.Exprs[arg.NodeID] = ExprInfo{Mode: ExprValue, Type: types.AnyType()}
				continue
			}
		}
		a.analyzeExpr(arg, scope)
	}
	a.inLayout = previous
	if layoutQuery != "" {
		info = a.analyzeLayoutCall(expr, layoutQuery)
		a.info.Exprs[expr.NodeID] = info
		a.info.Calls[expr.NodeID] = CallInfo{Kind: CallLayout, Target: info.Type}
		return
	}
	a.analyzeExpr(expr.Index, scope)
	a.analyzeExpr(expr.Start, scope)
	a.analyzeExpr(expr.End, scope)
	a.analyzeExpr(expr.Max, scope)
	if expr.Kind == ast.ExprComposite {
		a.analyzeCompositeElements(expr, scope)
	}
	if expr.Kind == ast.ExprFunc && expr.Func != nil {
		a.analyzeFunc(expr.Func, scope, "")
	}
	if expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprIndexList {
		a.classifyBracket(expr)
		if _, instantiated := a.info.Instances[expr.NodeID]; instantiated {
			return
		}
	}
	if expr.Kind == ast.ExprCall && expr.Callee != nil {
		if instance, ok := a.info.Instances[expr.Callee.NodeID]; ok {
			a.info.Calls[expr.NodeID] = CallInfo{
				Kind: CallFunction, Callee: instance.Generic,
				TypeArgs: append([]types.TypeRef(nil), instance.TypeArgs...),
			}
		}
	}
	if expr.Kind == ast.ExprAssembly {
		a.analyzeAssemblyBlock(expr, scope)
		return
	}
	a.finalizeExpr(expr)
	if !callee && (expr.Kind == ast.ExprSelector || expr.Kind == ast.ExprIdent) {
		if name := a.layoutBuiltin(expr, scope); name != "" {
			a.addDiagnostic("semantic.layout.value", "unsafe."+name+" must be called directly", expr.Span)
		}
	}
}

func (a *analyzer) finalizeExpr(expr *ast.Expression) {
	info := a.info.Exprs[expr.NodeID]
	switch expr.Kind {
	case ast.ExprIdent:
		if signature, ok := a.info.Relations.View(info.Type).Function(); ok && validFunctionSignature(signature) {
			info.Signature = &signature
		}
	case ast.ExprLiteral:
		info.Type = a.resolvedTypePtr(expr.Type)
		info.Mode = ExprConstant
		info.Untyped = true
	case ast.ExprUnary:
		info = a.finalizeUnary(expr, info)
	case ast.ExprBinary:
		info = a.finalizeBinary(expr, info)
	case ast.ExprFunc:
		if expr.Func == nil {
			break
		}
		signature := a.functionTypeSignature(expr.Func.Params, expr.Func.Results)
		if validFunctionSignature(signature) {
			info.Type = a.storeFunctionType(expr.NodeID, "function", signature)
			info.Signature = &signature
			info.Mode = ExprValue
		}
	case ast.ExprComposite:
		composite := a.info.Composites[expr.NodeID]
		if composite.Type.Valid() {
			info.Type = composite.Type
			info.Mode = ExprValue
		}
	case ast.ExprConvert, ast.ExprAssert:
		if typ := a.resolvedTypePtr(expr.Type); typ.Valid() {
			info.Type = typ
			info.Mode = ExprValue
			if expr.Kind == ast.ExprConvert && expr.Operand != nil && a.info.Exprs[expr.Operand.NodeID].Mode == ExprConstant {
				if _, primitive := a.info.Relations.View(typ).Primitive(); primitive {
					info.Mode = ExprConstant
				}
			}
			if expr.Kind == ast.ExprConvert {
				a.validateConversion(expr, typ)
			}
		}
	case ast.ExprEmbed:
		// Embed initializers are validated with their declaration target.
	case ast.ExprAddr:
		if expr.Operand != nil {
			operand := a.info.Exprs[expr.Operand.NodeID]
			if operand.Type.Valid() {
				if !operand.Category.Addressable() && expr.Operand.Kind != ast.ExprComposite {
					a.addDiagnostic("semantic.address.target", "address operand is not addressable", expr.Operand.Span)
				}
				info.Type = a.storeDerivedType(expr.NodeID, "address", types.Pointer, operand.Type)
				info.Mode = ExprValue
				info.Untyped = false
			}
		}
	case ast.ExprDeref:
		if expr.Operand != nil {
			operand := a.info.Exprs[expr.Operand.NodeID]
			if operand.Mode == ExprType && operand.Type.Valid() {
				info.Type = a.storeDerivedType(expr.NodeID, "pointer_type", types.Pointer, operand.Type)
				info.Mode = ExprType
				break
			}
			if operand.Type.Kind == types.TypeParameter && a.typeParameterInScope(operand.Type, expr.NodeID) {
				if elem, ok := a.typeParameterPointerElem(operand.Type); ok {
					info.Type = elem
					info.Mode = operand.Mode
					info.Category = ValueAddressable
				} else if !a.deferTypeParameterCheck(operand.Type) {
					a.addDiagnostic("semantic.generic.deref_constraint", "type parameter constraint does not permit dereference", expr.Span)
				}
				break
			}
			if elem, ok := a.info.Relations.View(operand.Type).Elem(); ok && a.info.Relations.View(operand.Type).Shape() == types.Pointer {
				info.Type = elem
				info.Mode = operand.Mode
				if operand.Mode != ExprType {
					info.Category = ValueAddressable
				}
			} else if operand.Type.Valid() && a.info.TypeExact(operand.Type) {
				a.addDiagnostic("semantic.deref.type", "cannot dereference a non-pointer value", expr.Span)
			}
		}
	case ast.ExprIndex:
		if expr.Operand != nil {
			operand := a.info.Exprs[expr.Operand.NodeID]
			if operand.Type.Kind == types.TypeParameter && a.typeParameterInScope(operand.Type, expr.NodeID) {
				if _, elem, ok := a.typeParameterIndexTypes(operand.Type); ok {
					info.Type = elem
					info.Category = ValueAddressable
					terms, _ := a.typeParameterTerms(operand.Type)
					for _, term := range terms {
						view := a.info.Relations.View(term)
						switch view.Shape() {
						case types.Map:
							if info.Category != Value {
								info.Category = ValueMapIndex
							}
						case types.Array:
							if !operand.Category.Addressable() {
								info.Category = Value
							}
						case types.Slice, types.Pointer:
						default:
							info.Category = Value
						}
					}
				} else if !a.deferTypeParameterCheck(operand.Type) {
					a.addDiagnostic("semantic.generic.index_constraint", "type parameter constraint does not permit indexing", expr.Span)
				}
				break
			}
			view := a.info.Relations.View(operand.Type)
			if expr.Index != nil {
				if key, _, ok := view.Map(); ok {
					a.validateAssignments([]ast.Expression{*expr.Index}, []types.TypeRef{key})
				} else if a.info.TypeExact(operand.Type) {
					a.validateIndices(expr, view)
				}
			}
			if _, elem, ok := view.Array(); ok {
				info.Type = elem
				if operand.Category.Addressable() {
					info.Category = ValueAddressable
				}
			} else if key, elem, ok := view.Map(); ok && key.Valid() {
				info.Type = elem
				info.Category = ValueMapIndex
			} else if elem, ok := view.Elem(); ok && view.Shape() == types.Slice {
				info.Type = elem
				info.Category = ValueAddressable
			} else if elem, ok := view.Elem(); ok && view.Shape() == types.Pointer {
				if _, arrayElem, arrayOK := a.info.Relations.View(elem).Array(); arrayOK {
					info.Type = arrayElem
					info.Category = ValueAddressable
				}
			} else if primitive, ok := view.Primitive(); ok && primitive == types.PrimitiveString {
				info.Type = types.Builtin(types.PrimitiveUint8)
			}
		}
	case ast.ExprSlice:
		if expr.Operand != nil {
			operand := a.info.Exprs[expr.Operand.NodeID]
			if operand.Type.Kind == types.TypeParameter && a.typeParameterInScope(operand.Type, expr.NodeID) {
				if a.typeParameterSliceable(operand.Type, expr.Max != nil) {
					info.Type = operand.Type
				} else if !a.deferTypeParameterCheck(operand.Type) {
					a.addDiagnostic("semantic.generic.slice_constraint", "type parameter constraint does not permit slicing", expr.Span)
				}
				break
			}
			view := a.info.Relations.View(operand.Type)
			arrayView := view
			if elem, ok := view.Elem(); ok && view.Shape() == types.Pointer {
				arrayView = a.info.Relations.View(elem)
			}
			if view.Shape() == types.Slice {
				info.Type = operand.Type
			} else if _, elem, ok := arrayView.Array(); ok {
				if view.Shape() == types.Array && !operand.Category.Addressable() {
					a.addDiagnostic("semantic.slice.array_addressable", "cannot slice an unaddressable array value", expr.Operand.Span)
				}
				info.Type = a.storeDerivedType(expr.NodeID, "slice", types.Slice, elem)
			} else if primitive, ok := view.Primitive(); ok && primitive == types.PrimitiveString {
				if expr.Max != nil {
					a.addDiagnostic("hirgen.slice.full_string", "full slice expression is not valid for strings", expr.Span)
				}
				info.Type = operand.Type
			} else if a.info.TypeExact(operand.Type) {
				if expr.Max != nil {
					a.addDiagnostic("hirgen.slice.full_type", "full slice expression requires an array, pointer to array, or slice operand", expr.Span)
				} else {
					a.addDiagnostic("semantic.slice.type", "cannot slice this value", expr.Operand.Span)
				}
			}
			if info.Type.Valid() {
				a.validateIndices(expr, view)
			}
		}
	case ast.ExprReceive:
		if expr.Operand != nil {
			operand := a.info.Exprs[expr.Operand.NodeID]
			if operand.Type.Kind == types.TypeParameter && a.typeParameterInScope(operand.Type, expr.NodeID) {
				if elem, ok := a.typeParameterReceiveElem(operand.Type); ok {
					info.Type = elem
				} else if !a.deferTypeParameterCheck(operand.Type) {
					a.addDiagnostic("semantic.generic.receive_constraint", "type parameter constraint does not permit receive", expr.Span)
				}
				break
			}
			if direction, elem, ok := a.info.Relations.View(operand.Type).Waitable(); ok && direction != types.ChannelSend {
				info.Type = elem
			} else if a.info.TypeExact(operand.Type) {
				a.addDiagnostic("semantic.receive.channel", "receive requires a receive-capable channel", expr.Span)
			}
		}
	case ast.ExprSelector:
		info = a.finalizeSelector(expr, info)
	case ast.ExprInstruction:
		info = a.analyzeInstruction(expr)
	case ast.ExprCall:
		if expr.Callee == nil {
			break
		}
		for i := range expr.Args {
			if a.info.Exprs[expr.Args[i].NodeID].Mode == ExprNoValue {
				a.addDiagnostic("semantic.call.argument.no_value", "call argument produces no value", expr.Args[i].Span)
			}
		}
		callee := a.info.Exprs[expr.Callee.NodeID]
		if callee.Mode == ExprBuiltin {
			if object, ok := a.info.Object(callee.Object); ok {
				info = a.finalizeBuiltinCall(expr, info, object.Name)
				a.info.Calls[expr.NodeID] = CallInfo{Kind: CallBuiltin, Callee: object.ID, Target: info.Type}
				a.validateBuiltinOperandTypes(expr, object.Name)
			}
			break
		}
		if callee.Mode == ExprType {
			info.Type = callee.Type
			info.Mode = ExprValue
			if len(expr.Args) == 1 && a.info.Exprs[expr.Args[0].NodeID].Mode == ExprConstant {
				if _, primitive := a.info.Relations.View(callee.Type).Primitive(); primitive {
					info.Mode = ExprConstant
				}
			}
			info.Results = []types.TypeRef{callee.Type}
			a.info.Calls[expr.NodeID] = CallInfo{Kind: CallConversion, Callee: callee.Object, Target: callee.Type}
			a.validateConversion(expr, callee.Type)
			break
		}
		if callee.Mode == ExprBuiltin || callee.Mode == ExprPackage {
			break
		}
		if a.inLayout {
			if resolved := a.inferConcreteCall(expr); resolved.Valid() {
				callee.Type = resolved
			}
		}
		signature, ok := a.info.Relations.View(callee.Type).Function()
		if !ok || !validFunctionSignature(signature) {
			break
		}
		if a.inLayout {
			n := len(a.expressionListTypes(expr.Args))
			want := len(signature.Params)
			if !signature.Variadic && (expr.Ellipsis || n != want) || signature.Variadic && (n < want-1 || expr.Ellipsis && n != want) {
				a.addDiagnostic("hirgen.call.arg_count", "argument count does not match parameters", expr.Span)
			}
		}
		call := a.info.Calls[expr.NodeID]
		call.Kind = CallFunction
		if selection := a.info.Selections[expr.Callee.NodeID]; selection.Kind == SelectionMethod {
			if selection.Interface {
				call.Kind = CallInterfaceMethod
			} else {
				call.Kind = CallMethod
			}
		}
		call.Callee = callee.Object
		call.Signature = signature
		call.Variadic = signature.Variadic
		targets := make([]types.TypeRef, len(signature.Params))
		for i, param := range signature.Params {
			targets[i] = param.Type
		}
		if signature.Variadic && !expr.Ellipsis && len(targets) != 0 && len(expr.Args) >= len(targets)-1 {
			element, ok := a.info.Relations.View(targets[len(targets)-1]).Elem()
			if ok {
				targets = targets[:len(targets)-1]
				for len(targets) < len(expr.Args) {
					targets = append(targets, element)
				}
			}
		}
		// Uninstantiated function parameters are inference variables at this
		// call site. A constant argument need only fit the inferred type.
		for i, target := range targets {
			if target.Kind == types.TypeParameter && !a.typeParameterInScope(target, expr.NodeID) {
				targets[i] = types.TypeRef{}
			}
		}
		a.validateAssignments(expr.Args, targets)
		if object, found := a.info.Object(callee.Object); found && object.Scope == a.info.PackageScope {
			if descriptor, intrinsic := SourcePrimitive(a.info.ModulePath, object.Name); intrinsic {
				actual := types.FormatSignature(a.info.TypeTable, signature)
				if actual != descriptor.Signature {
					a.addDiagnostic("semantic.intrinsic.signature", "intrinsic "+string(descriptor.ID)+" has signature "+actual+", want "+descriptor.Signature, expr.Span)
				} else {
					call.Kind = CallIntrinsic
					a.info.IntrinsicCalls[expr.NodeID] = descriptor
				}
			}
		}
		a.info.Calls[expr.NodeID] = call
		info.Signature = nil
		info.Results = append([]types.TypeRef(nil), signature.Results...)
		switch len(signature.Results) {
		case 0:
			info.Type = types.VoidType()
			info.Mode = ExprNoValue
		case 1:
			info.Type = signature.Results[0]
			info.Mode = ExprValue
			if resultSignature, ok := a.info.Relations.View(info.Type).Function(); ok {
				info.Signature = &resultSignature
			}
		default:
			info.Type = types.TypeRef{}
			info.Mode = ExprMultiValue
		}
	}
	a.info.Exprs[expr.NodeID] = info
}

// Indexing excludes the upper bound. Slicing includes it, and every
// pair of constant indices must be ordered even across a dynamic index.
func (a *analyzer) validateIndices(expr *ast.Expression, view types.TypeView) {
	scope := a.info.NodeScopes[expr.NodeID]
	bound, _, bounded := view.Array()
	if elem, ok := view.Elem(); ok && view.Shape() == types.Pointer {
		bound, _, bounded = a.info.Relations.View(elem).Array()
	}
	if primitive, ok := view.Primitive(); ok && primitive == types.PrimitiveString {
		if value, ok := a.evaluateConstantExpression(*expr.Operand, scope); ok {
			if text, ok := value.StringValue(); ok {
				bound, bounded = int64(len(text)), true
			}
		}
	}
	indices := []*ast.Expression{expr.Start, expr.End, expr.Max}
	if expr.Kind == ast.ExprIndex {
		indices = []*ast.Expression{expr.Index}
	}
	var previous int64
	for _, index := range indices {
		if index == nil {
			continue
		}
		info := a.info.Exprs[index.NodeID]
		if !info.Untyped && a.info.TypeExact(info.Type) && !numericInteger(a.info.Relations.View(info.Type).NumericInfo()) {
			a.addDiagnostic("hirgen.index.type", "index expression must be integer", index.Span)
			continue
		}
		value, ok := a.evaluateConstantExpression(*index, scope)
		if !ok {
			continue
		}
		n, fits := value.Int64()
		if expr.Kind == ast.ExprIndex {
			if !fits || n < 0 || bounded && bound >= 0 && n >= bound {
				a.addDiagnostic("semantic.index.range", "constant index is outside the indexed value", index.Span)
			}
			return
		}
		switch {
		case !fits || bounded && bound >= 0 && n > bound:
			a.addDiagnostic("hirgen.slice.range", "constant slice index is out of range", index.Span)
		case n < 0:
			a.addDiagnostic("hirgen.slice.negative", "constant slice index must be non-negative", index.Span)
		case n < previous:
			a.addDiagnostic("hirgen.slice.order", "constant slice indices must be in increasing order", index.Span)
		}
		previous = n
	}
}

func (a *analyzer) expressionListTypes(expressions []ast.Expression) []types.TypeRef {
	if len(expressions) == 1 {
		info := a.info.Exprs[expressions[0].NodeID]
		if len(info.Results) > 1 {
			return append([]types.TypeRef(nil), info.Results...)
		}
	}
	out := make([]types.TypeRef, 0, len(expressions))
	for i := range expressions {
		info := a.info.Exprs[expressions[i].NodeID]
		if info.Type.Valid() && info.Mode != ExprNoValue && info.Mode != ExprMultiValue {
			out = append(out, info.Type)
		} else {
			out = append(out, types.TypeRef{})
		}
	}
	return out
}

func (a *analyzer) assignmentExpressionTypes(expressions []ast.Expression, targets int) []types.TypeRef {
	if len(expressions) > 1 {
		for i := range expressions {
			if a.info.Exprs[expressions[i].NodeID].Mode == ExprMultiValue {
				return nil
			}
		}
	}
	typesList := a.expressionListTypes(expressions)
	if len(expressions) != 1 || targets != 2 || len(typesList) == targets {
		return typesList
	}
	expr := expressions[0]
	info := a.info.Exprs[expr.NodeID]
	if expr.Kind == ast.ExprReceive || expr.Kind == ast.ExprAssert || info.Category == ValueMapIndex {
		return []types.TypeRef{info.Type, types.Builtin(types.PrimitiveBool)}
	}
	return typesList
}

func (a *analyzer) classifyBracket(expr *ast.Expression) {
	if expr.Operand == nil {
		return
	}
	operand := a.info.Exprs[expr.Operand.NodeID]
	parameters := len(a.info.GenericDecls[operand.Object])
	if parameters == 0 {
		selection := a.info.Selections[expr.Operand.NodeID]
		parameters = len(a.genericParameters(operand.Object, selection))
	}
	if parameters == 0 {
		return
	}
	var args []ast.Expression
	if expr.Kind == ast.ExprIndex && expr.Index != nil {
		args = []ast.Expression{*expr.Index}
	} else {
		args = expr.Args
	}
	typeArgs := make([]types.TypeRef, 0, len(args))
	for i := range args {
		arg := a.info.Exprs[args[i].NodeID]
		if arg.Mode != ExprType || !arg.Type.Valid() {
			return
		}
		typeArgs = append(typeArgs, arg.Type)
	}
	a.info.Instances[expr.NodeID] = InstanceInfo{Generic: operand.Object, Operand: expr.Operand.NodeID, Base: operand.Type, TypeArgs: typeArgs}
	info := a.info.Exprs[expr.NodeID]
	info.Mode = ExprValue
	info.Object = operand.Object
	if operand.Mode == ExprType && len(typeArgs) == parameters {
		id := types.TypeID("instance." + strconv.FormatUint(uint64(expr.NodeID), 10))
		node := types.TypeNode{ID: id, Kind: types.Instance, Base: operand.Type, TypeArgs: typeArgs}
		_ = a.info.TypeTable.Add(node)
		info.Type = types.Ref(node)
		info.Mode = ExprType
	}
	a.info.Exprs[expr.NodeID] = info
}
