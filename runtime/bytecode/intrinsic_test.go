package bytecode

import "testing"

func TestOperationContractOwnsOperandTypes(t *testing.T) {
	inst := Instruction{Op: OpFindByte}
	first, ok := inst.OperationContract()
	if !ok {
		t.Fatal("missing byte search contract")
	}
	first.Inputs[0], first.Outputs[0] = "Bool", "Bool"
	next, ok := Intrinsic(first.ID)
	if !ok || next.Inputs[0] != "String" || next.Outputs[0] != "Int" {
		t.Fatalf("editing a lookup changed the instruction catalogue: %v -> %v", next.Inputs, next.Outputs)
	}
}
