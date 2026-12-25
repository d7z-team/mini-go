package runtime

import (
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
)

func setIndexValueWithBatch(module *moduleInstance, object, index, value vmValue, batch *managedAllocationBatch) (vmValue, error) {
	return storeIndex(module, object, index, value, true, batch)
}

func storeIndex(module *moduleInstance, object, index, value vmValue, clone bool, batch *managedAllocationBatch) (vmValue, error) {
	if object.Type.ShapeKind() == types.Map {
		var storage vmMap
		if object.ref.valid() {
			var err error
			storage, err = resolveManagedMap(object)
			if err != nil {
				return vmValue{}, err
			}
		} else if view, _ := object.Data.(*vmMap); view != nil {
			storage = *view
		} else {
			return vmValue{}, newGuestPanic(errors.New("assignment to entry in nil map"))
		}
		if err := storage.storeTypedEntry(module, index, value, batch); err != nil {
			return vmValue{}, err
		}
		return object, nil
	}
	if _, ok := object.Type.PointerElem(); ok {
		target, err := derefPointer(object)
		if err != nil {
			return vmValue{}, err
		}
		updated, err := storeIndex(module, target, index, value, clone, batch)
		if err != nil {
			return vmValue{}, err
		}
		return object, commitPointerMutation(object, updated)
	}

	payload := object.payload()
	var sequence *vmSlice
	var kind string
	switch data := payload.(type) {
	case *vmSlice:
		sequence, kind = data, "slice"
	case *vmArray:
		sequence, kind = &data.vmSlice, "array"
	default:
		return vmValue{}, fmt.Errorf("cannot set index on %s", object.Type)
	}
	i, err := asInt64(index)
	if err != nil {
		return vmValue{}, err
	}
	if sequence == nil || i < 0 || i >= int64(sequence.Len) {
		return vmValue{}, newGuestPanic(fmt.Errorf("%s index out of range: %d", kind, i))
	}
	normalized, err := module.coerceAssignableValue(value, module.sequenceElementType(object.Type))
	if err != nil {
		return vmValue{}, fmt.Errorf("%s element: %w", kind, err)
	}
	if sequence.managedHeap == nil && sequence.inlineRaw == nil {
		if clone {
			normalized = module.cloneValueForStore(normalized)
			normalized = module.assignPreparedValue(sequence.valueAt(int(i)), normalized)
		}
		normalized = module.adoptValue(normalized)
	}
	if err := sequence.setValueAt(int(i), normalized); err != nil {
		return vmValue{}, err
	}
	object.setPayload(payload)
	return object, nil
}

func loadFieldValue(module *moduleInstance, object vmValue, field string) (vmValue, error) {
	if _, ok := object.Type.PointerElem(); ok {
		value, err := derefPointer(object)
		if err != nil {
			return vmValue{}, err
		}
		return loadFieldValue(module, value, field)
	}
	payload := object.payload()
	if !isStructValue(payload) {
		return vmValue{}, fmt.Errorf("cannot read member %q from %s", field, object.Type)
	}
	storage := payload.(*vmStruct)
	fieldInfo, schemaKnown := module.structFieldInfo(object.Type, storage, field)
	value, ok := structValueField(payload, field)
	if !ok {
		if schemaKnown {
			index, _, _ := storage.schema.field(field)
			return storage.initializeField(index, module.zeroValue(fieldInfo.RuntimeType)), nil
		}
		return vmValue{}, fmt.Errorf("missing field %q in %s", field, object.Type)
	}
	if schemaKnown && !value.Type.Equal(fieldInfo.RuntimeType) {
		converted, err := module.convertValue(value, fieldInfo.RuntimeType)
		if err != nil {
			return vmValue{}, err
		}
		value = converted
	}
	return value, nil
}

func storeFieldValue(module *moduleInstance, object vmValue, field string, value vmValue) (vmValue, error) {
	return storeFieldValueMode(module, object, field, value, true)
}

func storeFieldValueMode(module *moduleInstance, object vmValue, field string, value vmValue, clone bool) (vmValue, error) {
	if _, ok := object.Type.PointerElem(); ok {
		target, err := derefPointer(object)
		if err != nil {
			return vmValue{}, err
		}
		updated, err := storeFieldValueMode(module, target, field, value, clone)
		if err != nil {
			return vmValue{}, err
		}
		return object, commitPointerMutation(object, updated)
	}
	payload := object.payload()
	if !isStructValue(payload) {
		return vmValue{}, fmt.Errorf("cannot set member %q on %s", field, object.Type)
	}
	storage := payload.(*vmStruct)
	fieldInfo, schemaKnown := module.structFieldInfo(object.Type, storage, field)
	if _, exists := structValueField(payload, field); !exists && !schemaKnown {
		return vmValue{}, fmt.Errorf("missing field %q", field)
	}
	stored := value
	if schemaKnown {
		normalized, err := module.coerceAssignableRuntimeValue(value, fieldInfo.RuntimeType, fieldInfo.Variadic)
		if err != nil {
			return vmValue{}, fmt.Errorf("field %q: %w", field, err)
		}
		stored = normalized
	}
	if clone && storage.managedHeap == nil && storage.inlineRaw == nil {
		stored = module.cloneValueForStore(stored)
		if current, ok := structValueField(payload, field); ok {
			stored = module.assignPreparedValue(current, stored)
		}
	}
	if storage.managedHeap == nil && storage.inlineRaw == nil {
		stored = module.adoptValue(stored)
	}
	updated, _ := updatedStructValue(payload, field, stored)
	object.setPayload(updated)
	return object, nil
}
