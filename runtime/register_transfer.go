package runtime

import (
	"sync"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type stableGlobal struct {
	once  sync.Once
	bytes []byte
	err   error
}

func (s *slot) stableBytes(layout preparedValueLayout) ([]byte, bool, error) {
	if s.stable == nil || !s.module.state.ready.Load() || layout.Stride > 48 ||
		layout.Shape != types.Slice && layout.Primitive != types.PrimitiveString && layout.NumericKind == types.NumericInvalid && layout.Primitive != types.PrimitiveBool {
		return nil, false, nil
	}
	s.stable.once.Do(func() {
		s.stable.bytes = make([]byte, layout.Stride)
		s.stable.err = s.managedCell.heap.read(s.managedCell.ref, 0, s.stable.bytes)
	})
	return s.stable.bytes, true, s.stable.err
}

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

func (f *frame) commitStorageOutput(target uint32) {
	if target&ir.LocalOutput != 0 {
		f.markInlineLocalWritten(int(target &^ ir.LocalOutput))
	} else {
		f.setRawSlotValue(int(target), vmValue{})
		f.tempInitialized[target] = true
	}
}

// copyCellToOutput snapshots the cell's typed storage. Local array/struct
// operands used for mutation retain their addressable view; reference headers
// always copy by value so rebinding the source cannot change the loaded value.
func (f *frame) copyCellToOutput(src *slot, borrowAggregate bool) (bool, error) {
	if src == nil || f.slotOperands == nil || f.slotOutput >= len(f.slotOperands.Outputs) {
		return false, nil
	}
	target := f.slotOperands.Outputs[f.slotOutput]
	if src.directOwner != nil && f.writeScalar(target, src.directOwner.directScalars[src.directIndex], src.typ.ref().Primitive) {
		f.slotOutput++
		return true, nil
	}
	var layout preparedValueLayout
	var raw []byte
	if src.inlineOwner != nil {
		var ready bool
		layout, raw, ready = src.inlineOwner.inlineLayout(src.inlineIndex)
		if !ready || !src.inlineOwner.inlineInitialized[src.inlineIndex] {
			return false, nil
		}
	} else if src.managedCell != nil {
		layout = src.managedCell.layout
		if bytes, ready, err := src.stableBytes(layout); ready {
			if err != nil {
				return true, err
			}
			raw = bytes
		}
	} else {
		return false, nil
	}
	if borrowAggregate && target&ir.LocalOutput == 0 && (layout.Shape == types.Array || layout.Shape == types.Struct) {
		return false, nil
	}
	if src.managedCell != nil && (layout.NumericKind != types.NumericInvalid && layout.Stride <= 8 || layout.Primitive == types.PrimitiveBool) {
		var scalar [8]byte
		if raw != nil {
			copy(scalar[:], raw)
		} else if err := src.managedCell.heap.read(src.managedCell.ref, 0, scalar[:layout.Stride]); err != nil {
			return true, err
		}
		if f.writeScalar(target, readRegisterBytes(scalar[:layout.Stride], layout.Primitive), layout.Primitive) {
			f.slotOutput++
			return true, nil
		}
	}
	if target&ir.LocalOutput != 0 {
		dst := f.localCells[target&^ir.LocalOutput]
		if src.managedCell != nil && dst.managedCell != nil && src.managedCell.heap == dst.managedCell.heap && layout.ID == dst.managedCell.layout.ID {
			err := src.managedCell.heap.copy(dst.managedCell.ref, 0, src.managedCell.ref, 0, layout.Stride)
			f.slotOutput++
			return true, err
		}
	}
	destinationLayout, destination, ready := f.outputStorage(target)
	if !ready || layout.Fingerprint != destinationLayout.Fingerprint || layout.Stride != destinationLayout.Stride {
		return false, nil
	}
	if src.managedCell != nil && raw == nil {
		if err := src.managedCell.heap.read(src.managedCell.ref, 0, destination); err != nil {
			return true, err
		}
	} else {
		copy(destination, raw)
	}
	f.commitStorageOutput(target)
	f.slotOutput++
	return true, nil
}

func (f *frame) copyLocationToOutput(location frameLocation) (bool, error) {
	target := f.slotOperands.Outputs[f.slotOutput]
	layout := location.layout
	if layout.Stride <= 8 && (layout.NumericKind != types.NumericInvalid || layout.Primitive == types.PrimitiveBool) {
		var scalar [8]byte
		if err := f.readLocation(location, scalar[:layout.Stride]); err != nil {
			return true, err
		}
		if f.writeScalar(target, readRegisterBytes(scalar[:layout.Stride], layout.Primitive), layout.Primitive) {
			f.slotInput = 0
			f.slotOutput++
			return true, nil
		}
	}
	destinationLayout, destination, ready := f.outputStorage(target)
	if !ready || layout.Fingerprint != destinationLayout.Fingerprint || layout.Stride != destinationLayout.Stride {
		return false, nil
	}
	if err := f.readLocation(location, destination); err != nil {
		return true, err
	}
	f.commitStorageOutput(target)
	f.slotInput = 0
	f.slotOutput++
	return true, nil
}

// copyOperandToCell transfers already encoded values without constructing a
// detached view. The complete header is copied, retaining only backing aliases.
func (f *frame) copyOperandToCell(input ir.Operand, destination *slot) (bool, error) {
	sourceLayout, source, ready := f.operandStorage(input)
	if !ready {
		return false, nil
	}
	if cell := destination.managedCell; cell != nil {
		if sourceLayout.Fingerprint != cell.layout.Fingerprint || sourceLayout.Stride != cell.layout.Stride {
			return false, nil
		}
		return true, cell.heap.write(cell.ref, 0, source)
	}
	if destination.inlineOwner == nil {
		return false, nil
	}
	layout, raw, ready := destination.inlineOwner.inlineLayout(destination.inlineIndex)
	if !ready || sourceLayout.Fingerprint != layout.Fingerprint || sourceLayout.Stride != layout.Stride {
		return false, nil
	}
	copy(raw, source)
	destination.inlineOwner.markInlineLocalWritten(destination.inlineIndex)
	return true, nil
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
			caller.commitStorageOutput(target)
		}
		caller.slotOutput++
	}
	f.slotInput = 0
	return true
}
