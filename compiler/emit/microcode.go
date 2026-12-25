package emit

import (
	"fmt"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// finalizeMicrocode records the static scalar lane and builds executable-PC
// blocks once. Backends consume this proof instead of reconstructing CFG and
// primitive type information in their dispatch loops.
func finalizeMicrocode(code *ir.MicroCode, function *hir.Function, constants []ir.Constant, table *types.TypeTable, prepared ...*ir.ControlFlow) error {
	for pc := range code.Instructions {
		instruction := &code.Instructions[pc]
		if instruction.Op == ir.OpExtension {
			instruction.Cost = 1
			continue
		}
		operands := code.Operands[instruction.Operands]
		var inputType, outputType types.TypeRef
		if len(operands.Inputs) != 0 {
			var ok bool
			inputType, ok = slotOperandType(code, function, constants, operands.Inputs[0])
			if !ok {
				return fmt.Errorf("instruction %d: unresolved input type", pc)
			}
		}
		if len(operands.Outputs) != 0 {
			output := operands.Outputs[0]
			if output&ir.LocalOutput != 0 {
				outputType = function.Locals[output&^ir.LocalOutput].Type
			} else {
				outputType = code.Types[output]
			}
		}
		if inputType.Valid() {
			if primitive, ok := types.View(table, inputType).Primitive(); ok {
				instruction.Mode = uint16(primitive) & 0xff
			}
		}
		if outputType.Valid() {
			if primitive, ok := types.View(table, outputType).Primitive(); ok {
				instruction.Mode |= uint16(primitive) << 8
			}
		}
		instruction.Cost = instruction.LogicalCost()
	}

	var flow *ir.ControlFlow
	if len(prepared) != 0 {
		flow = prepared[0]
	} else {
		var err error
		flow, err = ir.AnalyzeControlFlow(code)
		if err != nil {
			return err
		}
	}
	code.Blocks = flow.ExecutableBlocks(code)
	return nil
}

func slotOperandType(code *ir.MicroCode, function *hir.Function, constants []ir.Constant, operand ir.Operand) (types.TypeRef, bool) {
	switch operand.Kind {
	case ir.OperandSlot:
		if int(operand.Index) >= len(code.Types) {
			return types.TypeRef{}, false
		}
		return code.Types[operand.Index], true
	case ir.OperandLocal:
		if int(operand.Index) >= len(function.Locals) {
			return types.TypeRef{}, false
		}
		return function.Locals[operand.Index].Type, true
	case ir.OperandConstant:
		if int(operand.Index) >= len(constants) {
			return types.TypeRef{}, false
		}
		return constants[operand.Index].Type, true
	default:
		return types.TypeRef{}, false
	}
}
