package runtime

import (
	"math"

	"github.com/d7z-team/mini-go/compiler/types"
)

// These are loader-private typed kernels, not public bytecode operations.
// They share physical lanes and result normalization with precise execution.
type scalarKernel uint8

const (
	kernelNone scalarKernel = iota
	kernelCopy
	kernelZero
	kernelAdd
	kernelSub
	kernelMul
	kernelAnd
	kernelOr
	kernelXor
	kernelClear
	kernelNeg
	kernelInvert
	kernelNot
	kernelEqual
	kernelNotEqual
	kernelSignedLess
	kernelSignedGreater
	kernelSignedLessEqual
	kernelSignedGreaterEqual
	kernelUnsignedLess
	kernelUnsignedGreater
	kernelUnsignedLessEqual
	kernelUnsignedGreaterEqual
	kernelFloatAdd
	kernelFloatSub
	kernelFloatMul
	kernelFloatDiv
	kernelFloatNeg
	kernelFloatEqual
	kernelFloatNotEqual
	kernelFloatLess
	kernelFloatGreater
	kernelFloatLessEqual
	kernelFloatGreaterEqual
	kernelSignedDiv
	kernelSignedMod
	kernelUnsignedDiv
	kernelUnsignedMod
)

func (inst *preparedInstruction) prepareKernel() {
	if !inst.private || inst.scalarOutput < 0 {
		return
	}
	if inst.op == preparedZero {
		inst.kernel = kernelZero
		return
	}
	if inst.scalarInputs[0].register == scalarUnprepared {
		return
	}
	switch inst.op {
	case preparedLoadLocal, preparedStoreLocal:
		inst.kernel = kernelCopy
	case preparedUnary:
		switch inst.operator {
		case operatorAdd:
			inst.kernel = kernelCopy
		case operatorNot:
			inst.kernel = kernelNot
		case operatorSub:
			inst.kernel = kernelNeg
			if inst.inputKinds[0] == types.PrimitiveFloat32 || inst.inputKinds[0] == types.PrimitiveFloat64 {
				inst.kernel = kernelFloatNeg
			}
		case operatorBitXor:
			inst.kernel = kernelInvert
		}
	case preparedBinary:
		if inst.scalarInputs[1].register == scalarUnprepared {
			return
		}
		kind := runtimeNumericByPrimitive[inst.inputKinds[0]].info.Kind
		if kind == types.NumericFloat {
			switch inst.operator {
			case operatorAdd:
				inst.kernel = kernelFloatAdd
			case operatorSub:
				inst.kernel = kernelFloatSub
			case operatorMul:
				inst.kernel = kernelFloatMul
			case operatorDiv:
				inst.kernel = kernelFloatDiv
			case operatorEqual:
				inst.kernel = kernelFloatEqual
			case operatorNotEqual:
				inst.kernel = kernelFloatNotEqual
			case operatorLess:
				inst.kernel = kernelFloatLess
			case operatorGreater:
				inst.kernel = kernelFloatGreater
			case operatorLessEqual:
				inst.kernel = kernelFloatLessEqual
			case operatorGreaterEqual:
				inst.kernel = kernelFloatGreaterEqual
			}
			return
		}
		// Mixed signedness uses the language kernel, which also handles its
		// comparison and shift rules. Equal-width integer lanes need no guard.
		if kind != runtimeNumericByPrimitive[inst.inputKinds[1]].info.Kind {
			return
		}
		switch inst.operator {
		case operatorAdd:
			inst.kernel = kernelAdd
		case operatorSub:
			inst.kernel = kernelSub
		case operatorMul:
			inst.kernel = kernelMul
		case operatorDiv, operatorMod:
			// A nonzero constant cannot raise a guest divide-by-zero panic.
			divisor := inst.scalarInputs[1]
			if divisor.register != scalarImmediate || divisor.bits == 0 {
				return
			}
			switch kind {
			case types.NumericSigned:
				inst.kernel = kernelSignedDiv
				if inst.operator == operatorMod {
					inst.kernel = kernelSignedMod
				}
			case types.NumericUnsigned:
				inst.kernel = kernelUnsignedDiv
				if inst.operator == operatorMod {
					inst.kernel = kernelUnsignedMod
				}
			}
		case operatorBitAnd, operatorAnd:
			inst.kernel = kernelAnd
		case operatorBitOr, operatorOr:
			inst.kernel = kernelOr
		case operatorBitXor:
			inst.kernel = kernelXor
		case operatorBitClear:
			inst.kernel = kernelClear
		case operatorEqual:
			inst.kernel = kernelEqual
		case operatorNotEqual:
			inst.kernel = kernelNotEqual
		case operatorLess:
			inst.kernel = kernelSignedLess
		case operatorGreater:
			inst.kernel = kernelSignedGreater
		case operatorLessEqual:
			inst.kernel = kernelSignedLessEqual
		case operatorGreaterEqual:
			inst.kernel = kernelSignedGreaterEqual
		}
		if kind == types.NumericUnsigned && inst.kernel >= kernelSignedLess && inst.kernel <= kernelSignedGreaterEqual {
			inst.kernel += kernelUnsignedLess - kernelSignedLess
		}
	}
}

func (f *frame) executeKernel(inst *preparedInstruction) {
	left, right := inst.scalarInputs[0].bits, inst.scalarInputs[1].bits
	if index := inst.scalarInputs[0].register; index >= 0 {
		left = f.registers[index]
	}
	if index := inst.scalarInputs[1].register; index >= 0 {
		right = f.registers[index]
	}
	result := evaluateScalarKernel(inst.kernel, left, right)
	f.writeInstructionScalar(inst, result)
	f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
}

func evaluateScalarKernel(kernel scalarKernel, left, right uint64) uint64 {
	var result uint64
	condition := false
	switch kernel {
	case kernelCopy:
		result = left
	case kernelZero:
	case kernelAdd:
		result = left + right
	case kernelSub:
		result = left - right
	case kernelMul:
		result = left * right
	case kernelSignedDiv:
		result = uint64(int64(left) / int64(right))
	case kernelSignedMod:
		result = uint64(int64(left) % int64(right))
	case kernelUnsignedDiv:
		result = left / right
	case kernelUnsignedMod:
		result = left % right
	case kernelAnd:
		result = left & right
	case kernelOr:
		result = left | right
	case kernelXor:
		result = left ^ right
	case kernelClear:
		result = left &^ right
	case kernelNeg:
		result = -left
	case kernelInvert:
		result = ^left
	case kernelNot:
		condition = left == 0
	case kernelEqual:
		condition = left == right
	case kernelNotEqual:
		condition = left != right
	case kernelSignedLess:
		condition = int64(left) < int64(right)
	case kernelSignedGreater:
		condition = int64(left) > int64(right)
	case kernelSignedLessEqual:
		condition = int64(left) <= int64(right)
	case kernelSignedGreaterEqual:
		condition = int64(left) >= int64(right)
	case kernelUnsignedLess:
		condition = left < right
	case kernelUnsignedGreater:
		condition = left > right
	case kernelUnsignedLessEqual:
		condition = left <= right
	case kernelUnsignedGreaterEqual:
		condition = left >= right
	case kernelFloatAdd:
		result = math.Float64bits(math.Float64frombits(left) + math.Float64frombits(right))
	case kernelFloatSub:
		result = math.Float64bits(math.Float64frombits(left) - math.Float64frombits(right))
	case kernelFloatMul:
		result = math.Float64bits(math.Float64frombits(left) * math.Float64frombits(right))
	case kernelFloatDiv:
		result = math.Float64bits(math.Float64frombits(left) / math.Float64frombits(right))
	case kernelFloatNeg:
		result = math.Float64bits(-math.Float64frombits(left))
	case kernelFloatEqual:
		condition = math.Float64frombits(left) == math.Float64frombits(right)
	case kernelFloatNotEqual:
		condition = math.Float64frombits(left) != math.Float64frombits(right)
	case kernelFloatLess:
		condition = math.Float64frombits(left) < math.Float64frombits(right)
	case kernelFloatGreater:
		condition = math.Float64frombits(left) > math.Float64frombits(right)
	case kernelFloatLessEqual:
		condition = math.Float64frombits(left) <= math.Float64frombits(right)
	case kernelFloatGreaterEqual:
		condition = math.Float64frombits(left) >= math.Float64frombits(right)
	}
	if condition {
		result = 1
	}
	return result
}
