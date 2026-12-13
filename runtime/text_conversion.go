package runtime

import (
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) isByteSliceType(typ any) bool {
	elem, ok := m.resolvedRuntimeType(typ).SliceElem()
	return ok && m.resolvedRuntimeType(elem).Primitive(types.PrimitiveUint8)
}

// textSliceElement preserves the declared element type of []byte and []rune views.
func (m *moduleInstance) textSliceElement(typ vmType) vmType {
	elem, ok := m.resolvedRuntimeType(typ).SliceElem()
	if ok {
		elem = m.resolvedRuntimeType(elem)
		if elem.Primitive(types.PrimitiveUint8) || elem.Primitive(types.PrimitiveInt32) {
			return elem
		}
	}
	return vmType{}
}

func stringToSlice(value vmValue, target, elem vmType) (vmValue, error) {
	text, ok := value.payload().(string)
	if !ok {
		return vmValue{}, errors.New("invalid String value")
	}
	if elem.Primitive(types.PrimitiveUint8) {
		return newByteSliceValue(target, text), nil
	}
	out := make([]vmValue, 0, len(text))
	for _, r := range text {
		out = append(out, newVMValue(elem, int64(r)))
	}
	return newOwnedSliceValue(target, out), nil
}

func sliceToString(value vmValue, target, elem vmType) (vmValue, error) {
	bytes := elem.Primitive(types.PrimitiveUint8)
	if slice, ok := value.payload().(*vmSlice); bytes && ok && slice.byteBacked() {
		return newVMValue(target, string(slice.bytes())), nil
	}
	items, ok := sliceValues(value)
	if !ok {
		return vmValue{}, fmt.Errorf("invalid %s value", value.Type)
	}
	if bytes {
		out := make([]byte, len(items))
		for i, item := range items {
			n, err := numericAsUint64(item)
			if err != nil {
				return vmValue{}, fmt.Errorf("byte slice element %d: %w", i, err)
			}
			out[i] = byte(n)
		}
		return newVMValue(target, string(out)), nil
	}
	out := make([]rune, len(items))
	for i, item := range items {
		n, err := numericAsInt64(item)
		if err != nil {
			return vmValue{}, fmt.Errorf("rune slice element %d: %w", i, err)
		}
		out[i] = rune(n)
	}
	return newVMValue(target, string(out)), nil
}
