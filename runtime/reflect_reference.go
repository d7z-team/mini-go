package runtime

import (
	"fmt"
	"hash/maphash"
)

// Hash live storage identities without retaining objects or exposing a host
// address. A function identifies code, independent of captured values.
func (vm *vm) reflectReferenceID(value vmValue) uint64 {
	if isNilRuntimeValue(value) {
		return 0
	}
	var key any
	switch ref := value.payload().(type) {
	case *vmMap:
		if ref.managed != nil {
			key = ref.managed.identity
		} else {
			key = ref
		}
	case *vmSlice:
		if ref.managedRef.valid() {
			key = pointerIdentity{ref.managedOwner, ref.managedRef, ref.managedStartOffset()}
		} else {
			key = ref.elementIdentity(0)
		}
	case functionRef:
		key = [2]string{ref.ModulePath, ref.FunctionID}
	case reflectMethodTarget:
		key = [2]string{ref.Method.ModulePath, ref.Method.FunctionID}
	case reflectUnboundMethodTarget:
		key = [2]string{ref.Method.ModulePath, ref.Method.FunctionID}
	case reflectMakeFuncTarget:
		key = [2]string{ref.handler.ModulePath, ref.handler.FunctionID}
	case *vmPointer, *waitableResource:
		key = referenceComparableIdentity(ref)
	default:
		return 0
	}
	return max(uint64(1), maphash.Comparable(vm.referenceSeed, key))
}

func reflectSameReference(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.same_reference expects 2 arguments, got %d", len(args))
	}
	var values [2]vmValue
	for i := range values {
		fields, err := reflectValuePayload(args[i])
		if err != nil {
			return nil, err
		}
		value, ok, err := reflectCurrentValue(fields)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []vmValue{newVMValue("Bool", false)}, nil
		}
		values[i] = value
	}
	module := reflectRelationModule(ctx)
	if module == nil || !module.sameRuntimeType(values[0].Type, values[1].Type) {
		return []vmValue{newVMValue("Bool", false)}, nil
	}
	equal := false
	switch left := values[0].payload().(type) {
	case *vmPointer:
		right, ok := values[1].payload().(*vmPointer)
		equal = ok && referenceComparableIdentity(left) == referenceComparableIdentity(right)
	case *vmMap:
		right, ok := values[1].payload().(*vmMap)
		equal = ok && left == right
		if ok && left != nil && right != nil && left.managed != nil && right.managed != nil {
			equal = left.managed.heap == right.managed.heap && left.managed.identity == right.managed.identity
		}
	case *vmSlice:
		right, ok := values[1].payload().(*vmSlice)
		equal = ok && sameSliceReference(left, right)
	}
	return []vmValue{newVMValue("Bool", equal)}, nil
}

func (s *vmSlice) managedStartOffset() uint32 {
	return s.managedBase + uint32(s.Start)*s.managedElem.Stride
}

func sameSliceReference(left, right *vmSlice) bool {
	if left == right {
		return true
	}
	if left == nil || right == nil || left.Len != right.Len {
		return false
	}
	if left.managedHeap != nil && right.managedHeap != nil {
		return left.managedHeap == right.managedHeap && left.managedRef == right.managedRef &&
			left.managedStartOffset() == right.managedStartOffset()
	}
	return left.Start == right.Start && left.vmSliceStorage != nil && left.vmSliceStorage == right.vmSliceStorage &&
		left.byteBacked() == right.byteBacked() &&
		left.Start < left.vmSliceStorage.capacity
}
