package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// Construction writes the existing typed representation without a temporary
// tree of vmValues. Each field is either a prepared lane or a matching payload.
type preparedConstruction struct {
	layout  preparedValueLayout
	fields  []managedStructField
	element managedStructField
}

func prepareConstruction(inst *preparedInstruction, layoutFor func(vmType) preparedValueLayout) (*preparedConstruction, error) {
	layout := layoutFor(inst.runtimeType)
	if !layout.Prepared || layout.Shape != types.Struct && layout.Shape != types.Array && layout.Shape != types.Slice {
		return nil, nil
	}
	plan := &preparedConstruction{layout: layout}
	if inst.op == preparedMakeStruct && layout.StructPlan != nil {
		for _, name := range inst.makeStruct.Fields {
			index, _, found := layout.StructPlan.schema.field(name)
			if !found {
				return nil, fmt.Errorf("unknown struct field %q", name)
			}
			plan.fields = append(plan.fields, layout.StructPlan.fields[index])
		}
	} else {
		element, _ := inst.runtimeType.SliceElem()
		if _, item, ok := inst.runtimeType.ArrayInfo(); ok {
			element = item
		}
		plan.element = managedStructField{typ: element, layout: layoutFor(element)}
	}
	return plan, nil
}

func (plan *preparedConstruction) field(index int) managedStructField {
	if plan.layout.Shape == types.Struct {
		return plan.fields[index]
	}
	field := plan.element
	field.offset = uint32(index) * field.layout.Stride
	return field
}

func (f *frame) executeConstruction(inst *preparedInstruction) (bool, error) {
	plan := inst.construction
	target := inst.operands.Outputs[0]
	destinationLayout, destination, inline := f.outputStorage(target)
	if inline && (destinationLayout.Fingerprint != plan.layout.Fingerprint || destinationLayout.Stride != plan.layout.Stride) {
		return false, nil
	}
	for index, input := range inst.operands.Inputs {
		field := plan.field(index)
		if field.layout.Stride <= 8 && (field.layout.NumericKind != types.NumericInvalid || field.layout.Primitive == types.PrimitiveBool) {
			if _, ready := f.scalarOperand(input, field.layout.Primitive); ready {
				continue
			}
		}
		layout, _, ready := f.operandStorage(input)
		if !ready || layout.Fingerprint != field.layout.Fingerprint || layout.Stride != field.layout.Stride {
			return false, nil
		}
	}
	if !inline && plan.layout.Shape == types.Slice {
		return false, nil
	}
	var reservation *managedReservation
	if plan.layout.Shape == types.Slice || !inline {
		typ := inst.runtimeType
		count := uint32(1)
		if plan.layout.Shape == types.Slice {
			typ = plan.element.typ
			count = uint32(len(inst.operands.Inputs))
		}
		layout, err := f.module.vm.valueLayouts.layoutFor(typ)
		if err != nil {
			return true, err
		}
		heap := f.module.vm.heap
		id, err := heap.registerLayout(managedLayout{stride: layout.Stride, typeID: layout.ID, references: layout.References, dynamics: layout.Dynamics, types: layout.TypeOffsets})
		if err != nil {
			return true, err
		}
		defer heap.releaseLayout(id)
		logical, valid := ir.CheckedStorageBytes(ir.StorageRecordHeaderBytes, uint64(count), layout.Logical)
		if !valid {
			return true, errManagedLimit
		}
		reservation, err = heap.reserveWithBatch(f.allocationBatch, id, count, logical)
		if err != nil {
			return true, err
		}
	}
	raw := destination
	if reservation != nil {
		raw = reservation.bytes()
	} else {
		clear(raw)
	}
	for index, input := range inst.operands.Inputs {
		field := plan.field(index)
		out := raw[field.offset : field.offset+field.layout.Stride]
		if field.layout.Stride <= 8 && (field.layout.NumericKind != types.NumericInvalid || field.layout.Primitive == types.PrimitiveBool) {
			if bits, ready := f.scalarOperand(input, field.layout.Primitive); ready {
				writeRegisterBytes(out, field.layout.Primitive, bits)
				continue
			}
		}
		_, source, _ := f.operandStorage(input)
		copy(out, source)
	}
	if reservation != nil {
		ref := reservation.commit()
		if !ref.valid() {
			return true, errors.New("constructed backing publication failed")
		}
		if plan.layout.Shape == types.Slice {
			clear(destination)
			binary.LittleEndian.PutUint32(destination, ref.slot)
			binary.LittleEndian.PutUint32(destination[4:], ref.generation)
			binary.LittleEndian.PutUint64(destination[16:], uint64(len(inst.operands.Inputs)))
			binary.LittleEndian.PutUint64(destination[24:], uint64(len(inst.operands.Inputs)))
		} else {
			f.slotInput = 0
			f.push(vmValue{Type: inst.runtimeType, ref: ref, heap: f.module.vm.heap, owner: f.module.vm, module: f.module, layouts: f.module.vm.valueLayouts})
			return true, nil
		}
	}
	f.commitStorageOutput(target)
	f.slotInput, f.slotOutput = 0, 1
	return true, nil
}
