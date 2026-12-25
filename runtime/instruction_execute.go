package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

var errInstructionUnavailable = errors.New("instruction unavailable")

func (vm *vm) executeExtension(f *frame, inst *preparedInstruction) error {
	plan := inst.extension
	handler := f.revision.handlers[plan.id]
	if handler == nil {
		return fmt.Errorf("%w: %s", errInstructionUnavailable, plan.key)
	}
	// The frame owns this workspace, including while cached. Only dynamic
	// aggregate payloads belong to the individual invocation.
	call := f.instructionScratch
	if call == nil {
		if err := f.growResident(uint64(unsafe.Sizeof(instructionCall{}))); err != nil {
			return err
		}
		call = new(instructionCall)
		f.instructionScratch = call
	}
	n, m := len(plan.inputs), len(inst.operands.Outputs)
	if n > cap(call.inputs) {
		bytes := uint64(n-cap(call.inputs)) * uint64(unsafe.Sizeof(instructionOperand{})+unsafe.Sizeof(uint32(0)))
		if err := f.growResident(bytes); err != nil {
			return err
		}
		call.inputs = make([]instructionOperand, n)
		call.stripes = make([]uint32, 0, n)
	}
	if m > cap(call.results) {
		if err := f.growResident(uint64(m-cap(call.results)) * uint64(unsafe.Sizeof(instructionResult{}))); err != nil {
			return err
		}
		call.results = make([]instructionResult, m)
	}
	call.inputs = call.inputs[:n]
	call.results = call.results[:m]
	var resident uint64
	defer func() {
		for i := range call.results {
			if r := call.results[i].reservation; r != nil && !r.done {
				r.abort()
			}
		}
		clear(call.inputs)
		clear(call.results)
		if resident != 0 {
			vm.releaseResidentStorage(resident)
		}
	}()
	// Scalar lanes, including complex128, fit inside the charged operand or
	// result record. Larger aggregates need separate storage.
	scratch := func(inline []byte, n uint64) ([]byte, error) {
		if n <= uint64(len(inline)) {
			return inline[:n:n], nil
		}
		if err := vm.reserveResidentStorage(n); err != nil {
			return nil, err
		}
		resident += n
		return make([]byte, n), nil
	}
	var err error
	stripes := call.stripes[:0]
	for i, op := range inst.operands.Inputs {
		in := &call.inputs[i]
		lane := &plan.inputs[i]
		in.lane = lane
		_, raw, ok := f.operandStorage(op)
		if !ok {
			raw, err = scratch(in.inline[:], uint64(lane.layout.Stride))
			if err != nil {
				return err
			}
			if bits, ok := f.scalarOperand(op, lane.layout.Primitive); ok {
				writeRegisterBytes(raw, lane.layout.Primitive, bits)
			} else {
				v, readErr := f.readOperand(op)
				if readErr != nil {
					return readErr
				}
				if v.heap != nil && v.heap != vm.heap {
					return errManagedReference
				}
				if err = f.writeInlineBytes(raw, lane.layout, v); err != nil {
					return err
				}
			}
		}
		if len(raw) != int(lane.layout.Stride) {
			return errors.New("inconsistent register layout")
		}
		raw = raw[:len(raw):len(raw)]
		in.raw, in.data = raw, raw
		in.length, in.capacity = lane.length, lane.length
		pointer := lane.layout.Shape == types.Pointer
		if !pointer && lane.layout.Shape != types.Slice && lane.layout.Primitive != types.PrimitiveString {
			continue
		}
		in.ref = guestRef{slot: binary.LittleEndian.Uint32(raw), generation: binary.LittleEndian.Uint32(raw[4:])}
		in.offset = binary.LittleEndian.Uint64(raw[8:])
		in.data = nil
		if pointer {
			if in.ref.valid() {
				// Storage owns a different type table from the image. Compare
				// the registered target ID, which also verifies nominal identity.
				target, err := vm.valueLayouts.layoutFor(lane.item)
				if err != nil {
					return err
				}
				if target.ID != binary.LittleEndian.Uint32(raw[16:]) {
					return errors.New("invalid pointer target type")
				}
			} else {
				in.length, in.capacity = 0, 0
			}
		} else {
			length := binary.LittleEndian.Uint64(raw[16:])
			capacity := length
			if lane.layout.Shape == types.Slice {
				capacity = binary.LittleEndian.Uint64(raw[24:])
			}
			if length > capacity || capacity > uint64(^uint(0)>>1) {
				return errManagedReference
			}
			in.length, in.capacity = int(length), int(capacity)
		}
		if !in.ref.valid() {
			if in.capacity != 0 || in.offset != 0 {
				return errManagedReference
			}
			continue
		}
		stripes = append(stripes, in.ref.slot%managedStripeCount)
	}

	// Reserve every output before taking a stripe. From the first handler write
	// to publication there are no fallible VM allocations or collection retries.
	for i, index := range inst.operands.Outputs {
		r := &call.results[i]
		r.typ, r.layout = f.tempTypes[index], &f.tempLayouts[index]
		if f.tempHeap[index] {
			layout, e := vm.valueLayouts.layoutFor(r.typ)
			if e != nil {
				return e
			}
			id, e := vm.heap.registerLayout(managedLayout{stride: layout.Stride, typeID: layout.ID, references: layout.References, dynamics: layout.Dynamics, types: layout.TypeOffsets})
			if e != nil {
				return e
			}
			r.reservation, err = vm.heap.reserveWithBatch(f.allocationBatch, id, 1, ir.StorageRecordHeaderBytes+layout.Logical)
			vm.heap.releaseLayout(id)
			if err != nil {
				return err
			}
			r.raw = r.reservation.bytes()
		} else {
			r.raw, err = scratch(r.inline[:], uint64(r.layout.Stride))
			if err != nil {
				return err
			}
		}
	}
	if batch := f.allocationBatch; batch != nil && batch.failure != nil {
		err, batch.failure = batch.failure, nil
		return err
	}
	if err := call.invoke(vm.heap, stripes, handler); err != nil {
		return err
	}
	for i, index := range inst.operands.Outputs {
		r := &call.results[i]
		if r.reservation != nil {
			ref := r.reservation.commit()
			f.setRawSlotValue(int(index), vmValue{Type: r.typ, ref: ref, heap: vm.heap, module: f.module, owner: vm, layouts: vm.valueLayouts})
		} else if _, dst, ok := f.outputStorage(index); ok {
			copy(dst, r.raw)
			f.commitStorageOutput(index)
		} else if !f.writeScalar(index, readRegisterBytes(r.raw, r.layout.Primitive), r.layout.Primitive) {
			panic("missing output lane")
		}
		f.tempInitialized[index] = true
	}
	f.slotInput, f.slotOutput = 0, len(call.results)
	return nil
}

// invoke borrows managed storage while holding its stripes in ascending order.
func (call *instructionCall) invoke(heap *managedHeap, locks []uint32, handler func(OpFrame)) (err error) {
	slices.Sort(locks)
	locks = slices.Compact(locks)
	for _, s := range locks {
		heap.stripes[s].Lock()
	}
	entered := false
	defer func() {
		call.generation++
		for i := range call.inputs {
			in := &call.inputs[i]
			layout := &in.lane.element
			if entered && in.entry != nil && (len(layout.References) != 0 || len(layout.Dynamics) != 0 || len(layout.TypeOffsets) != 0) {
				heap.dirtyRegion(in.entry, uint32(in.offset), uint32(cap(in.data)))
			}
		}
		for _, s := range slices.Backward(locks) {
			heap.stripes[s].Unlock()
		}
		// Formatting a panic can call host code through Error or String.
		if entered {
			if p := recover(); p != nil {
				err = fmt.Errorf("native instruction failed: %v", p)
			}
		}
	}()
	for i := range call.inputs {
		in := &call.inputs[i]
		if !in.ref.valid() {
			continue
		}
		entry, e := heap.resolveObject(in.ref)
		if e != nil {
			return e
		}
		stride := uint64(in.lane.element.Stride)
		if in.offset > uint64(entry.size) || stride != 0 && uint64(in.capacity) > (uint64(entry.size)-in.offset)/stride {
			return errManagedReference
		}
		lo := uint64(entry.offset) + in.offset
		hi, end := lo+uint64(in.length)*stride, lo+uint64(in.capacity)*stride
		in.entry = entry
		in.data = heap.pageDirectory.Load().pages[entry.page].data[lo:hi:end]
	}
	entered = true
	handler(OpFrame{call: call, generation: call.generation})
	for i := range call.results {
		if !call.results[i].ready {
			return fmt.Errorf("native instruction failed: missing result %d", i)
		}
	}
	return nil
}
