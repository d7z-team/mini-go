package runtime

import (
	"fmt"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// A selection owns all of its registrations. A transaction either commits a
// single winner (including both peers of a rendezvous), or publishes all cases.
type channelSelection struct {
	vm            *vm
	batch         *managedAllocationBatch
	cases         []channelSelectCase
	index         int
	done          bool
	value         vmValue
	ok            bool
	err           error
	owner         *taskOwnership
	ticket        *taskWaitTicket
	admittedBytes int64
}

type channelSelectCase struct {
	channel        vmValue
	resource       *waitableResource
	send           bool
	value          vmValue
	zero           vmValue
	selection      *channelSelection
	index          int
	previous, next *channelSelectCase
	registered     bool
}

func channelSelectionBytes(count int) int64 {
	return ir.StorageControlRecordBytes + int64(count)*(ir.StorageControlRecordBytes+3*ir.StorageDynamicBytes)
}

func (vm *vm) prepareChannelSelection(task *executionTask, module *moduleInstance, cases []channelSelectCase) (*channelSelection, error) {
	selection := &channelSelection{vm: vm, cases: cases, index: -1}
	if task != nil {
		task.preparingSelection = selection
		selection.batch = task.allocationBatch
	}
	logicalBytes := channelSelectionBytes(len(cases))
	if err := vm.chargeAllocationBytes(logicalBytes, selection.batch); err != nil {
		return nil, err
	}
	selection.admittedBytes = logicalBytes
	for index := range selection.cases {
		selected := &selection.cases[index]
		selected.selection, selected.index = selection, index
		resource, err := waitableValueData(module, selected.channel)
		if err != nil {
			selection.release()
			return nil, err
		}
		selected.resource = resource
		if selected.send {
			selected.value, err = module.prepareWaitableSend(selected.channel.Type, resource, selected.value)
			if err != nil {
				selection.release()
				return nil, err
			}
		} else {
			if !module.waitableCanRecv(selected.channel.Type) {
				selection.release()
				return nil, fmt.Errorf("cannot receive from send-only waitable %s", selected.channel.Type)
			}
			selected.zero = module.zeroValue(module.waitableElementType(selected.channel.Type, resource))
		}
	}
	return selection, nil
}

func (selection *channelSelection) deliver(frame *frame, payload *ir.SelectPayload, withOK bool) error {
	if selection.err != nil {
		return selection.err
	}
	if payload != nil {
		if err := frame.localCells[frame.function.LocalIndexes[payload.Index]].store(newVMValue("Int", int64(selection.index))); err != nil {
			return err
		}
		if selection.index >= 0 {
			selected := payload.Cases[selection.index]
			if selected.Send == "" {
				if err := frame.localCells[frame.function.LocalIndexes[selected.Value]].store(selection.value); err != nil {
					return err
				}
				return frame.localCells[frame.function.LocalIndexes[selected.OK]].store(newVMValue("Bool", selection.ok))
			}
		}
	} else if len(selection.cases) == 1 && !selection.cases[0].send {
		frame.push(selection.value)
		if withOK {
			frame.push(newVMValue("Bool", selection.ok))
		}
	}
	return nil
}

func (selected *channelSelectCase) ready() bool {
	resource := selected.resource
	if resource == nil {
		return false
	}
	if resource.Closed {
		return true
	}
	length := resource.bufferLen()
	if selected.send && length < resource.Capacity || !selected.send && length != 0 {
		return true
	}
	return resource.selectionPeer(selected.send, selected.selection) != nil
}

func (resource *waitableResource) selectionPeer(send bool, owner *channelSelection) *channelSelectCase {
	for peer := resource.selectHead; peer != nil; peer = peer.next {
		if peer.selection != owner && peer.send != send && !peer.selection.done {
			return peer
		}
	}
	return nil
}

func (selection *channelSelection) tryCommit() bool {
	if selection.done {
		return true
	}
	var readyStorage [8]int
	ready := readyStorage[:0]
	for index := range selection.cases {
		if selection.cases[index].ready() {
			ready = append(ready, index)
		}
	}
	index := selection.vm.chooseReadyIndex(ready)
	if index < 0 {
		return false
	}
	selected := &selection.cases[index]
	resource := selected.resource
	if selected.send {
		_, selection.err = resource.trySend(selection, selected.value, selection.batch)
		selection.complete(index, vmValue{}, false)
		return true
	}
	value, received, err := resource.tryReceive(selection, selection.batch)
	if !received && err == nil {
		value = selected.zero
	}
	selection.err = err
	selection.complete(index, value, received)
	return true
}

func (selection *channelSelection) complete(index int, value vmValue, ok bool) {
	selection.unregister()
	selection.index, selection.value, selection.ok, selection.done = index, value, ok, true
	if selection.owner != nil {
		selection.owner.notify(selection.ticket)
	}
}

func (selection *channelSelection) register() {
	for index := range selection.cases {
		selected := &selection.cases[index]
		resource := selected.resource
		if resource == nil {
			continue
		}
		selected.previous = resource.selectTail
		if resource.selectTail == nil {
			resource.selectHead = selected
		} else {
			resource.selectTail.next = selected
		}
		resource.selectTail = selected
		selected.registered = true
	}
}

func (selection *channelSelection) unregister() {
	for index := range selection.cases {
		selected := &selection.cases[index]
		if !selected.registered {
			continue
		}
		resource := selected.resource
		if selected.previous == nil {
			resource.selectHead = selected.next
		} else {
			selected.previous.next = selected.next
		}
		if selected.next == nil {
			resource.selectTail = selected.previous
		} else {
			selected.next.previous = selected.previous
		}
		selected.previous, selected.next, selected.registered = nil, nil, false
	}
	selection.release()
}

func (selection *channelSelection) release() {
	selection.vm.releaseAllocationBytes(selection.admittedBytes)
	selection.admittedBytes = 0
}
