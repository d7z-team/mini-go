package runtime

import (
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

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
		caller.slotOutput+len(inputs) > len(caller.slotOperands.Outputs) {
		return false
	}
	for i, input := range inputs {
		primitive := f.function.ResultLayouts[i].Primitive
		target := caller.slotOperands.Outputs[caller.slotOutput+i]
		if primitive == types.PrimitiveBool || primitive >= types.PrimitiveInt && primitive <= types.PrimitiveFloat64 {
			if _, ok := f.scalarOperand(input, primitive); !ok {
				return false
			}
			if target&ir.LocalOutput != 0 {
				cell := caller.localCells[target&^ir.LocalOutput]
				if cell.directOwner != caller || caller.function.LocalLayouts[target&^ir.LocalOutput].Primitive != primitive {
					return false
				}
			} else if !caller.function.Storage.scalarSlots[len(caller.localCells)+int(target)] || caller.tempLayouts[target].Primitive != primitive {
				return false
			}
		} else {
			src, _, ok := f.operandStorage(input)
			if !ok {
				return false
			}
			dst, _, ok := caller.outputStorage(target)
			if !ok || src.Fingerprint != dst.Fingerprint || src.Stride != dst.Stride {
				return false
			}
		}
	}
	for i, input := range inputs {
		primitive := f.function.ResultLayouts[i].Primitive
		target := caller.slotOperands.Outputs[caller.slotOutput]
		if primitive == types.PrimitiveBool || primitive >= types.PrimitiveInt && primitive <= types.PrimitiveFloat64 {
			bits, _ := f.scalarOperand(input, primitive)
			caller.writeScalar(target, bits, primitive)
		} else {
			_, src, _ := f.operandStorage(input)
			_, dst, _ := caller.outputStorage(target)
			copy(dst, src)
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
