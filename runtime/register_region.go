package runtime

import "github.com/d7z-team/mini-go/compiler/types"

// preparedOperation is the execution representation. Descriptors, register
// liveness and diagnostics stay in Instructions and are consulted at boundaries.
// Negative inputs select a function-local constant; nonnegative inputs are
// physical scalar bank positions. Every operation retains its logical PC.
type preparedOperation struct {
	left, right    int32
	output         int32
	target         int32
	cost           uint32
	kernel         scalarKernel
	primitive      types.PrimitiveKind
	kind           regionOperation
	negate         bool
	scalarReleases bool
	normalize      bool
	branchCost     uint32
}

type regionOperation uint8

const (
	regionBoundary regionOperation = iota
	regionScalar
	regionJump
	regionBranch
	regionValueSwitch
	regionPosition
	regionPrecise
	regionCapability
)

func (fn *loadedFunction) prepareOperations() {
	fn.ScalarConstants = fn.ScalarConstants[:0]
	fn.preparePositions()
	fn.Operations = make([]preparedOperation, len(fn.Instructions))
	constants := make(map[uint64]int32)
	input := func(operand preparedScalarOperand) int32 {
		if operand.register >= 0 {
			return operand.register
		}
		index, exists := constants[operand.bits]
		if !exists {
			index = int32(len(fn.ScalarConstants))
			constants[operand.bits] = index
			fn.ScalarConstants = append(fn.ScalarConstants, operand.bits)
		}
		return ^index
	}
	for pc := range fn.Instructions {
		inst := &fn.Instructions[pc]
		op := &fn.Operations[pc]
		if !inst.private {
			continue
		}
		op.cost = max(1, inst.logicalCost)
		op.scalarReleases = inst.scalarReleases
		op.kind = regionPrecise
		if inst.scalarReleases {
			switch {
			case inst.op == preparedHasOps && inst.scalarOutput >= 0:
				op.kind, op.output = regionCapability, inst.scalarOutput
			case inst.kernel != kernelNone:
				op.kind, op.kernel, op.primitive = regionScalar, inst.kernel, inst.outputKind
				op.left, op.right, op.output = input(inst.scalarInputs[0]), input(inst.scalarInputs[1]), inst.scalarOutput
				switch inst.outputKind {
				case types.PrimitiveInt8, types.PrimitiveInt16, types.PrimitiveInt32, types.PrimitiveUint8, types.PrimitiveUint16, types.PrimitiveUint32, types.PrimitiveFloat32:
					op.normalize = true
				}
			case inst.op == preparedJump:
				op.kind, op.target = regionJump, int32(inst.jumpPC)
			case inst.op == preparedJumpIf && inst.scalarInputs[0].register != scalarUnprepared:
				op.kind, op.left, op.target, op.negate = regionBranch, input(inst.scalarInputs[0]), int32(inst.jumpPC), inst.jump.Negate
			case inst.op == preparedSwitchValue && inst.scalarInputs[0].register != scalarUnprepared:
				op.kind, op.left = regionValueSwitch, input(inst.scalarInputs[0])
			case inst.op == preparedLoadIndex || inst.op == preparedLen || inst.op == preparedCap || inst.op == preparedLoadField ||
				inst.op == preparedGetPath || inst.op == preparedStringDecodeRune:
				op.kind = regionPosition
			}
		}
	}
	for pc := 0; pc+1 < len(fn.Operations); pc++ {
		op, branch := &fn.Operations[pc], &fn.Operations[pc+1]
		if (op.kind == regionScalar && op.primitive == types.PrimitiveBool || op.kind == regionCapability) &&
			branch.kind == regionBranch && branch.left == op.output &&
			op.scalarReleases && branch.scalarReleases {
			op.branchCost, op.target, op.negate = branch.cost, branch.target, branch.negate
		}
	}
}

// executeRegion crosses private branches within a bounded logical allowance.
// It returns before an operation whose complete cost is unavailable, so the
// ordinary path can consume its exact partial cost without executing it early.
func (f *frame) executeRegion(allowance uint32, reads *privateReadLease) (charged uint32, failurePC int, failure error) {
	pc := f.pc
	operations, registers, constants := f.function.Operations, f.registers, f.function.ScalarConstants
	last := -1
	release := true
	for count := 0; count < 64 && pc >= 0 && pc < len(operations); count++ {
		op := &operations[pc]
		if op.kind == regionBoundary {
			break
		}
		if op.cost > allowance-charged {
			break
		}
		charged += op.cost
		if release || op.kind == regionPrecise {
			f.beginMicroInstruction(pc, &f.function.Instructions[pc])
		}
		release = !op.scalarReleases
		last, failurePC = pc, pc
		pc++
		switch op.kind {
		case regionScalar, regionCapability:
			var left, right uint64
			if op.left >= 0 {
				left = registers[op.left]
			} else {
				left = constants[^op.left]
			}
			if op.right >= 0 {
				right = registers[op.right]
			} else {
				right = constants[^op.right]
			}
			var result uint64
			if op.kind == regionCapability {
				if f.revision.availableOps[f.function.Instructions[pc-1].queryID] {
					result = 1
				}
			} else {
				result = evaluateScalarKernel(op.kernel, left, right)
			}
			if op.normalize {
				result = normalizeRegisterBits(result, op.primitive)
			}
			registers[op.output] = result
			if op.branchCost != 0 && count < 63 && op.branchCost <= allowance-charged {
				charged += op.branchCost
				last, failurePC = pc, pc
				pc++
				count++
				if (result != 0) != op.negate {
					pc = int(op.target)
				}
			}
		case regionJump:
			pc = int(op.target)
		case regionBranch:
			var value uint64
			if op.left >= 0 {
				value = registers[op.left]
			} else {
				value = constants[^op.left]
			}
			if (value != 0) != op.negate {
				pc = int(op.target)
			}
		case regionValueSwitch:
			var value uint64
			if op.left >= 0 {
				value = registers[op.left]
			} else {
				value = constants[^op.left]
			}
			pc = f.function.Instructions[pc-1].valueSwitch.numericTarget(value)
		case regionPosition, regionPrecise:
			inst := &f.function.Instructions[pc-1]
			f.pc = pc
			var handled bool
			if op.kind == regionPosition {
				handled, failure = f.executePosition(inst, reads)
			} else {
				handled, failure = f.executeScalar(inst)
			}
			if !handled && failure == nil {
				// No state was changed. Let the ordinary instruction path handle
				// the representation that the private operation could not consume.
				charged -= op.cost
				pc--
				f.pc = pc
				return charged, failurePC, nil
			}
			pc = f.pc
		}
		if failure != nil {
			break
		}
	}
	f.pc = pc
	if last >= 0 {
		inst := &f.function.Instructions[last]
		f.slotPC, f.slotOperands, f.slotScalarReleases = last, inst.operands, inst.scalarReleases
		f.slotInput, f.slotOutput = 0, len(inst.operands.Outputs)
	}
	return charged, failurePC, failure
}
