package bytecode

// testMicroCode supplies the complete operand flow; it does not infer a stack.
func testMicroCode(typeNames []string, instructions []Instruction, operands [][2][]uint32) *MicroCode {
	if len(instructions) != len(operands) {
		panic("slot fixture instruction/operand count mismatch")
	}
	code := &MicroCode{}
	for _, name := range typeNames {
		code.Types = append(code.Types, testType(name))
	}
	for pc, instruction := range instructions {
		descriptor, err := code.Descriptors.Append(instruction.Payload)
		if err != nil {
			panic(err)
		}
		flow := RegisterFlow{Outputs: operands[pc][1]}
		for _, slot := range operands[pc][0] {
			switch {
			case slot&0x80000000 != 0:
				flow.Inputs = append(flow.Inputs, Operand{Kind: OperandConstant, Index: slot & 0x3fffffff})
			case slot&0x40000000 != 0:
				flow.Release = append(flow.Release, slot&0x3fffffff)
			default:
				flow.Inputs = append(flow.Inputs, Operand{Kind: OperandSlot, Index: slot})
				flow.Release = append(flow.Release, slot)
			}
		}
		code.Instructions = append(code.Instructions, MicroInstruction{Op: instruction.Op, Descriptor: descriptor, Operands: uint32(pc), Cost: 1})
		code.Operands = append(code.Operands, flow)
	}
	return code
}

func testConstantOperand(index uint32) uint32 { return 0x80000000 | index }
func testReleaseOperand(index uint32) uint32  { return 0x40000000 | index }
