package runtime

import (
	"math"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func (f *frame) readOperand(operand ir.Operand) (vmValue, error) {
	switch operand.Kind {
	case ir.OperandConstant:
		return f.module.constantValueAt(int(operand.Index))
	case ir.OperandLocal:
		return f.localCells[operand.Index].load(), nil
	default:
		return f.slotValue(int(operand.Index)), nil
	}
}

// scalarOperand reads prepared lanes without constructing the general value
// view. Shared/addressable cells keep the synchronized ordinary operand path.
func (f *frame) scalarOperand(operand ir.Operand, primitive types.PrimitiveKind) (uint64, bool) {
	switch operand.Kind {
	case ir.OperandConstant:
		result := f.module.constantData[operand.Index].result.Load()
		if result != nil && result.err == nil && (result.value.scalarKind != 0 || primitive == types.PrimitiveBool) {
			return result.value.scalar, true
		}
	case ir.OperandLocal:
		cell := f.localCells[operand.Index]
		if cell.directOwner == f {
			return f.directScalars[cell.directIndex], true
		}
	default:
		index := int(operand.Index)
		if f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
			return f.tempScalars[index], true
		}
	}
	return 0, false
}

func (f *frame) instructionScalar(inst *preparedInstruction, index int) (uint64, bool) {
	position := inst.scalarInputs[index]
	if position.register >= 0 {
		return f.registers[position.register], true
	}
	if position.register == -1 {
		return position.bits, true
	}
	return f.scalarOperand(inst.operands.Inputs[index], inst.inputKinds[index])
}

func (f *frame) writeInstructionScalar(inst *preparedInstruction, bits uint64) bool {
	if inst.scalarOutput < 0 {
		return f.writeScalar(inst.operands.Outputs[0], bits, inst.outputKind)
	}
	f.registers[inst.scalarOutput] = normalizeRegisterBits(bits, inst.outputKind)
	return true
}

func normalizeRegisterBits(bits uint64, primitive types.PrimitiveKind) uint64 {
	switch primitive {
	case types.PrimitiveInt8:
		return uint64(int64(int8(bits)))
	case types.PrimitiveInt16:
		return uint64(int64(int16(bits)))
	case types.PrimitiveInt32:
		return uint64(int64(int32(bits)))
	case types.PrimitiveUint8:
		return uint64(uint8(bits))
	case types.PrimitiveUint16:
		return uint64(uint16(bits))
	case types.PrimitiveUint32:
		return uint64(uint32(bits))
	case types.PrimitiveFloat32:
		return math.Float64bits(float64(float32(math.Float64frombits(bits))))
	default:
		return bits
	}
}

func (f *frame) rawSlotValue(index int) vmValue {
	if f.function.Storage != nil {
		index = f.function.Storage.valueIndexes[index]
	}
	if index < 0 {
		return vmValue{}
	}
	return f.slotValues[index]
}

func (f *frame) setRawSlotValue(index int, value vmValue) {
	if f.function.Storage != nil {
		index = f.function.Storage.valueIndexes[index]
	}
	if index >= 0 {
		f.slotValues[index] = value
	}
}

func (f *frame) writeScalar(target uint32, bits uint64, primitive types.PrimitiveKind) bool {
	bits = normalizeRegisterBits(bits, primitive)
	if target&ir.LocalOutput != 0 {
		cell := f.localCells[target&^ir.LocalOutput]
		if cell.directOwner != f {
			return false
		}
		f.directScalars[cell.directIndex] = bits
		return true
	}
	if f.function.Storage == nil || !f.function.Storage.scalarSlots[len(f.localCells)+int(target)] {
		return false
	}
	f.tempScalars[target] = bits
	return true
}

func (f *frame) beginMicroInstruction(pc int, inst *preparedInstruction) {
	// Dead scalar lanes have no owned resources or GC edges. Their next
	// definition overwrites the bits; liveness remains in the wire root plan.
	if f.slotPC != pc && f.slotOperands != nil && !f.slotScalarReleases {
		for _, slot := range f.slotOperands.Release {
			f.clearSlotValue(int(slot))
		}
	}
	if f.slotPC != pc && !inst.scalarReleases {
		for _, slot := range inst.operands.ReleaseBefore {
			f.clearSlotValue(int(slot))
		}
	}
	f.slotPC, f.slotOperands = pc, inst.operands
	f.slotScalarReleases = inst.scalarReleases
	f.slotInput, f.slotOutput = len(inst.operands.Inputs), 0
}
