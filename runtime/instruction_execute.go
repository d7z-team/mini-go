package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

var errInstructionConstraint = errors.New("instruction constraint violated")

func (vm *vm) executeExtension(f *frame, inst *preparedInstruction) error {
	plan := inst.extension
	handler := f.revision.handlers[plan.id]
	if handler == nil {
		return fmt.Errorf("%s unavailable", plan.key)
	}
	resident := plan.resident
	if err := vm.reserveResidentStorage(resident); err != nil {
		return err
	}
	call := instructionCall{inputs: make([]instructionOperand, len(plan.inputs)), results: make([]instructionResult, len(inst.operands.Outputs))}
	defer func() {
		for i := range call.results {
			if r := call.results[i].reservation; r != nil && !r.done {
				r.abort()
			}
		}
		vm.releaseResidentStorage(resident)
	}()
	// Scalar lanes, including complex128, fit inside the charged operand or
	// result record. Larger aggregates and snapshots need separate storage.
	scratch := func(inline []byte, n uint64) ([]byte, error) {
		if n <= uint64(len(inline)) {
			return inline[:n:n], nil
		}
		if n > 1<<22 {
			return nil, errManagedResident
		}
		if err := vm.reserveResidentStorage(n); err != nil {
			return nil, err
		}
		resident += n
		return make([]byte, n), nil
	}
	var err error
	var stripes [64]uint32
	nlocks := 0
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
		in.header, in.raw, in.count = raw, raw, 1
		switch lane.layout.Shape {
		case types.Array:
			length, _, _ := lane.typ.ArrayInfo()
			in.count = int(length)
		case types.Map, types.Function, types.Waitable:
			in.nilValue = binary.LittleEndian.Uint64(raw) == 0
		case types.Any, types.Interface:
			in.nilValue = binary.LittleEndian.Uint32(raw[4:]) == 0
		}
		pointer := lane.layout.Shape == types.Pointer
		if !pointer && lane.layout.Shape != types.Slice && lane.layout.Primitive != types.PrimitiveString {
			continue
		}
		in.ref = guestRef{slot: binary.LittleEndian.Uint32(raw), generation: binary.LittleEndian.Uint32(raw[4:])}
		in.offset = binary.LittleEndian.Uint64(raw[8:])
		in.raw = nil
		if pointer {
			if in.ref.valid() {
				target, ok := vm.valueLayouts.typeByID(binary.LittleEndian.Uint32(raw[16:]))
				if !ok || !target.Equal(lane.item) {
					return errors.New("invalid pointer target type")
				}
			} else {
				in.count = 0
			}
		} else {
			length := binary.LittleEndian.Uint64(raw[16:])
			if length > uint64(lane.spec.Limit) {
				return fmt.Errorf("%w: input %d length %d exceeds limit %d", errInstructionConstraint, i, length, lane.spec.Limit)
			}
			if lane.layout.Shape == types.Slice && length > binary.LittleEndian.Uint64(raw[24:]) {
				return errors.New("invalid slice length")
			}
			in.count = int(length)
		}
		in.nilValue = !in.ref.valid() && lane.layout.Primitive != types.PrimitiveString
		if !in.ref.valid() {
			if in.count != 0 || in.offset != 0 {
				return errManagedReference
			}
			continue
		}
		size := uint64(in.count) * uint64(lane.element.Stride)
		if size > 1<<32-1 || in.offset > 1<<32-1-size {
			return errManagedReference
		}
		stripes[nlocks] = in.ref.slot % managedStripeCount
		nlocks++
		for j := 0; j < i; j++ {
			other := &call.inputs[j]
			if in.ref != other.ref || size == 0 || other.count == 0 {
				continue
			}
			otherSize := uint64(other.count) * uint64(other.lane.element.Stride)
			if in.offset >= other.offset+otherSize || other.offset >= in.offset+size {
				continue
			}
			left, right := lane.writable, other.lane.writable
			if !left && !right {
				continue
			}
			if !plan.snapshot || left && right {
				return fmt.Errorf("%w: overlapping inputs %d and %d", errInstructionConstraint, j, i)
			}
			src, width := in, size
			if left {
				src, width = other, otherSize
			}
			src.snapshot, err = scratch(nil, width)
			if err != nil {
				return err
			}
		}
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
	if err := call.invoke(vm.heap, stripes[:nlocks], handler); err != nil {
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
	defer func() {
		entered := call.live
		call.live = false
		for i := range call.inputs {
			in := &call.inputs[i]
			if entered && in.entry != nil && in.lane.writable {
				heap.dirtyRegion(in.entry, uint32(in.offset), uint32(len(in.raw)))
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
		size := uint64(in.count) * uint64(in.lane.element.Stride)
		if in.offset+size > uint64(entry.size) {
			return errManagedReference
		}
		lo := uint64(entry.offset) + in.offset
		hi := lo + size
		in.entry = entry
		in.raw = heap.pageDirectory.Load().pages[entry.page].data[lo:hi:hi]
		if in.snapshot != nil {
			copy(in.snapshot, in.raw)
			in.raw = in.snapshot
		}
	}
	call.live = true
	handler(OpFrame{call: call})
	for i := range call.results {
		if !call.results[i].ready {
			return fmt.Errorf("native instruction failed: missing result %d", i)
		}
	}
	return nil
}
