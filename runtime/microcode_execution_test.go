package runtime

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestMicrocodeLoopRespectsPollAndInstanceBudgets(t *testing.T) {
	const iterations, work = 9, 37
	program := patchTestProgram(t, microcodeLoopArtifact(t, iterations), "microcode-loop")
	for _, limit := range []int64{UnlimitedSteps, 1, 3, 8, 15, work - 1, work, work + 1} {
		for quantum := 1; quantum <= 12; quantum++ {
			t.Run(fmt.Sprintf("limit=%d/quantum=%d", limit, quantum), func(t *testing.T) {
				instance, err := program.Instantiate(t.Context(), InstanceOptions{Limits: Limits{MaxSteps: limit}})
				if err != nil {
					t.Fatal(err)
				}
				cleanupTestInstance(t, instance)
				execution, err := instance.Start("run")
				if err != nil {
					t.Fatal(err)
				}
				total := 0
				for {
					state, steps, pollErr := execution.PollSteps(quantum)
					if steps < 0 || steps > quantum {
						t.Fatalf("poll executed %d of %d", steps, quantum)
					}
					total += steps
					if pollErr != nil {
						if limit < 0 || limit >= work || int64(total) != limit || !strings.Contains(pollErr.Error(), "step") {
							t.Fatalf("unexpected failure after %d steps: %v", total, pollErr)
						}
						break
					}
					if state == ExecutionCompleted {
						result, err := execution.Result()
						if err != nil {
							t.Fatal(err)
						}
						requireMicrocodeResult(t, result, HostInt("Int", iterations))
						if total != work {
							t.Fatalf("charged work %d, want %d", total, work)
						}
						break
					}
					if total > work {
						t.Fatal("loop failed to terminate")
					}
				}
			})
		}
	}
}

func TestSlotEntryReleasePreservesRetryInputs(t *testing.T) {
	f := frame{function: &loadedFunction{}, slotPC: -1, slotValues: []vmValue{newVMValue("String", "expired"), newVMValue("String", "live")}}
	inst := preparedInstruction{operands: &ir.RegisterFlow{ReleaseBefore: []uint32{0}}}
	f.beginMicroInstruction(1, &inst)
	if f.rawSlotValue(0) != (vmValue{}) {
		t.Fatal("block entry retained expired reference")
	}
	if f.rawSlotValue(1) != newVMValue("String", "live") {
		t.Fatal("block entry cleared live reference")
	}
	f.slotValues[0] = newVMValue("String", "pending result")
	f.beginMicroInstruction(1, &inst)
	if f.rawSlotValue(0) != newVMValue("String", "pending result") {
		t.Fatal("retry repeated entry release")
	}
}

func TestComplexConstantAndLocalCopiesPreserveComponents(t *testing.T) {
	artifact := ir.NewArtifact("register/complex-copy", "main")
	typ := types.Builtin(types.PrimitiveComplex128)
	artifact.Constants = []ir.Constant{{ID: "value", Type: typ, Value: json.RawMessage(`{"real":2,"imag":3}`)}}
	artifact.Functions = []ir.Function{{ID: "fn.entry", Signature: testSignature("function() Complex128"), Locals: []ir.Local{{ID: "value", Type: typ}}, Code: testMicroCode([]string{"Complex128"}, []ir.Instruction{
		{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Complex128")}},
		{Op: ir.OpStoreLocal, Payload: ir.LocalPayload{Local: "value"}},
		{Op: ir.OpLoadLocal, Payload: ir.LocalPayload{Local: "value"}},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
	}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {{0}, nil}, {nil, {0}}, {{0}, nil}})}}
	instance, err := patchTestProgram(t, artifact, "complex-copy").Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	for {
		state, steps, err := execution.PollSteps(1)
		if err != nil {
			t.Fatal(err)
		}
		if steps > 1 {
			t.Fatalf("one-step poll charged %d", steps)
		}
		if state == ExecutionCompleted {
			break
		}
	}
	result, err := execution.Result()
	if err != nil {
		t.Fatal(err)
	}
	requireMicrocodeResult(t, result, HostComplex128(complex(2, 3)))
}

func TestNumericConversionReportsBooleanOperand(t *testing.T) {
	artifact := ir.NewArtifact("register/invalid-conversion", "main")
	artifact.Constants = []ir.Constant{{ID: "value", Type: types.Builtin(types.PrimitiveBool), Value: json.RawMessage(`true`)}}
	artifact.Functions = []ir.Function{{ID: "fn.entry", Signature: testSignature("function() Int"), Code: testMicroCode([]string{"Bool", "Int"}, []ir.Instruction{
		{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Bool")}},
		{Op: ir.OpConvert, Payload: ir.TypePayload{Type: types.Builtin(types.PrimitiveInt)}},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
	}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {{0}, {1}}, {{1}, nil}})}}
	instance, err := patchTestProgram(t, artifact, "invalid-conversion").Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	if _, err := instance.Call(t.Context(), "run"); err == nil || !strings.Contains(err.Error(), "cannot convert Bool to Int") {
		t.Fatalf("boolean conversion diagnostic = %v", err)
	}
}

func TestDirectLocalOutputLoopCommitsWithinOneStep(t *testing.T) {
	artifact := microcodeLoopArtifact(t, 9)
	code := artifact.Functions[0].Code
	code.Operands[0].Outputs[0] = ir.LocalOutput
	code.Instructions = append(code.Instructions[:1], code.Instructions[2:]...)
	// The eliminated store's temporary is never produced or observed.
	code.Types = code.Types[1:]
	code.Operands[2].Outputs[0] = 0
	code.Operands[3].Inputs[0].Index = 0
	code.Operands[3].Release[0] = 0
	code.Operands[1] = ir.RegisterFlow{}
	code.Blocks = []ir.BasicBlock{
		{First: 0, Count: 3, Fallthrough: 1, Cost: 3},
		{First: 3, Count: 1, Fallthrough: ir.NoBlock, Cost: 1},
	}
	program := patchTestProgram(t, artifact, "direct-local-loop")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	for {
		state, count, err := execution.PollSteps(1)
		if err != nil {
			t.Fatal(err)
		}
		if count < 0 || count > 1 {
			t.Fatalf("one-step poll executed %d", count)
		}
		steps += count
		if state == ExecutionCompleted {
			break
		}
		if steps > 28 {
			t.Fatal("loop failed to terminate")
		}
	}
	result, err := execution.Result()
	if err != nil {
		t.Fatal(err)
	}
	requireMicrocodeResult(t, result, HostInt("Int", 9))
	if steps != 28 {
		t.Fatalf("charged %d steps, want 28", steps)
	}
}

func TestPrivateRunResumesAtCurrentInstructionAfterPartialPoll(t *testing.T) {
	artifact := microcodeLoopArtifact(t, 3)
	code := artifact.Functions[0].Code
	// Split the charge of an arithmetic instruction across exact poll grants.
	code.Instructions[1].Cost = 3
	code.Blocks[0].Cost += 2
	instance, err := patchTestProgram(t, artifact, "fast-resume").Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for {
		state, executed, pollErr := execution.PollSteps(2)
		if pollErr != nil {
			t.Fatal(pollErr)
		}
		total += executed
		if state == ExecutionCompleted {
			break
		}
		if total > 19 {
			t.Fatal("loop failed to terminate")
		}
	}
	result, err := execution.Result()
	if err != nil {
		t.Fatal(err)
	}
	requireMicrocodeResult(t, result, HostInt("Int", 3))
	if total != 19 {
		t.Fatalf("charged %d logical steps, want 19", total)
	}
}

func TestDirectPointerInputsPreservePointeeAndLazyNil(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	pointer := types.TypeRef{Kind: types.Pointer, Node: "pointer"}
	for _, nilResult := range []bool{false, true} {
		artifact := ir.NewArtifact("slot/pointer", "main")
		artifact.TypeTable.Nodes = []types.TypeNode{{ID: "pointer", Kind: types.Pointer, Elem: integer}}
		artifact.Constants = []ir.Constant{{ID: "initial", Type: integer, Value: json.RawMessage(`41`)}, {ID: "updated", Type: integer, Value: json.RawMessage(`42`)}}
		code := ir.MicroCode{Types: []types.TypeRef{pointer, integer}}
		instructions := []ir.Instruction{
			{Op: ir.OpStoreLocal, Payload: ir.LocalPayload{Local: "value"}},
			{Op: ir.OpAddressOf, Payload: ir.AddressPayload{Kind: "local", Local: "value"}},
			{Op: ir.OpStoreLocal, Payload: ir.LocalPayload{Local: "pointer"}},
			{Op: ir.OpStoreIndirect},
			{Op: ir.OpLoadIndirect},
			{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
		}
		code.Operands = []ir.RegisterFlow{
			{Inputs: []ir.Operand{{Kind: ir.OperandConstant}}},
			{Outputs: []uint32{0}},
			{Inputs: []ir.Operand{{Kind: ir.OperandSlot}}, Release: []uint32{0}},
			{Inputs: []ir.Operand{{Kind: ir.OperandLocal, Index: 1}, {Kind: ir.OperandConstant, Index: 1}}},
			{Inputs: []ir.Operand{{Kind: ir.OperandLocal, Index: 1}}, Outputs: []uint32{1}},
			{Inputs: []ir.Operand{{Kind: ir.OperandSlot, Index: 1}}, Release: []uint32{1}},
		}
		resultType := integer
		if nilResult {
			resultType = pointer
			instructions = instructions[len(instructions)-1:]
			code.Operands = []ir.RegisterFlow{{Inputs: []ir.Operand{{Kind: ir.OperandLocal, Index: 1}}}}
		}
		for pc, instruction := range instructions {
			descriptor, err := code.Descriptors.Append(instruction.Payload)
			if err != nil {
				t.Fatal(err)
			}
			code.Instructions = append(code.Instructions, ir.MicroInstruction{Op: instruction.Op, Descriptor: descriptor, Operands: uint32(pc)})
		}
		artifact.Functions = []ir.Function{{ID: "fn.entry", Signature: types.FunctionSignature{Results: []types.TypeRef{resultType}}, Locals: []ir.Local{{ID: "value", Type: integer}, {ID: "pointer", Type: pointer}}, Code: &code}}
		program := patchTestProgram(t, artifact, "slot-pointer")
		for _, quantum := range []int{1, 2, 8} {
			instance, err := program.Instantiate(t.Context(), InstanceOptions{})
			if err != nil {
				t.Fatal(err)
			}
			cleanupTestInstance(t, instance)
			execution, err := instance.Start("run")
			if err != nil {
				t.Fatal(err)
			}
			total := 0
			for {
				state, steps, err := execution.PollSteps(quantum)
				if err != nil {
					t.Fatal(err)
				}
				total += steps
				if steps > quantum || total > len(instructions) {
					t.Fatalf("unexpected budget: %d/%d", steps, total)
				}
				if state == ExecutionCompleted {
					break
				}
			}
			result, err := execution.Result()
			if err != nil {
				t.Fatal(err)
			}
			if total != len(instructions) {
				t.Fatalf("charged %d steps, want %d", total, len(instructions))
			}
			if nilResult {
				if len(result.Values) != 1 || result.Values[0].Kind() != HostNilKind {
					t.Fatalf("pointer zero: %+v", result.Values)
				}
			} else {
				requireMicrocodeResult(t, result, HostInt("Int", 42))
			}
		}
	}
}

func TestMicrocodeExecutionRetainsCallDestinationsAcrossPollBudgets(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	artifact := ir.NewArtifact("slot/calls", "main")
	artifact.Constants = []ir.Constant{{ID: "forty", Type: integer, Value: json.RawMessage("40")}, {ID: "two", Type: integer, Value: json.RawMessage("2")}}
	main := ir.MicroCode{Types: []types.TypeRef{integer, integer}}
	child := ir.MicroCode{Types: []types.TypeRef{integer}}
	emit := func(code *ir.MicroCode, op ir.Opcode, payload ir.Payload, inputs []ir.Operand, outputs, release []uint32) {
		index, err := code.Descriptors.Append(payload)
		if err != nil {
			t.Fatal(err)
		}
		code.Instructions = append(code.Instructions, ir.MicroInstruction{Op: op, Descriptor: index, Operands: uint32(len(code.Operands))})
		code.Operands = append(code.Operands, ir.RegisterFlow{Inputs: inputs, Outputs: outputs, Release: release})
	}
	emit(&main, ir.OpCallDirect, ir.CallPayload{Function: "fn.child", ArgCount: 1, ResultCount: 1}, []ir.Operand{{Kind: ir.OperandConstant, Index: 1}}, []uint32{0}, nil)
	emit(&main, ir.OpBinary, ir.OperatorPayload{Operator: "+"}, []ir.Operand{{Kind: ir.OperandConstant, Index: 0}, {Kind: ir.OperandSlot, Index: 0}}, []uint32{1}, []uint32{0})
	emit(&main, ir.OpReturn, ir.ReturnPayload{ResultCount: 1}, []ir.Operand{{Kind: ir.OperandSlot, Index: 1}}, nil, []uint32{1})
	emit(&child, ir.OpLoadLocal, ir.LocalPayload{Local: "argument"}, nil, []uint32{0}, nil)
	emit(&child, ir.OpReturn, ir.ReturnPayload{ResultCount: 1}, []ir.Operand{{Kind: ir.OperandSlot, Index: 0}}, nil, []uint32{0})
	artifact.Functions = []ir.Function{
		{ID: "fn.entry", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Code: &main},
		{ID: "fn.child", Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}}, Locals: []ir.Local{{ID: "argument", Type: integer}}, Code: &child},
	}
	for _, quantum := range []int{1, 2, 64} {
		instance, err := patchTestProgram(t, artifact, "slot-calls").Instantiate(t.Context(), InstanceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		execution, err := instance.Start("run")
		if err != nil {
			t.Fatal(err)
		}
		steps := 0
		for {
			state, executed, err := execution.PollSteps(quantum)
			if err != nil {
				t.Fatal(err)
			}
			if executed > quantum {
				t.Fatalf("executed %d, budget %d", executed, quantum)
			}
			steps += executed
			if state == ExecutionCompleted {
				break
			}
			if steps > 10 {
				t.Fatal("call failed to complete")
			}
		}
		result, err := execution.Result()
		if err != nil {
			t.Fatal(err)
		}
		requireMicrocodeResult(t, result, HostInt("Int", 42))
		if steps != 5 {
			t.Fatalf("charged work = %d, want 5", steps)
		}
		if err := instance.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func requireMicrocodeResult(t *testing.T, result RunResult, want HostValue) {
	t.Helper()
	if !reflect.DeepEqual(result.Values, []HostValue{want}) {
		t.Fatalf("result = %+v, want %+v", result.Values, want)
	}
}
