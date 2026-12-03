package runtime

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) sliceValues(value vmValue) ([]vmValue, bool) {
	if !m.isSliceType(value.Type) {
		return nil, false
	}
	return sliceValues(value)
}

func (m *moduleInstance) sequenceElementType(typ any) string {
	runtimeType := m.resolvedRuntimeType(typ)
	if elem, ok := runtimeType.SliceElem(); ok {
		return elem.String()
	}
	if _, elem, ok := runtimeType.ArrayInfo(); ok {
		return elem.String()
	}
	if runtimeType.Primitive(types.PrimitiveString) {
		return "Uint8"
	}
	return "Any"
}

func (m *moduleInstance) isArrayType(typ any) bool {
	return m.resolvedRuntimeType(typ).ShapeKind() == types.Array
}

func (m *moduleInstance) isSliceType(typ any) bool {
	return m.resolvedRuntimeType(typ).ShapeKind() == types.Slice
}

func (m *moduleInstance) arrayType(typ any) (int64, string, bool) {
	length, elem, ok := m.resolvedRuntimeType(typ).ArrayInfo()
	if !ok || length > uint64(1<<strconv.IntSize-1) {
		return 0, "", false
	}
	return int64(length), elem.String(), true
}

func (m *moduleInstance) sliceResultType(typ any) string {
	if _, elem, ok := m.arrayType(typ); ok {
		return "Slice<" + elem + ">"
	}
	return m.resolvedRuntimeType(typ).String()
}

func (m *moduleInstance) mapKeyValueTypes(typ any) (string, string, bool) {
	key, value, ok := m.resolvedRuntimeType(typ).MapInfo()
	if !ok {
		return "", "", false
	}
	keyType := strings.TrimSpace(key.String())
	valueType := strings.TrimSpace(value.String())
	if keyType == "" || valueType == "" {
		return "", "", false
	}
	return keyType, valueType, true
}

func (m *moduleInstance) isMapType(typ any) bool {
	return m.resolvedRuntimeType(typ).ShapeKind() == types.Map
}

func (m *moduleInstance) normalizedMapKey(object, key vmValue) (vmMapKey, error) {
	var plan *preparedMapLayout
	if object.layouts != nil {
		if layout, ok := object.layouts.load(object.Type); ok {
			object.layouts.mu.RLock()
			plan = object.layouts.mapLayouts[layout.ID]
			object.layouts.mu.RUnlock()
		}
	}
	return m.mapKeyWithLayout(object.Type, key, plan)
}

func (m *moduleInstance) mapKeyWithLayout(container vmType, key vmValue, plan *preparedMapLayout) (vmMapKey, error) {
	var keyType vmType
	typed := plan != nil
	if plan != nil {
		keyType = plan.keyType
	} else {
		keyType, _, typed = m.resolvedRuntimeType(container).MapInfo()
	}
	if typed && !key.Type.Equal(keyType) {
		normalized, err := m.coerceAssignableRuntimeValue(key, keyType, false)
		if err != nil {
			return vmMapKey{}, fmt.Errorf("map key: %w", err)
		}
		key = normalized
	}
	if plan != nil && plan.keyIdentity != "" {
		switch plan.keyLayout.Primitive {
		case types.PrimitiveBool:
			value, ok := key.boolValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyBool, TypeIdentity: plan.keyIdentity, Bool: value}, nil
			}
		case types.PrimitiveInt, types.PrimitiveInt8, types.PrimitiveInt16, types.PrimitiveInt32, types.PrimitiveInt64:
			value, ok := key.signedValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyInt, TypeIdentity: plan.keyIdentity, Int64: value}, nil
			}
		case types.PrimitiveUint, types.PrimitiveUint8, types.PrimitiveUint16, types.PrimitiveUint32, types.PrimitiveUint64, types.PrimitiveUintptr:
			value, ok := key.unsignedValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyUint, TypeIdentity: plan.keyIdentity, Uint64: value}, nil
			}
		case types.PrimitiveString:
			if value, ok := key.payload().(string); ok {
				return vmMapKey{Kind: vmMapKeyString, TypeIdentity: plan.keyIdentity, Text: value}, nil
			}
		}
	}
	return m.mapKey(key)
}
