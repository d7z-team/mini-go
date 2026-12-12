package runtime

import (
	"errors"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type deferGroup struct {
	key  vmValue
	head *deferGroupCall
}

type deferGroupCall struct {
	call deferredCall
	next *deferGroupCall
}

// Account for the group and its map entry separately from deferred functions.
const (
	deferGroupResident     = uint64(unsafe.Sizeof(deferGroup{})) + 48
	deferGroupCallResident = uint64(unsafe.Sizeof(deferGroupCall{}))
)

func (vm *vm) reserveDeferStorage(bytes uint64) error {
	vm.heap.mu.Lock()
	defer vm.heap.mu.Unlock()
	if vm.heap.closed || !vm.heap.admitResident(bytes) {
		return errManagedResident
	}
	return nil
}

func (vm *vm) releaseDeferStorage(bytes uint64) {
	vm.heap.mu.Lock()
	defer vm.heap.mu.Unlock()
	if !vm.heap.closed {
		vm.heap.counters.residentPageBytes -= bytes
	}
}

func (f *frame) appendDefer(call deferredCall) error {
	if len(f.defers) == cap(f.defers) {
		growth := max(1, cap(f.defers))
		if err := f.growResident(uint64(growth) * uint64(unsafe.Sizeof(deferredCall{}))); err != nil {
			return err
		}
		defers := make([]deferredCall, len(f.defers), cap(f.defers)+growth)
		copy(defers, f.defers)
		f.defers = defers
	}
	f.defers = append(f.defers, call)
	return nil
}

func (vm *vm) registerDefer(f *frame, key, fn vmValue, op preparedOpcode) error {
	var call deferredCall
	if op != preparedDeferGroup {
		_, ref, err := vm.resolveFunctionValue(f.module, fn)
		if err != nil {
			return err
		}
		call.caller, call.ref = f.module, ref
	}
	if op != preparedDeferPush && (key.Type.ShapeKind() != types.Pointer ||
		key.heap != vm.heap || !key.ref.valid() || key.offset != 0) {
		return errors.New("invalid defer group key")
	}
	batch := f.allocationBatch
	if op != preparedDeferPush {
		// A synchronized task may unwind the group before this worker's
		// allocation batch is published.
		batch = nil
	}
	reservation, err := vm.reserveControlBytes(ir.StorageControlRecordBytes, batch)
	if err != nil {
		return err
	}
	defer reservation.abort()
	call.admittedBytes = ir.StorageControlRecordBytes
	if op == preparedDeferPush {
		if err := f.appendDefer(call); err != nil {
			return err
		}
		reservation.commit()
		return nil
	}
	vm.deferGroupsMu.Lock()
	defer vm.deferGroupsMu.Unlock()
	group := vm.deferGroups[key.ref]
	if op == preparedDeferPushTo {
		if group == nil {
			return errors.New("defer group is no longer active")
		}
		if err := vm.reserveDeferStorage(deferGroupCallResident); err != nil {
			return err
		}
		group.head = &deferGroupCall{call: call, next: group.head}
		reservation.commit()
		return nil
	}
	if group != nil {
		return errors.New("duplicate defer group key")
	}
	if err := vm.reserveDeferStorage(deferGroupResident); err != nil {
		return err
	}
	group = &deferGroup{key: key}
	call.group = group
	if err := f.appendDefer(call); err != nil {
		vm.releaseDeferStorage(deferGroupResident)
		return err
	}
	if vm.deferGroups == nil {
		vm.deferGroups = make(map[guestRef]*deferGroup)
	}
	vm.deferGroups[key.ref] = group
	reservation.commit()
	return nil
}

// Once detached, only the frame's owner can access the group list.
func (vm *vm) sealDeferGroup(group *deferGroup) {
	vm.deferGroupsMu.Lock()
	defer vm.deferGroupsMu.Unlock()
	if vm.deferGroups[group.key.ref] == group {
		delete(vm.deferGroups, group.key.ref)
		if len(vm.deferGroups) == 0 {
			vm.deferGroups = nil
		}
	}
}

func (vm *vm) clearDeferredCall(call deferredCall) {
	vm.releaseAllocationBytes(call.admittedBytes)
	if group := call.group; group != nil {
		vm.sealDeferGroup(group)
		for node := group.head; node != nil; node = node.next {
			vm.releaseAllocationBytes(node.call.admittedBytes)
			vm.releaseDeferStorage(deferGroupCallResident)
		}
		vm.releaseDeferStorage(deferGroupResident)
	}
}
