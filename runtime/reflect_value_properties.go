package runtime

import (
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
)

// Scalar reads project only the requested property from a live value/position.
// Property numbers are owned by reflect's source wrappers, under IntrinsicSchema.
func reflectValueReader(resultType string) intrinsicFunc {
	return func(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("reflect scalar read expects 2 arguments, got %d", len(args))
		}
		result, err := readReflectProperty(ctx, args[0], args[1])
		if err == nil && !result.Type.Equal(predeclaredRuntimeTypes[resultType]) {
			err = errors.New("reflect: property result type mismatch")
		}
		if err != nil {
			return []vmValue{ctx.module.zeroValue(resultType), newVMValue("String", err.Error()), newBoolValue(false)}, nil
		}
		return []vmValue{result, newVMValue("String", ""), newBoolValue(true)}, nil
	}
}

func readReflectProperty(ctx intrinsicContext, reflected, propertyValue vmValue) (vmValue, error) {
	fields, err := reflectValuePayload(reflected)
	if err != nil {
		return vmValue{}, err
	}
	current, ok, err := reflectCurrentValue(fields)
	if err != nil {
		return vmValue{}, err
	}
	if !ok {
		return vmValue{}, errors.New("reflect: read of invalid Value")
	}
	property, valid := propertyValue.unsignedValue()
	if !valid {
		return vmValue{}, errors.New("reflect: invalid value property")
	}
	switch property {
	case 0:
		if value, valid := current.materializedData().(bool); valid {
			return newBoolValue(value), nil
		}
	case 1:
		if value, valid := current.signedValue(); valid {
			return newVMValue("Int64", value), nil
		}
	case 2:
		if value, valid := current.unsignedValue(); valid {
			return newVMValue("Uint64", value), nil
		}
	case 3:
		if value, valid := current.floatValue(); valid {
			return newVMValue("Float64", value), nil
		}
	case 4:
		if value, valid := current.materializedData().(complex128); valid {
			return newVMValue("Complex128", value), nil
		}
	case 5:
		if value, valid := current.materializedData().(string); valid {
			return newVMValue("String", value), nil
		}
	case 6:
		return newVMValue("Int", reflectValueLen(ctx.module, current)), nil
	case 7:
		return newVMValue("Int", reflectValueCap(ctx.module, current)), nil
	case 8:
		return newBoolValue(reflectValueIsZero(ctx.module, current)), nil
	case 9:
		return newBoolValue(reflectValueIsNil(current, reflectTypeInfoForValue(ctx.module, current))), nil
	case 10:
		return newVMValue("Uint64", ctx.vm.reflectReferenceID(current)), nil
	}
	return vmValue{}, errors.New("reflect: value does not support requested property")
}

func reflectValueWrite(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("reflect.value_write expects 3 arguments, got %d", len(args))
	}
	err := writeReflectProperty(ctx, args[0], args[1], args[2])
	if err != nil {
		return []vmValue{newVMValue("String", err.Error()), newBoolValue(false)}, nil
	}
	return []vmValue{newVMValue("String", ""), newBoolValue(true)}, nil
}

func writeReflectProperty(ctx intrinsicContext, reflected, input, propertyValue vmValue) error {
	fields, err := reflectValuePayload(reflected)
	var pointer *vmPointer
	var location vmPointer
	if err == nil && !reflectBoolField(fields.get("settable")) {
		err = errors.New("reflect: Set of unsettable Value")
	}
	if err == nil {
		var target vmValue
		var ok bool
		target, ok, err = reflectTargetPayload(fields)
		if err == nil && !ok {
			err = errors.New("reflect: Set of unsettable Value")
		}
		if err == nil {
			if view, managed := managedPointerView(target); managed {
				location = view
				pointer = &location
			} else {
				pointer, err = pointerValue(target)
			}
		}
	}
	if err == nil {
		value, ok, dynamicErr := reflectDynamicValue(ctx, input)
		err = dynamicErr
		property, valid := propertyValue.unsignedValue()
		if err == nil && (!ok || !valid || property > 5) {
			err = errors.New("reflect: invalid scalar assignment")
		}
		if err == nil {
			kind := pointer.Type.Underlying().ref().Primitive
			sourceKind := value.Type.Underlying().ref().Primitive
			for _, primitive := range [...]types.PrimitiveKind{sourceKind, kind} {
				matches := property == 0 && primitive == types.PrimitiveBool ||
					property == 1 && primitive >= types.PrimitiveInt && primitive <= types.PrimitiveInt64 ||
					property == 2 && primitive >= types.PrimitiveUint && primitive <= types.PrimitiveUintptr ||
					property == 3 && (primitive == types.PrimitiveFloat32 || primitive == types.PrimitiveFloat64) ||
					property == 4 && (primitive == types.PrimitiveComplex64 || primitive == types.PrimitiveComplex128) ||
					property == 5 && primitive == types.PrimitiveString
				if !matches {
					err = errors.New("reflect: scalar assignment kind mismatch")
					break
				}
			}
			if err == nil {
				value, err = ctx.module.convertValue(value, pointer.Type)
				if err == nil {
					err = pointer.storeValue(value, false)
				}
			}
		}
	}
	return err
}
