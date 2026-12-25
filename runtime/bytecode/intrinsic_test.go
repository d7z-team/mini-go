package bytecode

import "testing"

func TestOperationContractOwnsOperandTypes(t *testing.T) {
	descriptor, ok := Intrinsic("reflect.type_of")
	if !ok {
		t.Fatal("missing type_of descriptor")
	}
	inst := Instruction{Op: OpReflect, Payload: ReflectPayload{Op: descriptor.Reflect}}
	first, ok := inst.OperationContract()
	if !ok {
		t.Fatal("missing type_of contract")
	}
	first.Inputs[0], first.Outputs[0] = "Bool", "Bool"
	next, ok := Intrinsic(first.ID)
	if !ok || next.Inputs[0] != "Any" || next.Outputs[0] != "reflect.Type" {
		t.Fatalf("editing a lookup changed the instruction catalogue: %v -> %v", next.Inputs, next.Outputs)
	}
}
