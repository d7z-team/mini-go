package runtime

import (
	"errors"
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func FuzzScalarKernels(f *testing.F) {
	f.Add(byte(types.PrimitiveInt8), byte(operatorAdd), uint64(127), uint64(1))
	f.Add(byte(types.PrimitiveInt8), byte(operatorDiv), uint64(128), uint64(255))
	f.Add(byte(types.PrimitiveInt64), byte(operatorDiv), uint64(1)<<63, ^uint64(0))
	f.Add(byte(types.PrimitiveInt), byte(operatorMod), ^uint64(9), uint64(3))
	f.Add(byte(types.PrimitiveUint64), byte(operatorDiv), ^uint64(0), uint64(3))
	f.Add(byte(types.PrimitiveUint64), byte(operatorMod), ^uint64(0), uint64(1)<<63)
	f.Add(byte(types.PrimitiveUint8), byte(operatorMod), uint64(42), uint64(256))
	f.Add(byte(types.PrimitiveUint64), byte(operatorGreater), ^uint64(0), uint64(1))
	f.Add(byte(types.PrimitiveFloat64), byte(operatorNotEqual), uint64(0x7ff8000000000000), uint64(0x8000000000000000))
	f.Add(byte(types.PrimitiveBool), byte(operatorOr), uint64(0), uint64(1))
	f.Fuzz(func(t *testing.T, primitive, operation byte, left, right uint64) {
		kind := types.PrimitiveKind(primitive % byte(types.PrimitiveFloat64+1))
		if kind == types.PrimitiveInvalid || kind == types.PrimitiveString {
			return
		}
		op := preparedOperator(operation % byte(operatorOr+1))
		if kind == types.PrimitiveBool && op != operatorEqual && op != operatorNotEqual && op != operatorAnd && op != operatorOr {
			return
		}
		if kind != types.PrimitiveBool && (op == operatorAnd || op == operatorOr) {
			return
		}
		output := kind
		if op >= operatorEqual && op <= operatorOr {
			output = types.PrimitiveBool
		}
		inst := preparedInstruction{
			op: preparedBinary, operator: op, private: true,
			inputKinds: [3]types.PrimitiveKind{kind, kind}, outputKind: output,
			operands:                &ir.RegisterFlow{Inputs: []ir.Operand{{Kind: ir.OperandSlot, Index: 0}, {Kind: ir.OperandSlot, Index: 1}}, Outputs: []uint32{2}},
			preparedInstructionData: &preparedInstructionData{scalarInputs: [2]preparedScalarOperand{{register: 0}, {register: 1}}, scalarOutput: 2},
		}
		left, right = normalizeRegisterBits(left, kind), normalizeRegisterBits(right, kind)
		if kind == types.PrimitiveBool {
			left &= 1
			right &= 1
		}
		numeric := runtimeNumericByPrimitive[kind].info.Kind
		integerDivision := (op == operatorDiv || op == operatorMod) && (numeric == types.NumericSigned || numeric == types.NumericUnsigned)
		if integerDivision {
			inst.operands.Inputs[1] = ir.Operand{Kind: ir.OperandConstant}
			inst.scalarInputs[1] = preparedScalarOperand{register: scalarImmediate, bits: right}
		}
		inst.prepareKernel()
		if integerDivision && right == 0 {
			callFrame := frame{function: &loadedFunction{}, registers: []uint64{left, right, 0}}
			if handled, err := callFrame.executeScalar(&inst); !handled || !errors.Is(err, errIntegerDivide) {
				t.Fatalf("kind=%d operator=%s: zero divisor returned %v", kind, op, err)
			}
			return
		}
		if inst.kernel == kernelNone {
			if integerDivision {
				t.Fatalf("kind=%d operator=%s: expected a kernel for nonzero divisor %x", kind, op, right)
			}
			return
		}
		var want uint64
		for _, fast := range []bool{false, true} {
			callFrame := frame{function: &loadedFunction{}, registers: []uint64{left, right, 0}}
			instruction := inst
			if !fast {
				instruction.kernel = kernelNone
			}
			handled, err := callFrame.executeScalar(&instruction)
			if err != nil || !handled {
				t.Fatalf("kind=%d operator=%s: handled=%t error=%v", kind, op, handled, err)
			}
			got := callFrame.registers[2]
			if fast && got != want {
				t.Fatalf("kind=%d operator=%s left=%x right=%x: kernel=%x precise=%x", kind, op, left, right, got, want)
			}
			want = got
		}
	})
}
