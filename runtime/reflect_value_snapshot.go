package runtime

import (
	"errors"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func reflectValueSnapshot(ctx intrinsicContext, value vmValue) (vmValue, error) {
	return reflectValueSnapshotWithTarget(ctx, value, vmValue{}, false, false, true)
}

// Pointer traversal and refreshing a Value preserve the non-sticky restriction
// of an unexported embedded field; selecting a child field clears it.
func reflectCopyEmbeddedReadOnly(out vmValue, source reflectValueFields) vmValue {
	if reflectBoolField(source.get("embeddedReadOnly")) {
		setReflectValueFlag(out.payload().(*vmStruct), "embeddedReadOnly", true)
	}
	return out
}

func reflectValueSnapshotWithTarget(ctx intrinsicContext, value, target vmValue, addressable, settable, interfaceable bool) (vmValue, error) {
	module := reflectRelationModule(ctx)
	info := reflectTypeInfoForValue(module, value)
	out := newRuntimeStructValue(module, "reflect.Value", nil)
	fields, ok := out.payload().(*vmStruct)
	if !ok || fields == nil {
		return vmValue{}, errors.New("reflect: invalid Value schema")
	}
	flags := uint64(1)
	setRuntimeStructField(fields, "valueType", reflectTypeRecord(ctx, info))
	setRuntimeStructField(fields, "data", newVMValue("Any", value))
	if target.Type.Valid() || target.payload() != nil {
		setRuntimeStructField(fields, "target", newVMValue("Any", target))
	}
	if addressable {
		flags |= 2
	}
	if settable {
		flags |= 4
	}
	if interfaceable {
		flags |= 8
	}
	setRuntimeStructField(fields, "flags", newVMValue("Uint", flags))
	return out, nil
}

func reflectTypeInfoForValue(module *moduleInstance, value vmValue) TypeInfo {
	if value.Type.ShapeKind() != types.Function && !value.Type.Primitive(types.PrimitiveFunction) {
		return reflectTypeInfoForTypeText(module, value.Type.String())
	}
	payload := value.payload()
	if ref, ok := payload.(functionRef); ok {
		if target, fn, ok := reflectFunctionRefTarget(module, ref); ok {
			signature := fn.Decl.Signature
			info := reflectTypeInfoForTypeText(target, types.FormatSignature(&target.executable.Artifact.TypeTable, signature))
			info.Kind = "function"
			info.Variadic = fn.Decl.Signature.Variadic
			return info
		}
	}
	if target, ok := payload.(reflectMethodTarget); ok {
		signature := target.Method.SignatureType.String()
		info := reflectTypeInfoForTypeText(module, signature)
		info.Kind = "function"
		info.Variadic = target.Method.Variadic
		return info
	}
	if target, ok := payload.(reflectUnboundMethodTarget); ok {
		signature := reflectUnboundMethodSignature(
			target.Method.ReceiverType.String(),
			target.Method.SignatureType.String(),
		)
		info := reflectTypeInfoForTypeText(module, signature)
		info.Kind = "function"
		info.QualifiedType = signature
		info.Variadic = target.Method.Variadic
		return info
	}
	return reflectTypeInfoForTypeText(module, value.Type.String())
}

func reflectFunctionRefTarget(module *moduleInstance, ref functionRef) (*moduleInstance, *loadedFunction, bool) {
	if module == nil {
		return nil, nil, false
	}
	target, err := module.vm.moduleForFunctionRef(module, ref)
	if err != nil || target == nil || target.executable == nil {
		return nil, nil, false
	}
	fn, ok := target.executable.Functions[ref.FunctionID]
	return target, fn, ok
}

func reflectPointerMethodsForValueType(module *moduleInstance, typ string) []TypeMethodInfo {
	if module == nil {
		return nil
	}
	element, ok := coerceRuntimeType(typ).PointerElem()
	if !ok {
		return nil
	}
	elem := strings.TrimSpace(element.String())
	if target, name, ok := module.qualifiedTypeModule(elem); ok {
		if info, ok := target.findType(name); ok {
			return info.Methods
		}
		return nil
	}
	if info, ok := module.findType(elem); ok {
		return info.Methods
	}
	return nil
}
