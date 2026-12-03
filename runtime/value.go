package runtime

import (
	"errors"
	"fmt"
	"math"

	"github.com/d7z-team/mini-go/compiler/types"
)

type vmScalarKind uint8

const (
	vmScalarSigned vmScalarKind = iota + 1
	vmScalarUnsigned
	vmScalarFloat
	vmScalarBool
)

type vmValue struct {
	Type        vmType
	Data        any
	ref         guestRef
	offset      uint32
	heap        *managedHeap
	owner       *vm
	module      *moduleInstance
	layouts     *preparedLayoutRegistry
	scalar      uint64
	scalarKind  vmScalarKind
	inlineOwner *frame
	inlineIndex int
	inlineTemp  bool
	dynamicType vmType
	dynamicKind managedValueRepresentation
	dynamicHi   uint64
}

// payload exposes only detached data and scalar lanes. Published aggregate
// values are decoded by their prepared typed view; they must never resolve to
// an owning host object through a generic heap lookup.
func (value vmValue) payload() any {
	if value.Data == nil && value.inlineOwner != nil && !value.ref.valid() &&
		(value.Type.ShapeKind() == types.Struct || value.Type.ShapeKind() == types.Array) {
		owner := value.inlineOwner
		var layout preparedValueLayout
		var raw []byte
		if value.inlineTemp {
			layout, raw, _ = owner.tempLayout(value.inlineIndex)
		} else {
			layout, raw, _ = owner.inlineLayout(value.inlineIndex)
		}
		return readInlineAggregateOwned(owner.module, value.Type, layout, raw, owner.allocationBatch).Data
	}
	if value.dynamicType.descriptor != nil {
		if inner, present, _ := value.dynamicValue(); present {
			return inner
		}
		return nil
	}
	if !value.ref.valid() {
		return value.Data
	}
	if value.scalarKind != 0 {
		return value.materializedData()
	}
	switch value.Type.ShapeKind() {
	case types.Primitive:
		if boolean, ok := value.boolValue(); ok {
			return boolean
		}
		if _, ok := value.Type.NumericInfo(); ok {
			decoded := decodeManagedInline(value.heap, value.ref, value.offset, value.Type, preparedValueLayout{}, value.layouts, value.owner)
			return decoded.materializedData()
		}
		if text, ok := materializeManagedString(value); ok {
			return text
		}
		if value.Type.Primitive(types.PrimitiveFunction) {
			if function, ok := materializeManagedFunction(value); ok {
				return function
			}
		}
	case types.Any, types.Interface:
		if inner, ok := materializeManagedDynamic(value); ok {
			return inner
		}
	case types.Slice:
		if slice, ok := materializeManagedSlice(value); ok {
			return slice
		}
	case types.Array:
		if array, ok := materializeManagedArray(value); ok {
			return array
		}
	case types.Struct:
		if structure, ok := materializeManagedStruct(value); ok {
			return structure
		}
	case types.Pointer:
		if pointer, ok := materializeManagedPointer(value); ok {
			return pointer
		}
	case types.Function:
		if function, ok := materializeManagedFunction(value); ok {
			return function
		}
	case types.Map:
		if managedMap, ok := materializeManagedMap(value); ok {
			return managedMap
		}
	case types.Waitable:
		if waitable, ok := materializeManagedWaitable(value); ok {
			if waitable.mutex != nil {
				return waitable.mutex
			}
			return waitable
		}
	}
	return nil
}

// dynamicValue reads an interface/Any lane without boxing the concrete value
// into a Go interface. The concrete type and scalar/reference descriptor are
// snapshots; they remain valid when a source activation is reused.
func (value vmValue) dynamicValue() (vmValue, bool, error) {
	if value.dynamicType.descriptor != nil {
		encoded := managedValueEncoding{typ: value.dynamicType, representation: value.dynamicKind, lo: value.scalar, hi: value.dynamicHi, ref: value.ref}
		return decodeManagedValueWithLayouts(encoded, value.heap, value.layouts, value.owner), true, nil
	}
	if value.ref.valid() {
		inner, present := materializeManagedDynamic(value)
		return inner, present, nil
	}
	if value.Data == nil {
		return vmValue{}, false, nil
	}
	inner, valid := value.Data.(vmValue)
	if !valid {
		return vmValue{}, false, errors.New("invalid dynamic value payload")
	}
	return inner, true, nil
}

func (value *vmValue) setPayload(payload any) {
	if value == nil {
		return
	}
	if value.ref.valid() {
		// Published values are mutated through their prepared page layout.
		return
	}
	if owner := value.inlineOwner; owner != nil {
		if structure, ok := payload.(*vmStruct); ok && structure != nil && structure.inlineRaw != nil {
			value.Data = payload
			return
		}
		if array, ok := payload.(*vmArray); ok && array != nil && array.inlineRaw != nil {
			value.Data = payload
			return
		}
		if payload == value.Data {
			return
		}
		updated := *value
		updated.Data = payload
		var err error
		if value.inlineTemp {
			err = owner.writeTempValue(value.inlineIndex, updated)
		} else {
			err = owner.writeInlineLocal(value.inlineIndex, updated)
		}
		if err != nil {
			owner.recordStorageFailure(fmt.Errorf("update inline aggregate: %w", err))
		}
		return
	}
	value.Data = payload
}

func (m *moduleInstance) detachedValue(value vmValue, payload any) vmValue {
	value.ref, value.heap, value.offset = guestRef{}, nil, 0
	value.inlineOwner, value.inlineIndex = nil, 0
	value.dynamicType, value.dynamicKind, value.dynamicHi = vmType{}, managedValueEmpty, 0
	value.Data = payload
	return m.adoptValue(value)
}

var vmScalarData = &struct{}{}

func newVMValue(typ, data any) vmValue {
	runtimeType, ok := typ.(vmType)
	if !ok {
		runtimeType = coerceRuntimeType(typ)
	}
	switch data := data.(type) {
	case vmValue:
		if shape := runtimeType.ShapeKind(); shape == types.Any || shape == types.Interface {
			// Normalize at the boxing boundary. Internal interface values hold
			// one concrete type and payload, including scalar zero and typed nil.
			if data.Type.ShapeKind() == types.Any || data.Type.ShapeKind() == types.Interface {
				inner, present, err := data.dynamicValue()
				if err != nil {
					return vmValue{Type: runtimeType, Data: data}
				}
				if !present {
					return vmValue{Type: runtimeType}
				}
				data = inner
			}
			if encoded, err := encodeManagedValue(data); err == nil {
				return vmValue{
					Type: runtimeType, dynamicType: data.Type, dynamicKind: encoded.representation,
					scalar: encoded.lo, dynamicHi: encoded.hi, ref: encoded.ref, offset: uint32(encoded.hi),
					heap: data.heap, owner: data.owner, layouts: data.layouts, module: data.module,
				}
			}
		}
		return vmValue{Type: runtimeType, Data: data}
	case []vmValue:
		return vmValue{Type: runtimeType, Data: &vmArray{vmSlice: vmSlice{
			vmSliceStorage: newValueSliceStorage(data), Len: len(data), Cap: len(data),
		}}}
	case bool:
		var scalar uint64
		if data {
			scalar = 1
		}
		return vmValue{Type: runtimeType, Data: data, scalar: scalar}
	case int:
		return newSignedVMValue(runtimeType, int64(data))
	case int8:
		return newSignedVMValue(runtimeType, int64(data))
	case int16:
		return newSignedVMValue(runtimeType, int64(data))
	case int32:
		return newSignedVMValue(runtimeType, int64(data))
	case int64:
		return newSignedVMValue(runtimeType, data)
	case uint:
		return newUnsignedVMValue(runtimeType, uint64(data))
	case uint8:
		return newUnsignedVMValue(runtimeType, uint64(data))
	case uint16:
		return newUnsignedVMValue(runtimeType, uint64(data))
	case uint32:
		return newUnsignedVMValue(runtimeType, uint64(data))
	case uint64:
		return newUnsignedVMValue(runtimeType, data)
	case float32:
		return newFloatVMValue(runtimeType, float64(data))
	case float64:
		return newFloatVMValue(runtimeType, data)
	case complex64:
		return vmValue{Type: runtimeType, Data: complex128(data)}
	case complex128:
		return vmValue{Type: runtimeType, Data: data}
	}
	return vmValue{Type: runtimeType, Data: data}
}

func newBoolValue(value bool) vmValue {
	var scalar uint64
	if value {
		scalar = 1
	}
	return vmValue{Type: boolRuntimeType, Data: value, scalar: scalar}
}

func newSignedVMValue(typ vmType, value int64) vmValue {
	return vmValue{Type: typ, Data: vmScalarData, scalar: uint64(value), scalarKind: vmScalarSigned}
}

func newUnsignedVMValue(typ vmType, value uint64) vmValue {
	return vmValue{Type: typ, Data: vmScalarData, scalar: value, scalarKind: vmScalarUnsigned}
}

func newFloatVMValue(typ vmType, value float64) vmValue {
	return vmValue{Type: typ, Data: vmScalarData, scalar: math.Float64bits(value), scalarKind: vmScalarFloat}
}

func (value vmValue) signedValue() (int64, bool) {
	return int64(value.scalar), value.scalarKind == vmScalarSigned
}

func (value vmValue) unsignedValue() (uint64, bool) {
	return value.scalar, value.scalarKind == vmScalarUnsigned
}

func (value vmValue) floatValue() (float64, bool) {
	return math.Float64frombits(value.scalar), value.scalarKind == vmScalarFloat
}

// boolValue reads the packed boolean lane before consulting the detached
// boundary payload. Boolean values are ubiquitous in branch and comparison
// opcodes, so they must not resolve a managed record or allocate a boxed bool
// just to decide a branch.
func (value vmValue) boolValue() (bool, bool) {
	if value.Type.Primitive(types.PrimitiveBool) {
		return value.scalar != 0, true
	}
	boolean, ok := value.Data.(bool)
	return boolean, ok
}

// materializedData exposes scalar values at presentation and reflection
// boundaries. The instruction loop uses the typed accessors above so numeric
// results remain allocation-free.
func (value vmValue) materializedData() any {
	switch value.scalarKind {
	case vmScalarSigned:
		return int64(value.scalar)
	case vmScalarUnsigned:
		return value.scalar
	case vmScalarFloat:
		return math.Float64frombits(value.scalar)
	default:
		// Detached, managed and inline dynamic values share the same
		// presentation projection. Their declared type stays on the value.
		payload := value.payload()
		if decoded, ok := payload.(vmValue); ok {
			return decoded.materializedData()
		}
		return payload
	}
}
