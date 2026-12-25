package runtime

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func isRegisterScalar(kind types.PrimitiveKind) bool {
	return kind == types.PrimitiveBool || kind >= types.PrimitiveInt && kind <= types.PrimitiveFloat64
}

// executeScalar consumes the register ABI. Dynamic values are handled by the
// operation's language implementation at its value boundary.
func (f *frame) executeScalar(inst *preparedInstruction) (bool, error) {
	if inst.kernel != kernelNone {
		f.executeKernel(inst)
		return true, nil
	}
	leftKind, rightKind := inst.inputKinds[0], inst.inputKinds[1]
	if inst.op == preparedBinary && leftKind == types.PrimitiveString && rightKind == types.PrimitiveString && inst.operator >= operatorEqual && inst.operator <= operatorGreaterEqual {
		left, ready, err := f.stringOperandBytes(inst.operands.Inputs[0])
		if err != nil {
			return true, err
		}
		if !ready {
			return false, nil
		}
		right, ready, err := f.stringOperandBytes(inst.operands.Inputs[1])
		if err != nil {
			return true, err
		}
		if !ready {
			return false, nil
		}
		comparison := bytes.Compare(left, right)
		condition := false
		switch inst.operator {
		case operatorEqual:
			condition = comparison == 0
		case operatorNotEqual:
			condition = comparison != 0
		case operatorLess:
			condition = comparison < 0
		case operatorGreater:
			condition = comparison > 0
		case operatorLessEqual:
			condition = comparison <= 0
		case operatorGreaterEqual:
			condition = comparison >= 0
		}
		var result uint64
		if condition {
			result = 1
		}
		if !f.writeInstructionScalar(inst, result) {
			return false, nil
		}
		f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
		return true, nil
	}
	switch inst.op {
	case preparedLoadGlobal:
		if !f.module.state.ready.Load() {
			return false, nil
		}
		return f.copyCellToOutput(f.module.globalCells[inst.globalIndex], false)
	case preparedTypeAssert:
		if !isRegisterScalar(inst.outputKind) || inst.scalarOutput < 0 {
			return false, nil
		}
		value, err := f.readOperand(inst.operands.Inputs[0])
		if err != nil {
			return true, err
		}
		if value.dynamicType.descriptor == nil || !sameConcreteTypeIdentity(value.dynamicType, inst.runtimeType) {
			return false, nil
		}
		f.writeInstructionScalar(inst, value.scalar)
		f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
		return true, nil
	case preparedLoadLocal:
		if inst.localIndex < 0 || inst.localIndex >= len(f.localCells) || !isRegisterScalar(inst.outputKind) {
			return false, nil
		}
		if inst.scalarOutput >= 0 && f.function.Storage != nil && f.function.Storage.scalarSlots[inst.localIndex] {
			f.writeInstructionScalar(inst, f.directScalars[inst.localIndex])
			f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
			return true, nil
		}
		cell := f.localCells[inst.localIndex]
		if cell.directOwner != f || !f.writeScalar(inst.operands.Outputs[0], f.directScalars[cell.directIndex], inst.outputKind) {
			return false, nil
		}
		f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
		return true, nil
	case preparedStoreLocal:
		if !isRegisterScalar(leftKind) || inst.localIndex < 0 || inst.localIndex >= len(f.function.LocalLayouts) || f.function.LocalLayouts[inst.localIndex].Primitive != leftKind {
			return false, nil
		}
		bits, ready := f.instructionScalar(inst, 0)
		if ready && inst.private {
			f.directScalars[inst.localIndex] = normalizeRegisterBits(bits, leftKind)
			f.slotInput, f.slotOutput = 0, 0
			return true, nil
		}
		if !ready || !f.writeScalar(ir.LocalOutput|uint32(inst.localIndex), bits, leftKind) {
			return false, nil
		}
		f.slotInput, f.slotOutput = 0, 0
		return true, nil
	case preparedZero, preparedUnary, preparedBinary, preparedConvert, preparedJumpIf:
	default:
		return false, nil
	}
	if leftKind == types.PrimitiveComplex64 || leftKind == types.PrimitiveComplex128 || inst.outputKind == types.PrimitiveComplex64 || inst.outputKind == types.PrimitiveComplex128 {
		return f.executeComplex(inst)
	}
	if !isRegisterScalar(leftKind) && inst.op != preparedZero {
		return false, nil
	}
	var left, right uint64
	var ok bool
	if inst.op != preparedZero {
		left, ok = f.instructionScalar(inst, 0)
		if !ok {
			return false, nil
		}
	}
	var result uint64
	switch inst.op {
	case preparedJumpIf:
		if leftKind != types.PrimitiveBool {
			return false, nil
		}
		if (left != 0) != inst.jump.Negate {
			f.pc = inst.jumpPC
		}
		f.slotInput = 0
		return true, nil
	case preparedZero:
		if !isRegisterScalar(inst.outputKind) {
			return false, nil
		}
	case preparedUnary:
		switch inst.operator {
		case operatorNot:
			if left == 0 {
				result = 1
			}
		case operatorAdd:
			result = left
		case operatorSub:
			if leftKind == types.PrimitiveFloat32 || leftKind == types.PrimitiveFloat64 {
				result = math.Float64bits(-math.Float64frombits(left))
			} else {
				result = -left
			}
		case operatorBitXor:
			result = ^left
		default:
			return false, nil
		}
	case preparedConvert:
		if !isRegisterScalar(inst.outputKind) {
			return false, nil
		}
		if (leftKind == types.PrimitiveBool) != (inst.outputKind == types.PrimitiveBool) {
			return false, nil
		}
		source, target := runtimeNumericByPrimitive[leftKind].info, runtimeNumericByPrimitive[inst.outputKind].info
		result = left
		if source.Kind == types.NumericFloat && target.Kind != types.NumericFloat {
			value := math.Float64frombits(left)
			if target.Kind == types.NumericUnsigned {
				result = uint64(value)
			} else {
				result = uint64(int64(value))
			}
		} else if target.Kind == types.NumericFloat && source.Kind != types.NumericFloat {
			value := float64(left)
			if source.Kind == types.NumericSigned {
				value = float64(int64(left))
			}
			result = math.Float64bits(value)
		}
	case preparedBinary:
		if !isRegisterScalar(rightKind) {
			return false, nil
		}
		right, ok = f.instructionScalar(inst, 1)
		if !ok {
			return false, nil
		}
		leftInfo, rightInfo := runtimeNumericByPrimitive[leftKind].info, runtimeNumericByPrimitive[rightKind].info
		switch {
		case leftKind == types.PrimitiveBool && rightKind == types.PrimitiveBool:
			var value bool
			switch inst.operator {
			case operatorEqual:
				value = left == right
			case operatorNotEqual:
				value = left != right
			case operatorAnd:
				value = left != 0 && right != 0
			case operatorOr:
				value = left != 0 || right != 0
			default:
				return false, nil
			}
			if value {
				result = 1
			}
		case leftInfo.Kind == types.NumericFloat && rightInfo.Kind == types.NumericFloat:
			l, r := math.Float64frombits(left), math.Float64frombits(right)
			var condition bool
			switch inst.operator {
			case operatorAdd:
				result = math.Float64bits(l + r)
			case operatorSub:
				result = math.Float64bits(l - r)
			case operatorMul:
				result = math.Float64bits(l * r)
			case operatorDiv:
				result = math.Float64bits(l / r)
			case operatorEqual:
				condition = l == r
			case operatorNotEqual:
				condition = l != r
			case operatorLess:
				condition = l < r
			case operatorGreater:
				condition = l > r
			case operatorLessEqual:
				condition = l <= r
			case operatorGreaterEqual:
				condition = l >= r
			default:
				return false, nil
			}
			if condition {
				result = 1
			}
		case (leftInfo.Kind == types.NumericSigned || leftInfo.Kind == types.NumericUnsigned) &&
			(rightInfo.Kind == types.NumericSigned || rightInfo.Kind == types.NumericUnsigned):
			lk, rk := vmScalarSigned, vmScalarSigned
			if leftInfo.Kind == types.NumericUnsigned {
				lk = vmScalarUnsigned
			}
			if rightInfo.Kind == types.NumericUnsigned {
				rk = vmScalarUnsigned
			}
			var kind vmScalarKind
			var err error
			result, kind, err = evalIntegerBits(inst.operator, lk, left, rk, right)
			if err != nil {
				return true, err
			}
			if kind == 0 {
				return false, nil
			}
		default:
			return false, nil
		}
	default:
		return false, nil
	}
	if !f.writeInstructionScalar(inst, result) {
		return false, nil
	}
	f.slotInput = 0
	f.slotOutput = len(inst.operands.Outputs)
	return true, nil
}

func (f *frame) complexOperand(operand ir.Operand, kind types.PrimitiveKind) (complex128, bool) {
	if kind != types.PrimitiveComplex64 && kind != types.PrimitiveComplex128 {
		bits, ok := f.scalarOperand(operand, kind)
		info := runtimeNumericByPrimitive[kind].info
		switch info.Kind {
		case types.NumericSigned:
			return complex(float64(int64(bits)), 0), ok
		case types.NumericUnsigned:
			return complex(float64(bits), 0), ok
		case types.NumericFloat:
			return complex(math.Float64frombits(bits), 0), ok
		}
		return 0, false
	}
	if operand.Kind == ir.OperandConstant {
		result := f.module.constantData[operand.Index].result.Load()
		if result != nil && result.err == nil {
			value, ok := result.value.Data.(complex128)
			return value, ok
		}
		return 0, false
	}
	_, raw, ok := f.operandStorage(operand)
	if !ok {
		return 0, false
	}
	if kind == types.PrimitiveComplex64 {
		return complex(float64(math.Float32frombits(binary.LittleEndian.Uint32(raw))), float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[4:])))), true
	}
	return complex(math.Float64frombits(binary.LittleEndian.Uint64(raw)), math.Float64frombits(binary.LittleEndian.Uint64(raw[8:]))), true
}

func (f *frame) executeComplex(inst *preparedInstruction) (bool, error) {
	var left, right, result complex128
	var ok bool
	if inst.op != preparedZero {
		left, ok = f.complexOperand(inst.operands.Inputs[0], inst.inputKinds[0])
		if !ok {
			return false, nil
		}
	}
	scalarResult, scalar := uint64(0), false
	switch inst.op {
	case preparedZero:
	case preparedConvert:
		result = left
	case preparedUnary:
		switch inst.operator {
		case operatorAdd:
			result = left
		case operatorSub:
			result = -left
		case operatorReal:
			scalarResult, scalar = math.Float64bits(real(left)), true
		case operatorImag:
			scalarResult, scalar = math.Float64bits(imag(left)), true
		default:
			return false, nil
		}
	case preparedBinary:
		right, ok = f.complexOperand(inst.operands.Inputs[1], inst.inputKinds[1])
		if !ok {
			return false, nil
		}
		switch inst.operator {
		case operatorComplex:
			result = complex(real(left), real(right))
		case operatorAdd:
			result = left + right
		case operatorSub:
			result = left - right
		case operatorMul:
			result = left * right
		case operatorDiv:
			result = left / right
		case operatorEqual, operatorNotEqual:
			scalar = true
			if (left == right) == (inst.operator == operatorEqual) {
				scalarResult = 1
			}
		default:
			return false, nil
		}
	default:
		return false, nil
	}
	target := inst.operands.Outputs[0]
	if scalar {
		if !f.writeInstructionScalar(inst, scalarResult) {
			return false, nil
		}
	} else {
		layout, raw, ready := f.outputStorage(target)
		if !ready {
			return false, nil
		}
		switch layout.Primitive {
		case types.PrimitiveComplex64:
			binary.LittleEndian.PutUint32(raw, math.Float32bits(float32(real(result))))
			binary.LittleEndian.PutUint32(raw[4:], math.Float32bits(float32(imag(result))))
		case types.PrimitiveComplex128:
			binary.LittleEndian.PutUint64(raw, math.Float64bits(real(result)))
			binary.LittleEndian.PutUint64(raw[8:], math.Float64bits(imag(result)))
		default:
			return false, nil
		}
		if target&ir.LocalOutput != 0 {
			f.markInlineLocalWritten(int(target &^ ir.LocalOutput))
		} else {
			f.setRawSlotValue(int(target), vmValue{})
			f.tempInitialized[target] = true
		}
	}
	f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
	return true, nil
}
