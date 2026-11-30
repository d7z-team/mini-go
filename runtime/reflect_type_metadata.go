package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func reflectRuntimeTypeFromTypeValue(ctx intrinsicContext, value vmValue) (string, error) {
	info, err := reflectResolvedTypeInfo(ctx, value)
	if err != nil {
		return "", err
	}
	typ := strings.TrimSpace(info.Key)
	if typ == "" {
		return "", errors.New("reflect: empty Type")
	}
	return typ, nil
}

func reflectCellPointer(module *moduleInstance, typ, identity string, value vmValue) vmValue {
	cell := newSlot(coerceRuntimeType(typ), module, false)
	cell.publish(value)
	return newTargetPointer(&vmPointer{Type: coerceRuntimeType(typ), Identity: identity, target: pointerCell, module: module, cell: cell})
}

func reflectZeroValue(module *moduleInstance, typ string) vmValue {
	typ = strings.TrimSpace(typ)
	if module != nil {
		if target, name, ok := module.qualifiedTypeModule(typ); ok {
			value := target.zeroValue(name)
			return target.qualifyValueForExport(value)
		}
		return module.zeroValue(typ)
	}
	return zeroVMValue(typ)
}

func reflectRelationModule(ctx intrinsicContext) *moduleInstance {
	base := ctx.module
	if base == nil && ctx.vm != nil {
		base = ctx.vm.rootModule()
	}
	return base
}

func reflectTypeRecord(ctx intrinsicContext, info TypeInfo) vmValue {
	vm, module := ctx.vm, reflectRelationModule(ctx)
	key := strings.TrimSpace(info.Key)
	info.Key = key
	if module != nil && module.revision != nil && module.registry != nil && !isPrimitiveTypeName(key) {
		// Static views follow their immutable code owner. Instance-interned
		// dynamic shapes have a separate lifetime and quota.
		if _, _, named := module.qualifiedTypeModule(key); !named {
			vm.reflectTypes.store(key, info)
		}
		return reflectTypeValue(module, info)
	}
	if vm != nil {
		vm.reflectTypes.store(key, info)
		if value, ok := vm.reflectTypeValues.load(key); ok {
			// The cache is an index, not a root. Detached values are safe to
			// reuse; a managed value must still point at a live record before it
			// is returned after a collection or revision close.
			if value.ref.valid() {
				if vm.heap == nil || value.heap != vm.heap {
					vm.reflectTypeValues.delete(key)
				} else if _, err := vm.heap.resolveObject(value.ref); err != nil {
					vm.reflectTypeValues.delete(key)
				} else {
					return value
				}
			} else {
				return value
			}
		}
	}
	value := reflectTypeValue(module, info)
	if vm != nil {
		value = vm.reflectTypeValues.loadOrStore(key, value)
	}
	return value
}

func reflectTypeRelationArgs(ctx intrinsicContext, routeID string, args []vmValue) (vmType, vmType, error) {
	if len(args) != 2 {
		return vmType{}, vmType{}, fmt.Errorf("%s expects 2 arguments, got %d", routeID, len(args))
	}
	module := reflectRelationModule(ctx)
	if module == nil {
		return vmType{}, vmType{}, errors.New("reflect: type relation requires VM context")
	}
	source, err := reflectResolvedTypeInfo(ctx, args[0])
	if err != nil {
		return vmType{}, vmType{}, err
	}
	target, err := reflectResolvedTypeInfo(ctx, args[1])
	if err != nil {
		return vmType{}, vmType{}, err
	}
	sourceType := module.resolvedRuntimeType(source.Key)
	targetType := module.resolvedRuntimeType(target.Key)
	if !sourceType.Valid() || !targetType.Valid() {
		return vmType{}, vmType{}, fmt.Errorf("%s received an unavailable Type", routeID)
	}
	return sourceType, targetType, nil
}

func reflectTypeValue(module *moduleInstance, info TypeInfo) vmValue {
	key := strings.TrimSpace(info.Key)
	typ := module.resolvedRuntimeType(key).Underlying()
	length, _, _ := typ.ArrayInfo()
	node, _ := typ.Node()
	directory, records, fieldPackage := node.FieldDirectory, node.FieldRecords, info.PkgPath
	if len(info.Fields) != 0 {
		for _, field := range info.Fields {
			if field.PkgPath != "" {
				fieldPackage = field.PkgPath
				break
			}
		}
		if directory == "" || records == "" {
			fields := make([]types.Field, len(info.Fields))
			for i, field := range info.Fields {
				fields[i] = types.Field{Name: field.Name, Embedded: field.Embedded, Tag: field.Tag}
			}
			if directory == "" {
				directory = types.FieldDirectory(fields)
			}
			if records == "" {
				offsets := make([]uint64, len(info.Fields))
				for i, field := range info.Fields {
					offsets[i] = field.Offset
				}
				records = types.FieldRecords(fields, offsets)
			}
		}
	}
	function, _ := typ.FunctionInfo()
	comparable := false
	if module != nil {
		comparable, _ = module.isComparableRuntimeType(typ, map[string]struct{}{})
	}
	var methodNames strings.Builder
	for _, method := range info.Methods {
		methodNames.WriteString(method.Name)
		methodNames.WriteByte(0)
	}
	value := newRuntimeStructValue(module, "reflect.runtimeType", map[string]vmValue{
		"key":            newVMValue("String", key),
		"kind":           newVMValue("Uint", uint64(reflectKindCode(typ))),
		"fieldRecords":   newVMValue("String", records),
		"fieldPackage":   newVMValue("String", fieldPackage),
		"fieldDirectory": newVMValue("String", directory),
		"methodNames":    newVMValue("String", methodNames.String()),
		"methodCount":    newVMValue("Int", int64(len(info.Methods))),
		"pkgPath":        newVMValue("String", info.PkgPath),
		"typeName":       newVMValue("String", reflectSourceTypeName(info)),
		"displayName":    newVMValue("String", reflectTypeDisplay(info)),
		"comparable":     newVMValue("Bool", comparable),
		"variadic":       newVMValue("Bool", info.Variadic || function.Signature.Variadic),
		"chanDir":        newVMValue("reflect.ChanDir", int64(info.ChanDir)),
		"inputCount":     newVMValue("Int", int64(len(function.Signature.Params))),
		"outputCount":    newVMValue("Int", int64(len(function.Signature.Results))),
		"fieldCount":     newVMValue("Int", int64(len(info.Fields))),
		"align":          newVMValue("Int", int64(info.Align)),
		"size":           newVMValue("Uint64", info.Size),
		"bits":           newVMValue("Int", int64(info.Bits)),
		"length":         newVMValue("Int", int64(length)),
	})
	if module != nil && module.registry != nil && !isPrimitiveTypeName(key) {
		if owner, ok := module.registry.module("reflect"); ok {
			if _, found := owner.executable.Functions["fn.methodAt"]; found {
				reader := newVMValue("Function", functionRef{ModulePath: "reflect", FunctionID: "fn.methodAt", exact: owner})
				setRuntimeStructField(value.payload().(*vmStruct), "owner", newVMValue("Any", reader))
			}
		}
	}
	return newVMValue("reflect.Type", value)
}

func reflectTypeValueForRuntimeType(ctx intrinsicContext, module *moduleInstance, typ vmType) vmValue {
	if !typ.Valid() {
		return zeroReflectTypeValue()
	}
	if typ.Ref.Kind == types.Named && typ.Ref.Named.ModulePath != "" && typ.Ref.Named.DeclID != "" && module != nil && module.registry != nil {
		if info, ok := module.registry.findType(typ.Ref.Named.ModulePath, string(typ.Ref.Named.DeclID)); ok {
			return reflectTypeRecord(ctx, info)
		}
	}
	if module == nil {
		return zeroReflectTypeValue()
	}
	info := reflectTypeInfoForTypeText(module, typ.String())
	return reflectTypeRecord(ctx, info)
}

func reflectKindCode(typ vmType) int {
	ref := typ.Ref
	if ref.Kind == types.Any {
		return 20
	}
	if ref.Kind == types.Primitive {
		switch ref.Primitive {
		case types.PrimitiveBool:
			return 1
		case types.PrimitiveInt:
			return 2
		case types.PrimitiveInt8:
			return 3
		case types.PrimitiveInt16:
			return 4
		case types.PrimitiveInt32:
			return 5
		case types.PrimitiveInt64:
			return 6
		case types.PrimitiveUint:
			return 7
		case types.PrimitiveUint8:
			return 8
		case types.PrimitiveUint16:
			return 9
		case types.PrimitiveUint32:
			return 10
		case types.PrimitiveUint64:
			return 11
		case types.PrimitiveUintptr:
			return 12
		case types.PrimitiveFloat32:
			return 13
		case types.PrimitiveFloat64:
			return 14
		case types.PrimitiveComplex64:
			return 15
		case types.PrimitiveComplex128:
			return 16
		case types.PrimitiveString:
			return 24
		case types.PrimitiveError:
			return 20
		case types.PrimitiveFunction:
			return 19
		}
	}
	switch typ.ShapeKind() {
	case types.Array:
		return 17
	case types.Waitable:
		return 18
	case types.Function:
		return 19
	case types.Interface:
		return 20
	case types.Map:
		return 21
	case types.Pointer:
		return 22
	case types.Slice:
		return 23
	case types.Struct:
		return 25
	default:
		return 0
	}
}

func reflectSourceTypeName(info TypeInfo) string {
	if strings.TrimSpace(info.ModulePath) != "" && strings.TrimSpace(info.Name) != "" {
		return info.Name
	}
	if info.Kind == "primitive" {
		return reflectSourceType(nil, coerceRuntimeType(info.Key))
	}
	return info.Name
}

func reflectTypeOK(value vmValue) []vmValue {
	return []vmValue{value, newVMValue("String", ""), newVMValue("Bool", true)}
}

func reflectTypeError(message string) []vmValue {
	if strings.TrimSpace(message) == "" {
		message = "reflect: invalid Type"
	}
	return []vmValue{zeroReflectTypeValue(), newVMValue("String", message), newVMValue("Bool", false)}
}

func reflectTypeInfoForTypeText(module *moduleInstance, typ string) TypeInfo {
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return TypeInfo{}
	}
	if module != nil && !strings.ContainsAny(typ, "<>{}(), ") {
		if owner, name, ok := module.qualifiedTypeModule(typ); ok {
			if decl, found := owner.executable.Types[name]; found {
				return owner.typeInfo(decl)
			}
		}
		if module.executable != nil {
			if decl, found := module.executable.Types[typ]; found {
				return module.typeInfo(decl)
			}
		}
	}
	qualified := typ
	if module != nil {
		qualified = module.qualifyLocalType(typ)
	}
	name := ""
	qualifiedName := ""
	if isPrimitiveTypeName(typ) {
		name = typ
		qualifiedName = typ
	} else if !strings.ContainsAny(qualified, "<>{}(), ") {
		qualifiedName = qualified
		name = qualified
		if dot := strings.LastIndex(qualified, "."); dot >= 0 && dot+1 < len(qualified) {
			name = qualified[dot+1:]
		}
	}
	info := TypeInfo{
		Key:           qualified,
		Name:          name,
		QualifiedName: qualifiedName,
		Kind:          canonicalTypeKind(qualified),
		Type:          typ,
		QualifiedType: qualified,
		Exported:      isExportedName(name),
	}
	if module != nil {
		runtimeType := module.resolvedRuntimeType(qualified)
		info.Display = reflectSourceType(module, runtimeType)
		if function, ok := runtimeType.FunctionInfo(); ok {
			info.Variadic = function.Signature.Variadic
		}
		info.Align, info.FieldAlign, info.Size, info.Bits, info.ChanDir = reflectTypeLayoutValues(module.reflectTypeLayout(typ))
	} else {
		info.Display = reflectSourceType(nil, coerceRuntimeType(qualified))
	}
	info.PkgPath = packagePathForType(info.ModulePath, info.Name)
	if module != nil && info.Kind == "pointer" {
		info.Methods = reflectPointerMethodsForValueType(module, qualified)
	}
	if module != nil && info.Kind == "struct" {
		info.Fields, _ = module.moduleStructFieldInfo(typ)
	}
	return info
}

func zeroReflectTypeValue() vmValue {
	return newVMValue("reflect.Type", nil)
}

func zeroReflectValueValue() vmValue {
	return newRuntimeStructValue(nil, "reflect.Value", map[string]vmValue{
		"valid":         newVMValue("Bool", false),
		"valueType":     zeroReflectTypeValue(),
		"data":          newVMValue("Any", nil),
		"target":        newVMValue("Any", nil),
		"addressable":   newVMValue("Bool", false),
		"settable":      newVMValue("Bool", false),
		"interfaceable": newVMValue("Bool", false),
		"zero":          newVMValue("Bool", true),
		"nilValue":      newVMValue("Bool", true),
		"length":        newVMValue("Int", int64(0)),
		"capacity":      newVMValue("Int", int64(0)),
		"boolValue":     newVMValue("Bool", false),
		"intValue":      newVMValue("Int64", int64(0)),
		"uintValue":     newVMValue("Uint64", uint64(0)),
		"floatValue":    newVMValue("Float64", float64(0)),
		"complexValue":  newVMValue("Complex128", complex128(0)),
		"stringValue":   newVMValue("String", ""),
	})
}
