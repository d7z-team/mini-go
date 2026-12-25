package runtime

import (
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
)

// waitableResource is the runtime's concrete implementation of the language-neutral
// waitable resource protocol. Source-level resource/select semantics are
// lowered by the compiler; this object only stores resource state and waiters.
type waitableResource struct {
	selectHead, selectTail *channelSelectCase
	Type                   vmType
	ElemType               vmType
	Capacity               int
	Buffer                 []vmValue
	bufferHead             int
	Closed                 bool
	managed                *managedWaitableStorage
	mutex                  *mutexResource
}

func makeWaitableValue(module *moduleInstance, typ any, capacity vmValue) (vmValue, error) {
	return makeWaitableValueWithBatch(module, typ, capacity, nil)
}

func makeWaitableValueWithBatch(module *moduleInstance, typ any, capacity vmValue, batch *managedAllocationBatch) (vmValue, error) {
	runtimeType := module.resolvedRuntimeType(typ)
	elemType := module.resolvedRuntimeType("Any")
	if info, ok := runtimeType.WaitableInfo(); ok {
		elemType = info.Elem
	}
	n, err := asInt64(capacity)
	if err != nil {
		return vmValue{}, err
	}
	if n < 0 {
		return vmValue{}, newGuestPanic(fmt.Errorf("waitable capacity must be non-negative, got %d", n))
	}
	_, capacityInt, err := module.vm.checkCollectionSize(0, n)
	if err != nil {
		return vmValue{}, err
	}
	return module.newManagedWaitableWithBatch(runtimeType, elemType, capacityInt, batch)
}

func waitableTrySendValue(module *moduleInstance, waitableValue, value vmValue, batches ...*managedAllocationBatch) (bool, error) {
	resource, err := waitableValueData(module, waitableValue)
	if err != nil {
		return false, err
	}
	normalized, err := module.prepareWaitableSend(waitableValue.Type, resource, value)
	if err != nil || resource == nil {
		return false, err
	}
	return resource.trySend(nil, normalized, batches...)
}

func (resource *waitableResource) trySend(owner *channelSelection, value vmValue, batches ...*managedAllocationBatch) (bool, error) {
	if resource.Closed {
		return false, newGuestPanic(errors.New("send on closed waitable"))
	}
	if peer := resource.selectionPeer(true, owner); peer != nil {
		peer.selection.complete(peer.index, value, true)
		return true, nil
	}
	if resource.bufferLen() >= resource.Capacity {
		return false, nil
	}
	if err := resource.appendBuffer(value, batches...); err != nil {
		return false, err
	}
	return true, nil
}

func waitableTryRecvValue(module *moduleInstance, waitableValue vmValue, batches ...*managedAllocationBatch) (vmValue, bool, bool, error) {
	resource, err := waitableValueData(module, waitableValue)
	if err != nil {
		return vmValue{}, false, false, err
	}
	if !module.waitableCanRecv(waitableValue.Type) {
		return vmValue{}, false, false, fmt.Errorf("cannot receive from send-only waitable %s", waitableValue.Type)
	}
	value, received, err := resource.tryReceive(nil, batches...)
	if err != nil {
		return vmValue{}, false, false, err
	}
	if !received {
		value = module.zeroValue(module.waitableElementType(waitableValue.Type, resource))
	}
	return value, received, resource != nil && resource.Closed, nil
}

func waitableCloseValue(module *moduleInstance, waitableValue vmValue) error {
	resource, err := waitableValueData(module, waitableValue)
	if err != nil {
		return err
	}
	if !module.waitableCanSend(waitableValue.Type) {
		return fmt.Errorf("cannot close receive-only waitable %s", waitableValue.Type)
	}
	if resource == nil {
		return newGuestPanic(errors.New("close of nil waitable"))
	}
	if resource.Closed {
		return newGuestPanic(errors.New("close of closed waitable"))
	}
	if resource.managed != nil {
		if err := resource.managed.setClosed(true); err != nil {
			return err
		}
	}
	resource.Closed = true
	resource.notifySelections()
	return nil
}

func waitableCapValue(resource *waitableResource) vmValue {
	if resource == nil {
		return newVMValue("Int", int64(0))
	}
	return newVMValue("Int", int64(resource.Capacity))
}

func (resource *waitableResource) bufferLen() int {
	if resource == nil {
		return 0
	}
	if resource.managed != nil {
		return resource.managed.length()
	}
	return len(resource.Buffer) - resource.bufferHead
}

func (resource *waitableResource) appendBuffer(value vmValue, batches ...*managedAllocationBatch) error {
	if resource.managed != nil {
		if err := resource.managed.append(value, batches...); err != nil {
			return err
		}
		resource.notifySelections()
		return nil
	}
	if resource.bufferHead > 0 && len(resource.Buffer) == cap(resource.Buffer) {
		active := copy(resource.Buffer, resource.Buffer[resource.bufferHead:])
		clear(resource.Buffer[active:])
		resource.Buffer = resource.Buffer[:active]
		resource.bufferHead = 0
	}
	resource.Buffer = append(resource.Buffer, value)
	resource.notifySelections()
	return nil
}

func (resource *waitableResource) tryReceive(owner *channelSelection, batches ...*managedAllocationBatch) (vmValue, bool, error) {
	if resource == nil {
		return vmValue{}, false, nil
	}
	var sender *channelSelectCase
	if !resource.Closed {
		sender = resource.selectionPeer(false, owner)
	}
	// A waiting sender on a full ring owns the vacated slot. Publish both
	// sides together so a later send or close cannot overtake it.
	var value vmValue
	switch {
	case resource.bufferLen() == 0:
		if sender == nil {
			return vmValue{}, false, nil
		}
		value = sender.value
	case resource.managed != nil:
		var replacement *vmValue
		if sender != nil {
			replacement = &sender.value
		}
		var err error
		value, err = resource.managed.pop(replacement, batches...)
		if err != nil {
			return vmValue{}, false, err
		}
	default:
		queued := resource.Buffer[resource.bufferHead:]
		value = queued[0]
		if sender != nil {
			copy(queued, queued[1:])
			queued[len(queued)-1] = sender.value
		} else {
			queued[0] = vmValue{}
			resource.bufferHead++
			if resource.bufferHead == len(resource.Buffer) {
				resource.Buffer = resource.Buffer[:0]
				resource.bufferHead = 0
			}
		}
	}
	if sender != nil {
		sender.selection.complete(sender.index, vmValue{}, false)
	} else {
		resource.notifySelections()
	}
	return value, true, nil
}

func waitableValueData(module *moduleInstance, value vmValue) (*waitableResource, error) {
	payload := value.payload()
	resource, ok := payload.(*waitableResource)
	if ok {
		return resource, nil
	}
	if payload != nil {
		return nil, fmt.Errorf("invalid waitable resource backing for %s", value.Type)
	}
	if !module.isWaitableTypeName(value.Type) {
		return nil, fmt.Errorf("expected waitable resource, got %s", value.Type)
	}
	return nil, nil
}

func (m *moduleInstance) prepareWaitableSend(typ vmType, resource *waitableResource, value vmValue) (vmValue, error) {
	if !m.waitableCanSend(typ) {
		return vmValue{}, fmt.Errorf("cannot send on receive-only waitable %s", typ)
	}
	normalized, err := m.coerceAssignableValue(value, m.waitableElementType(typ, resource))
	if err != nil {
		return vmValue{}, fmt.Errorf("waitable send value: %w", err)
	}
	if resource == nil {
		return vmValue{}, nil
	}
	return m.cloneValueForStore(normalized), nil
}

func (m *moduleInstance) waitableElementType(typ vmType, resource *waitableResource) vmType {
	if resource != nil && resource.ElemType.Valid() {
		return resource.ElemType
	}
	if info, ok := m.resolvedRuntimeType(typ).WaitableInfo(); ok {
		return info.Elem
	}
	return m.resolvedRuntimeType("Any")
}

func (m *moduleInstance) waitableCanSend(typ any) bool {
	info, ok := m.resolvedRuntimeType(typ).WaitableInfo()
	return !ok || info.Direction != types.ChannelReceive
}

func (m *moduleInstance) waitableCanRecv(typ any) bool {
	info, ok := m.resolvedRuntimeType(typ).WaitableInfo()
	return !ok || info.Direction != types.ChannelSend
}

func (m *moduleInstance) isWaitableTypeName(typ any) bool {
	_, ok := m.resolvedRuntimeType(typ).WaitableInfo()
	return ok
}

func (resource *waitableResource) notifySelections() {
	for selected := resource.selectHead; selected != nil; selected = selected.next {
		if selection := selected.selection; selection.owner != nil {
			selection.owner.notify(selection.ticket)
		}
	}
}
