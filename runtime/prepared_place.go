package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// preparedPlace is an internal LHS, proven to be consumed only by indirect
// reads/writes before its register dies in the same control-flow block.
// The temporary still carries a normal reference lane, so a resolved slice or
// pointer backing remains a GC root across calls, suspension and moving GC.
type preparedPlace struct {
	root   int
	typ    vmType
	layout preparedValueLayout
}

type addressStep struct {
	kind   types.Kind
	index  int
	offset uint32
	stride uint32
	length uint64
}

type preparedAddress struct {
	root   int
	steps  []addressStep
	typ    vmType
	layout preparedValueLayout
}

func prepareAddressPath(root int, typ vmType, layout preparedValueLayout, path []ir.AddressPathSegment, locals map[string]int) (*preparedAddress, error) {
	plan := &preparedAddress{root: root}
	for _, segment := range path {
		if layout.Shape == types.Pointer {
			plan.steps = append(plan.steps, addressStep{kind: types.Pointer})
			typ, _ = typ.PointerElem()
			var err error
			layout, err = buildPreparedValueLayout(typ, map[string]bool{}, nil)
			if err != nil {
				return nil, err
			}
			if segment.Kind == "indirect" {
				continue
			}
		}
		switch segment.Kind {
		case "field":
			if layout.StructPlan == nil {
				return nil, fmt.Errorf("field address %q requires struct", segment.Field)
			}
			index, _, found := layout.StructPlan.schema.field(segment.Field)
			if !found {
				return nil, fmt.Errorf("unknown address field %q", segment.Field)
			}
			field := layout.StructPlan.fields[index]
			plan.steps = append(plan.steps, addressStep{kind: types.Struct, offset: field.offset})
			typ, layout = field.typ, field.layout
		case "index":
			step := addressStep{kind: layout.Shape, index: locals[segment.Local]}
			var element *preparedValueLayout
			switch layout.Shape {
			case types.Array:
				step.length, typ, _ = typ.ArrayInfo()
				element = layout.ArrayElement
			case types.Slice:
				typ, _ = typ.SliceElem()
				element = layout.SliceElement
			default:
				return nil, errors.New("element address requires array or slice")
			}
			if element == nil {
				prepared, err := buildPreparedValueLayout(typ, map[string]bool{}, nil)
				if err != nil {
					return nil, err
				}
				element = &prepared
			}
			layout, step.stride = *element, element.Stride
			plan.steps = append(plan.steps, step)
		default:
			return nil, fmt.Errorf("invalid address segment %q", segment.Kind)
		}
	}
	plan.typ, plan.layout = typ, layout
	return plan, nil
}

func preparePlaces(code []preparedInstruction, blocks []ir.BasicBlock, locals map[string]int, localTypes []vmType, layouts []preparedValueLayout, temporaries []vmType) {
	for _, block := range blocks {
		end := int(block.First + block.Count)
		for pc := int(block.First); pc < end; pc++ {
			address := &code[pc]
			if address.op != preparedAddressOf || address.address.Kind != "local" || len(address.operands.Outputs) != 1 {
				continue
			}
			root := locals[address.address.Local]
			if !inlineFrameLayout(layouts[root]) || directFrameLocal(localTypes[root]) {
				continue
			}
			target := address.operands.Outputs[0]
			if target&ir.LocalOutput != 0 {
				continue
			}
			var consumers []int
			complete := false
			for next := pc + 1; next < end; next++ {
				inst := &code[next]
				if slices.Contains(inst.operands.ReleaseBefore, target) {
					complete = true
					break
				}
				valid := true
				for index, input := range inst.operands.Inputs {
					if input != (ir.Operand{Kind: ir.OperandSlot, Index: target}) {
						continue
					}
					if index != 0 || inst.op != preparedLoadIndirect && inst.op != preparedStoreIndirect {
						valid = false
						break
					}
					consumers = append(consumers, next)
				}
				if !valid {
					break
				}
				if slices.Contains(inst.operands.Outputs, target) || slices.Contains(inst.operands.Release, target) {
					complete = true
					break
				}
			}
			if !complete || len(consumers) == 0 {
				continue
			}
			// The result's pointer element is the final selected type; it includes
			// named field/element identity, rather than a canonical-text parse.
			typ, _ := temporaries[target].PointerElem()
			layout, err := buildPreparedValueLayout(typ, map[string]bool{}, nil)
			if err != nil {
				continue
			}
			place := &preparedPlace{root: root, typ: typ, layout: layout}
			address.place = place
			for _, consumer := range consumers {
				code[consumer].place = place
			}
		}
	}
}

type frameLocation struct {
	ref    guestRef
	offset uint32
	typ    vmType
	layout preparedValueLayout
}

func (f *frame) readLocation(location frameLocation, dst []byte) error {
	if location.ref.valid() {
		return f.module.vm.heap.read(location.ref, location.offset, dst)
	}
	copy(dst, f.payloadStorage[location.offset:uint64(location.offset)+uint64(len(dst))])
	return nil
}

func (f *frame) resolveSlotLocation(root *slot, address ir.AddressPayload, internal bool) (frameLocation, error) {
	var location frameLocation
	if internal && root.inlineOwner == f {
		location = frameLocation{offset: f.inlineOffsets[root.inlineIndex], typ: root.typ, layout: f.inlineLayouts[root.inlineIndex]}
	} else {
		storage, err := root.ensureManagedCell(f.allocationBatch)
		if err != nil {
			return location, err
		}
		location = frameLocation{ref: storage.ref, typ: storage.typ, layout: storage.layout}
	}
	var plan *preparedAddress
	if f.slotPC >= 0 && f.slotPC < len(f.function.Instructions) {
		inst := &f.function.Instructions[f.slotPC]
		if inst.preparedInstructionAux != nil && inst.addressPlan != nil &&
			inst.addressPlan.root < len(f.localCells) && f.localCells[inst.addressPlan.root] == root {
			plan = inst.addressPlan
		}
	}
	if plan == nil {
		var err error
		plan, err = prepareAddressPath(-1, location.typ, location.layout, address.Path, f.function.LocalIndexes)
		if err != nil {
			return location, err
		}
	}
	for _, step := range plan.steps {
		switch step.kind {
		case types.Pointer:
			var raw [24]byte
			if err := f.readLocation(location, raw[:]); err != nil {
				return location, err
			}
			location.ref = guestRef{slot: binary.LittleEndian.Uint32(raw[:]), generation: binary.LittleEndian.Uint32(raw[4:])}
			if !location.ref.valid() {
				return location, newGuestPanic(errors.New("nil pointer dereference"))
			}
			at := binary.LittleEndian.Uint64(raw[8:])
			if at > math.MaxUint32 {
				return location, errors.New("pointer offset overflow")
			}
			location.offset = uint32(at)
		case types.Struct:
			if uint64(location.offset)+uint64(step.offset) > math.MaxUint32 {
				return location, errors.New("field address offset overflow")
			}
			location.offset += step.offset
		case types.Array, types.Slice:
			var index int64
			cell := f.localCells[step.index]
			if cell.directOwner == f {
				index = int64(f.directScalars[cell.directIndex])
			} else {
				var err error
				index, err = asInt64(cell.load())
				if err != nil {
					return location, err
				}
			}
			length := step.length
			if step.kind == types.Slice {
				var raw [32]byte
				if err := f.readLocation(location, raw[:]); err != nil {
					return location, err
				}
				location.ref = guestRef{slot: binary.LittleEndian.Uint32(raw[:]), generation: binary.LittleEndian.Uint32(raw[4:])}
				base := binary.LittleEndian.Uint64(raw[8:])
				if base > math.MaxUint32 {
					return location, errors.New("slice offset overflow")
				}
				location.offset, length = uint32(base), binary.LittleEndian.Uint64(raw[16:])
			}
			if index < 0 || uint64(index) >= length {
				return location, newGuestPanic(fmt.Errorf("index out of range: %d", index))
			}
			at := uint64(location.offset) + uint64(index)*uint64(step.stride)
			if at > math.MaxUint32 {
				return location, errors.New("element address offset overflow")
			}
			location.offset = uint32(at)
		}
	}
	location.typ, location.layout = plan.typ, plan.layout
	return location, nil
}

func (f *frame) executePlace(inst *preparedInstruction) error {
	place := inst.place
	if inst.op == preparedAddressOf {
		location, err := f.resolveSlotLocation(f.localCells[place.root], *inst.address, true)
		if err != nil {
			return err
		}
		_, raw, _ := f.outputStorage(inst.operands.Outputs[0])
		f.setRawSlotValue(int(inst.operands.Outputs[0]), vmValue{})
		clear(raw)
		binary.LittleEndian.PutUint32(raw, location.ref.slot)
		binary.LittleEndian.PutUint32(raw[4:], location.ref.generation)
		binary.LittleEndian.PutUint64(raw[8:], uint64(location.offset))
		f.tempInitialized[inst.operands.Outputs[0]] = true
		f.slotInput, f.slotOutput = 0, 1
		return nil
	}
	_, descriptor, _ := f.operandStorage(inst.operands.Inputs[0])
	location := frameLocation{ref: guestRef{slot: binary.LittleEndian.Uint32(descriptor), generation: binary.LittleEndian.Uint32(descriptor[4:])}, offset: uint32(binary.LittleEndian.Uint64(descriptor[8:])), typ: place.typ, layout: place.layout}
	if inst.op == preparedLoadIndirect {
		if copied, err := f.copyLocationToOutput(location); copied {
			return err
		}
		if location.ref.valid() {
			f.push(decodeManagedInline(f.module.vm.heap, location.ref, location.offset, location.typ, location.layout, f.module.vm.valueLayouts, f.module.vm))
		} else {
			raw := f.payloadStorage[location.offset : location.offset+location.layout.Stride]
			f.push(readInlineAggregateOwned(f.module, location.typ, location.layout, raw, f.allocationBatch))
		}
	} else {
		layout, source, ready := f.operandStorage(inst.operands.Inputs[1])
		var scalar [8]byte
		if location.layout.Stride <= 8 && (location.layout.NumericKind != types.NumericInvalid || location.layout.Primitive == types.PrimitiveBool) {
			if bits, ok := f.scalarOperand(inst.operands.Inputs[1], location.layout.Primitive); ok {
				layout, source, ready = location.layout, scalar[:location.layout.Stride], true
				writeRegisterBytes(source, layout.Primitive, bits)
			}
		}
		if ready && layout.Fingerprint == location.layout.Fingerprint && layout.Stride == location.layout.Stride {
			if location.ref.valid() {
				if err := f.module.vm.heap.write(location.ref, location.offset, source); err != nil {
					return err
				}
			} else {
				copy(f.payloadStorage[location.offset:location.offset+layout.Stride], source)
				f.markInlineLocalWritten(place.root)
			}
			f.slotInput = 0
			return nil
		}
		value, err := f.readOperand(inst.operands.Inputs[1])
		if err != nil {
			return err
		}
		if location.ref.valid() {
			return writeManagedInlineAt(f.module.vm.heap, location.ref, location.offset, location.typ, location.layout, f.module.vm.valueLayouts, f.module.vm, value)
		}
		raw := f.payloadStorage[location.offset : location.offset+location.layout.Stride]
		if err := f.writeInlineBytes(raw, location.layout, value); err != nil {
			return err
		}
		f.markInlineLocalWritten(place.root)
	}
	f.slotInput = 0
	return nil
}
