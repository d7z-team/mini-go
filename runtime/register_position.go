package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// operandStorage returns the owned frame representation, including a borrowed
// aggregate local. Heap-owned objects retain their normal synchronized access.
func (f *frame) operandStorage(operand ir.Operand) (preparedValueLayout, []byte, bool) {
	switch operand.Kind {
	case ir.OperandLocal:
		return f.localCells[operand.Index].initializedInlineLayout()
	case ir.OperandSlot:
		if value := f.rawSlotValue(int(operand.Index)); value.inlineOwner != nil {
			if value.inlineTemp {
				return value.inlineOwner.tempLayout(value.inlineIndex)
			}
			return value.inlineOwner.inlineLayout(value.inlineIndex)
		}
		return f.tempLayout(int(operand.Index))
	}
	return preparedValueLayout{}, nil, false
}

// stringOperandBytes borrows until the next allocation. A nil slice requests
// ordinary operand decoding. An empty string has a non-nil, zero-length view.
func (f *frame) stringOperandBytes(input ir.Operand) ([]byte, error) {
	var descriptor [24]byte
	layout, raw, ready := f.operandStorage(input)
	if !ready && input.Kind == ir.OperandConstant {
		constant := f.module.constantData[input.Index].result.Load()
		if constant != nil && constant.err == nil && constant.value.ref.valid() && constant.value.Type.Primitive(types.PrimitiveString) {
			value := constant.value
			if err := value.heap.read(value.ref, value.offset, descriptor[:]); err != nil {
				return nil, err
			}
			raw, ready = descriptor[:], true
			layout.Primitive = types.PrimitiveString
		}
	}
	if !ready || layout.Primitive != types.PrimitiveString {
		return nil, nil
	}
	ref := decodeGuestRef(raw)
	start, length := binary.LittleEndian.Uint64(raw[8:]), binary.LittleEndian.Uint64(raw[16:])
	if !ref.valid() && length == 0 {
		return []byte{}, nil
	}
	bytes, err := f.module.vm.heap.borrowReadOnly(ref)
	if err != nil {
		return nil, err
	}
	if start > uint64(len(bytes)) || length > uint64(len(bytes))-start {
		return nil, errors.New("string span outside managed storage")
	}
	return bytes[start : start+length], nil
}

// A prepared store only handles primitive keys and scalar values. A borrowed
// string is used for the lookup and copied only when the key is new.
func (f *frame) executeMapIndex(inst *preparedInstruction) (bool, error) {
	inputs, plan := inst.operands.Inputs, inst.mapLayout
	var storage vmMap
	if inputs[0].Kind == ir.OperandLocal {
		cell := f.localCells[inputs[0].Index]
		if layout, raw, ok := cell.initializedInlineLayout(); ok && layout.Shape == types.Map && len(raw) >= 8 && cell.inlineOwner.module == f.module {
			vm := f.module.vm
			storage = vmMap{heap: vm.heap, identity: decodeGuestRef(raw), layouts: vm.valueLayouts, owner: vm}
		}
	}
	if storage.heap == nil {
		object, err := f.readOperand(inputs[0])
		if err != nil {
			return true, err
		}
		storage = vmMap{heap: object.heap, identity: object.ref, layouts: object.layouts, owner: object.owner}
	}
	storage.preparedMapLayout = plan
	var err error
	var bits uint64
	if inst.op == preparedStoreIndex {
		var ok bool
		bits, ok = f.scalarOperand(inputs[2], plan.valueLayout.Primitive)
		if !ok || !storage.identity.valid() {
			return false, nil
		}
	}
	var key vmMapKey
	var index vmValue
	var text []byte
	if plan.keyLayout.Primitive == types.PrimitiveString {
		text, err = f.stringOperandBytes(inputs[1])
		if err != nil {
			return true, err
		}
	}
	if text != nil {
		key = vmMapKey{Kind: vmMapKeyString, TypeIdentity: plan.keyIdentity}
	} else {
		index, err = f.readOperand(inputs[1])
		if err != nil {
			return true, err
		}
		key, err = plan.mapKey(f.module, index)
		if err != nil {
			return true, err
		}
	}
	var match managedMapPosition
	if storage.identity.valid() {
		match, err = storage.findEntry(key, text)
		if err != nil {
			return true, err
		}
	}
	f.slotInput = 0
	if inst.op == preparedStoreIndex {
		if match.index != 0 {
			var raw [8]byte
			data := raw[:plan.valueLayout.Stride]
			writeRegisterBytes(data, plan.valueLayout.Primitive, bits)
			return true, storage.heap.write(match.slab, match.offset+plan.valueOffset, data)
		}
		if text != nil {
			index = vmValue{Type: plan.keyType, Data: string(text)}
		}
		value, err := f.readOperand(inputs[2])
		if err != nil {
			return true, err
		}
		return true, storage.writeEntry(match, vmMapEntry{Key: index, Value: value}, f.allocationBatch)
	}
	if match.index == 0 {
		f.push(f.module.zeroValue(plan.valueType))
	} else {
		location := frameLocation{ref: match.slab, offset: match.offset + plan.valueOffset, typ: plan.valueType, layout: plan.valueLayout}
		copied, err := f.copyLocationToOutput(location)
		if err != nil {
			return true, err
		}
		if !copied {
			f.push(decodeManagedInline(storage.heap, location.ref, location.offset, location.typ, location.layout, storage.layouts, storage.owner))
		}
	}
	if inst.op == preparedLoadIndexOK {
		f.push(newBoolValue(match.index != 0))
	}
	return true, nil
}

func readRegisterBytes(raw []byte, primitive types.PrimitiveKind) uint64 {
	var bits uint64
	switch len(raw) {
	case 1:
		bits = uint64(raw[0])
	case 2:
		bits = uint64(binary.LittleEndian.Uint16(raw))
	case 4:
		bits = uint64(binary.LittleEndian.Uint32(raw))
	case 8:
		bits = binary.LittleEndian.Uint64(raw)
	}
	if primitive == types.PrimitiveFloat32 {
		return math.Float64bits(float64(math.Float32frombits(uint32(bits))))
	}
	return normalizeRegisterBits(bits, primitive)
}

func writeRegisterBytes(raw []byte, primitive types.PrimitiveKind, bits uint64) {
	if primitive == types.PrimitiveFloat32 {
		bits = uint64(math.Float32bits(float32(math.Float64frombits(bits))))
	}
	switch len(raw) {
	case 1:
		raw[0] = byte(bits)
	case 2:
		binary.LittleEndian.PutUint16(raw, uint16(bits))
	case 4:
		binary.LittleEndian.PutUint32(raw, uint32(bits))
	case 8:
		binary.LittleEndian.PutUint64(raw, bits)
	}
}

type positionKind uint8

const (
	positionLength positionKind = iota + 1
	positionArrayLength
	positionString
	positionArray
	positionSlice
	positionField
)

type positionPlan struct {
	kind         positionKind
	primitive    types.PrimitiveKind
	width, at    uint32
	offset, size uint32
	temporary    int32
	output       int32
	layout       *preparedValueLayout
}

// Position semantics are selected at preparation. The fallback uses the same
// kernel for addressable storage whose physical owner is discovered at runtime.
func planPosition(inst *preparedInstruction, layout preparedValueLayout) (positionPlan, bool) {
	plan := positionPlan{temporary: -1, output: -1}
	switch inst.op {
	case preparedLen, preparedCap:
		if layout.Shape == types.Array {
			plan.kind = positionArrayLength
			break
		}
		if layout.Shape != types.Slice && (layout.Primitive != types.PrimitiveString || inst.op != preparedLen) {
			return plan, false
		}
		plan.kind, plan.at = positionLength, 16
		if inst.op == preparedCap {
			plan.at = 24
		}
	case preparedLoadIndex, preparedStoreIndex, preparedStringDecodeRune:
		if inst.op != preparedStoreIndex && layout.Primitive == types.PrimitiveString {
			plan.kind = positionString
			break
		}
		if inst.op == preparedStringDecodeRune {
			return plan, false
		}
		var element *preparedValueLayout
		switch layout.Shape {
		case types.Array:
			plan.kind, element = positionArray, layout.ArrayElement
		case types.Slice:
			plan.kind, element = positionSlice, layout.SliceElement
		}
		if element == nil || element.Shape == types.Array || element.Shape == types.Struct {
			return plan, false
		}
		if inst.op == preparedStoreIndex && (plan.kind != positionSlice || !isRegisterScalar(element.Primitive) || element.Primitive != inst.inputKinds[2]) {
			return plan, false
		}
		plan.width, plan.primitive, plan.layout = element.Stride, element.Primitive, element
	case preparedLoadField, preparedGetPath:
		field := inst.fieldLayout
		if field == nil || field.Shape == types.Array || field.Shape == types.Struct {
			return plan, false
		}
		plan.kind, plan.at, plan.width, plan.primitive = positionField, inst.fieldOffset, field.Stride, field.Primitive
		plan.layout = field
	default:
		return plan, false
	}
	return plan, true
}

func (fn *loadedFunction) preparePositions() {
	storage := fn.Storage
	if storage == nil {
		return
	}
	for i := range fn.Instructions {
		inst := &fn.Instructions[i]
		if len(inst.operands.Inputs) == 0 || len(inst.operands.Outputs) == 0 && inst.op != preparedStoreIndex {
			continue
		}
		input := inst.operands.Inputs[0]
		var layout preparedValueLayout
		var offset uint32
		switch input.Kind {
		case ir.OperandLocal:
			layout, offset = storage.localLayouts[input.Index], storage.localOffsets[input.Index]
		case ir.OperandSlot:
			if storage.tempHeap[input.Index] {
				continue
			}
			layout, offset = storage.tempLayouts[input.Index], storage.tempOffsets[input.Index]
		default:
			continue
		}
		if layout.Stride == 0 {
			continue
		}
		plan, valid := planPosition(inst, layout)
		if !valid {
			continue
		}
		plan.offset, plan.size, plan.output = offset, layout.Stride, inst.scalarOutput
		if input.Kind == ir.OperandSlot {
			plan.temporary = int32(input.Index)
		}
		inst.position = &plan
	}
}

// executePosition applies the prepared mode to the actual storage owner.
func (f *frame) executePosition(inst *preparedInstruction, reads *privateReadLease) (bool, error) {
	plan := inst.position
	var raw []byte
	if plan != nil {
		owner, offset := f, plan.offset
		if plan.temporary >= 0 {
			if value := f.rawSlotValue(int(plan.temporary)); value.inlineOwner != nil {
				owner = value.inlineOwner
				if value.inlineTemp {
					offset = owner.tempOffsets[value.inlineIndex]
				} else {
					offset = owner.inlineOffsets[value.inlineIndex]
				}
			}
		}
		raw = owner.payloadStorage[offset : offset+plan.size]
	} else {
		if len(inst.operands.Inputs) == 0 {
			return false, nil
		}
		layout, storage, ready := f.operandStorage(inst.operands.Inputs[0])
		if !ready {
			return false, nil
		}
		fallback, valid := planPosition(inst, layout)
		if !valid {
			return false, nil
		}
		plan, raw = &fallback, storage
	}
	var output []byte
	if plan.layout != nil && !isRegisterScalar(plan.primitive) {
		layout, destination, ready := f.outputStorage(inst.operands.Outputs[0])
		if !ready || layout.Fingerprint != plan.layout.Fingerprint || layout.Stride != plan.width {
			return false, nil
		}
		output = destination
	}
	var result uint64
	switch plan.kind {
	case positionLength:
		result = binary.LittleEndian.Uint64(raw[plan.at:])
	case positionArrayLength:
		result = inst.arrayLength
	case positionField:
		if output != nil {
			copy(output, raw[plan.at:plan.at+plan.width])
		} else {
			result = readRegisterBytes(raw[plan.at:plan.at+plan.width], plan.primitive)
		}
	case positionString, positionArray, positionSlice:
		index, ok := f.instructionScalar(inst, 1)
		if !ok {
			return false, nil
		}
		i := int64(index)
		switch plan.kind {
		case positionString:
			length := binary.LittleEndian.Uint64(raw[16:])
			if i < 0 || index >= length {
				err := fmt.Errorf("string index out of range: %d", i)
				return true, newGuestPanic(err)
			}
			start := binary.LittleEndian.Uint64(raw[8:]) + index
			if start > math.MaxUint32 {
				return true, errors.New("string offset exceeds managed storage")
			}
			ref := decodeGuestRef(raw)
			var prefix [utf8.UTFMax]byte
			width := uint64(1)
			if inst.op != preparedLoadIndex {
				width = min(uint64(len(prefix)), length-index)
			}
			if reads != nil {
				if reads.ref != ref {
					bytes, err := f.module.vm.heap.borrowReadOnly(ref)
					if err != nil {
						return true, err
					}
					reads.ref, reads.bytes = ref, bytes
				}
				if start+width > uint64(len(reads.bytes)) {
					return true, errors.New("managed read outside payload")
				}
				copy(prefix[:width], reads.bytes[start:start+width])
			} else if err := f.module.vm.heap.read(ref, uint32(start), prefix[:width]); err != nil {
				return true, err
			}
			if inst.op == preparedLoadIndex {
				result = uint64(prefix[0])
			} else {
				r, size := utf8.DecodeRune(prefix[:width])
				if !f.writeScalar(inst.operands.Outputs[0], uint64(r), types.PrimitiveInt32) ||
					!f.writeScalar(inst.operands.Outputs[1], index+uint64(size), types.PrimitiveInt) {
					return true, errors.New("rune decode output is not scalar storage")
				}
				return true, nil
			}
		case positionArray, positionSlice:
			var bytes []byte
			if plan.kind == positionArray {
				length := inst.arrayLength
				if !inst.indexInRange && (i < 0 || index >= length) {
					return true, newGuestPanic(fmt.Errorf("array index out of range: %d", i))
				}
				at := index * uint64(plan.width)
				bytes = raw[at : at+uint64(plan.width)]
			} else {
				length := binary.LittleEndian.Uint64(raw[16:])
				if i < 0 || index >= length {
					return true, newGuestPanic(fmt.Errorf("slice index out of range: %d", i))
				}
				base := binary.LittleEndian.Uint64(raw[8:])
				offset := base + index*uint64(plan.width)
				if base > math.MaxUint32 || index > math.MaxUint32 || offset > math.MaxUint32 {
					return true, errors.New("slice offset exceeds managed storage")
				}
				start := uint32(offset)
				ref := decodeGuestRef(raw)
				if inst.op == preparedStoreIndex {
					bits, ok := f.scalarOperand(inst.operands.Inputs[2], plan.primitive)
					if !ok {
						return false, nil
					}
					var scalar [8]byte
					writeRegisterBytes(scalar[:plan.width], plan.primitive, bits)
					f.slotInput = 0
					return true, f.module.vm.heap.write(ref, start, scalar[:plan.width])
				}
				dst := output
				if dst == nil {
					var scalar [8]byte
					bytes = scalar[:plan.width]
					dst = bytes
				}
				if err := f.module.vm.heap.read(ref, start, dst); err != nil {
					return true, err
				}
			}
			if output != nil {
				if bytes != nil {
					copy(output, bytes)
				}
			} else {
				result = readRegisterBytes(bytes, plan.primitive)
			}
		default:
			return false, nil
		}
	default:
		return false, nil
	}
	if output != nil {
		f.commitStorageOutput(inst.operands.Outputs[0])
	} else if plan.output >= 0 {
		f.registers[plan.output] = normalizeRegisterBits(result, inst.outputKind)
	} else if !f.writeInstructionScalar(inst, result) {
		return false, nil
	}
	f.slotInput = 0
	f.slotOutput = len(inst.operands.Outputs)
	return true, nil
}

// A task's non-allocating execution lease pins managed pages until the next
// owner boundary. This cache borrows immutable bytes only and never escapes it.
type privateReadLease struct {
	ref   guestRef
	bytes []byte
}
