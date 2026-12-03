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
		cell := f.localCells[operand.Index]
		if cell.inlineOwner != nil {
			return cell.inlineOwner.inlineLayout(cell.inlineIndex)
		}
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

// executePosition applies element and descriptor operations to their prepared
// storage. Only the selected byte range is read.
func (f *frame) executePosition(inst *preparedInstruction, reads *privateReadLease) (bool, error) {
	if len(inst.operands.Inputs) == 0 {
		return false, nil
	}
	layout, raw, ready := f.operandStorage(inst.operands.Inputs[0])
	if !ready {
		return false, nil
	}
	switch inst.op {
	case preparedLen, preparedCap:
		var length uint64
		switch {
		case layout.Primitive == types.PrimitiveString && inst.op == preparedLen:
			length = binary.LittleEndian.Uint64(raw[16:])
		case layout.Shape == types.Slice:
			at := 16
			if inst.op == preparedCap {
				at = 24
			}
			length = binary.LittleEndian.Uint64(raw[at:])
		case layout.Shape == types.Array:
			length = inst.arrayLength
		default:
			return false, nil
		}
		if !f.writeInstructionScalar(inst, length) {
			return false, nil
		}
	case preparedLoadIndex, preparedStringRuneAt, preparedStringNextRuneIndex:
		index, ok := f.instructionScalar(inst, 1)
		if !ok {
			return false, nil
		}
		i := int64(index)
		var result uint64
		switch {
		case layout.Primitive == types.PrimitiveString:
			length := binary.LittleEndian.Uint64(raw[16:])
			if i < 0 || index >= length {
				if inst.op == preparedStringNextRuneIndex && i >= 0 && index == length {
					result = index
					break
				}
				err := fmt.Errorf("string index out of range: %d", i)
				if inst.op == preparedLoadIndex {
					return true, newGuestPanic(err)
				}
				return true, err
			}
			start := binary.LittleEndian.Uint64(raw[8:]) + index
			if start > math.MaxUint32 {
				return true, errors.New("string offset exceeds managed storage")
			}
			ref := guestRef{slot: binary.LittleEndian.Uint32(raw), generation: binary.LittleEndian.Uint32(raw[4:])}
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
				result = uint64(int64(r))
				if inst.op == preparedStringNextRuneIndex {
					result = index + uint64(size)
				}
			}
		case layout.Shape == types.Array || layout.Shape == types.Slice:
			if inst.op != preparedLoadIndex {
				return false, nil
			}
			element := layout.ArrayElement
			if layout.Shape == types.Slice {
				element = layout.SliceElement
			}
			if element == nil || element.Primitive == types.PrimitiveString || element.Stride > 8 ||
				element.NumericKind == types.NumericInvalid && element.Primitive != types.PrimitiveBool {
				return false, nil
			}
			var bytes []byte
			if layout.Shape == types.Array {
				length := inst.arrayLength
				if !inst.indexInRange && (i < 0 || index >= length) {
					return true, newGuestPanic(fmt.Errorf("array index out of range: %d", i))
				}
				at := index * uint64(element.Stride)
				bytes = raw[at : at+uint64(element.Stride)]
			} else {
				length := binary.LittleEndian.Uint64(raw[16:])
				if i < 0 || index >= length {
					return true, newGuestPanic(fmt.Errorf("slice index out of range: %d", i))
				}
				start := binary.LittleEndian.Uint64(raw[8:]) + index*uint64(element.Stride)
				if start > math.MaxUint32 {
					return true, errors.New("slice offset exceeds managed storage")
				}
				var scalar [8]byte
				ref := guestRef{slot: binary.LittleEndian.Uint32(raw), generation: binary.LittleEndian.Uint32(raw[4:])}
				if err := f.module.vm.heap.read(ref, uint32(start), scalar[:element.Stride]); err != nil {
					return true, err
				}
				bytes = scalar[:element.Stride]
			}
			result = readRegisterBytes(bytes, element.Primitive)
		default:
			return false, nil
		}
		if !f.writeInstructionScalar(inst, result) {
			return false, nil
		}
	case preparedLoadField, preparedGetPath:
		field := inst.fieldLayout
		if field == nil || field.Stride > 8 || field.NumericKind == types.NumericInvalid && field.Primitive != types.PrimitiveBool {
			return false, nil
		}
		at := inst.fieldOffset
		result := readRegisterBytes(raw[at:at+field.Stride], field.Primitive)
		if !f.writeInstructionScalar(inst, result) {
			return false, nil
		}
	default:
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
