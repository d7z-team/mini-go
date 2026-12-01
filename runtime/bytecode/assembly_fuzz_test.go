package bytecode

import "testing"

// Mutate a guard between the query and its use. The independent oracle tries
// both values of a replacement predicate while the demanded operation is absent.
func FuzzAssemblyGuard(f *testing.F) {
	f.Add([]byte{0, 1, 1}, true, false)
	f.Add([]byte{3, 2}, false, false)
	f.Add([]byte{2, 1}, true, true)
	f.Fuzz(func(t *testing.T, ops []byte, negate, declared bool) {
		if len(ops) > 64 {
			return
		}
		code := &MicroCode{}
		add := func(op Opcode, p Payload, in []Operand, out ...uint32) {
			desc, err := code.Descriptors.Append(p)
			if err != nil {
				t.Fatal(err)
			}
			code.Instructions = append(code.Instructions, MicroInstruction{Op: op, Descriptor: desc, Operands: uint32(len(code.Operands)), Cost: 1})
			code.Operands = append(code.Operands, RegisterFlow{Inputs: in, Outputs: out})
		}
		next := uint32(0)
		add(OpHasOps, OpSetPayload{Ops: []string{"find_byte"}}, nil, next)
		inputs := func() []Operand { return []Operand{{Kind: OperandSlot, Index: next}} }
		// With find_byte absent, the predicate initially can only be false.
		possible := [2]bool{true, false}
		for _, raw := range ops {
			previous := inputs()
			next++
			switch raw % 4 {
			case 0:
				add(OpStoreLocal, LocalPayload{Local: "temp"}, previous)
				add(OpLoadLocal, LocalPayload{Local: "temp"}, nil, next)
			case 1:
				possible[0], possible[1] = possible[1], possible[0]
				add(OpUnary, OperatorPayload{Operator: "!"}, previous, next)
			case 2:
				possible = [2]bool{true, true}
				add(OpLoadLocal, LocalPayload{Local: "input"}, nil, next)
			case 3:
				possible = [2]bool{true, false}
				add(OpHasOps, OpSetPayload{Ops: []string{"find_byte", "sha256_compress"}}, nil, next)
			}
		}
		add(OpJumpIf, JumpPayload{Label: "end", Negate: negate}, inputs())
		demand := len(code.Instructions)
		add(OpFindByte, nil, nil)
		add(OpLabel, LabelPayload{Label: "end"}, nil)
		add(OpReturn, ReturnPayload{}, nil)
		need := optionalBit(OpFindByte)
		entry := Extensions{}
		if declared {
			entry = need
		}
		fn := Function{Code: code, Locals: []Local{{ID: "temp"}, {ID: "input"}}}
		err := verifyCapabilityFlow(&fn, entry, map[int]Extensions{demand: need})
		reaches := possible[0]
		if negate {
			reaches = possible[1]
		}
		if (err == nil) != (declared || !reaches) {
			t.Fatalf("guard %v, negate %t, declared %t: %v", ops, negate, declared, err)
		}
	})
}
