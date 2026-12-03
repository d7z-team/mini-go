package runtime

import (
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// Transient addresses are collected before any result is published. Both
// activations remain rooted, and the scratch is cleared before returning.
type registerTransfer struct {
	source, destination []byte
	bits                uint64
	target              uint32
	register            int
}

func (f *frame) outputStorage(target uint32) (preparedValueLayout, []byte, bool) {
	if target&ir.LocalOutput != 0 {
		cell := f.localCells[target&^ir.LocalOutput]
		if cell.inlineOwner != f {
			return preparedValueLayout{}, nil, false
		}
		return f.inlineLayout(cell.inlineIndex)
	}
	return f.tempLayout(int(target))
}

// returnRegisters preflights every transfer before publishing any result.
// Both frames stay rooted until the no-allocation transfer has completed.
func (f *frame) returnRegisters(caller *frame, inputs []ir.Operand) bool {
	if f.function.Storage == nil || caller.function.Storage == nil || caller.slotOperands == nil ||
		caller.slotOutput+len(inputs) > len(caller.slotOperands.Outputs) || len(inputs) > len(f.returnTransfers) {
		return false
	}
	transfers := f.returnTransfers[:len(inputs)]
	defer clear(transfers)
	for i, input := range inputs {
		primitive := f.function.ResultLayouts[i].Primitive
		target := caller.slotOperands.Outputs[caller.slotOutput+i]
		transfer := &transfers[i]
		transfer.target, transfer.register = target, -1
		if primitive == types.PrimitiveBool || primitive >= types.PrimitiveInt && primitive <= types.PrimitiveFloat64 {
			bits, ok := f.scalarOperand(input, primitive)
			if !ok {
				return false
			}
			transfer.bits = bits
			if target&ir.LocalOutput != 0 {
				cell := caller.localCells[target&^ir.LocalOutput]
				if cell.directOwner != caller || caller.function.LocalLayouts[target&^ir.LocalOutput].Primitive != primitive {
					return false
				}
				transfer.register = cell.directIndex
			} else if !caller.function.Storage.scalarSlots[len(caller.localCells)+int(target)] || caller.tempLayouts[target].Primitive != primitive {
				return false
			} else {
				transfer.register = len(caller.localCells) + int(target)
			}
		} else {
			src, source, ok := f.operandStorage(input)
			if !ok {
				return false
			}
			dst, destination, ok := caller.outputStorage(target)
			if !ok || src.Fingerprint != dst.Fingerprint || src.Stride != dst.Stride {
				return false
			}
			transfer.source, transfer.destination = source, destination
		}
	}
	for i := range transfers {
		transfer := &transfers[i]
		target := transfer.target
		if transfer.register >= 0 {
			caller.registers[transfer.register] = transfer.bits
		} else {
			copy(transfer.destination, transfer.source)
			if target&ir.LocalOutput != 0 {
				caller.markInlineLocalWritten(int(target &^ ir.LocalOutput))
			} else {
				caller.setRawSlotValue(int(target), vmValue{})
				caller.tempInitialized[target] = true
			}
		}
		caller.slotOutput++
	}
	f.slotInput = 0
	return true
}
