package runtime

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// testMicroCode assembles mnemonic descriptors with explicit temporary inputs
// and outputs. Consumed inputs are released at the next instruction boundary.
func testMicroCode(typeNames []string, instructions []ir.Instruction, operands [][2][]uint32) *ir.MicroCode {
	if len(instructions) != len(operands) {
		panic("slot fixture instruction/operand count mismatch")
	}
	code := &ir.MicroCode{}
	for _, name := range typeNames {
		code.Types = append(code.Types, testType(name))
	}
	appendTestMicroCode(code, instructions, operands)
	return code
}

func appendTestMicroCode(code *ir.MicroCode, instructions []ir.Instruction, operands [][2][]uint32) {
	if len(instructions) != len(operands) {
		panic("slot fixture instruction/operand count mismatch")
	}
	for pc, instruction := range instructions {
		descriptor, err := code.Descriptors.Append(instruction.Payload)
		if err != nil {
			panic(err)
		}
		flow := ir.RegisterFlow{Outputs: operands[pc][1]}
		for _, slot := range operands[pc][0] {
			switch {
			case slot&0x80000000 != 0:
				flow.Inputs = append(flow.Inputs, ir.Operand{Kind: ir.OperandConstant, Index: slot & 0x3fffffff})
			case slot&0x40000000 != 0:
				flow.Release = append(flow.Release, slot&0x3fffffff)
			default:
				flow.Inputs = append(flow.Inputs, ir.Operand{Kind: ir.OperandSlot, Index: slot})
				flow.Release = append(flow.Release, slot)
			}
		}
		code.Instructions = append(code.Instructions, ir.MicroInstruction{Op: instruction.Op, Descriptor: descriptor, Operands: uint32(len(code.Operands)), Cost: 1})
		code.Operands = append(code.Operands, flow)
	}
}

func testConstantOperand(index uint32) uint32 { return 0x80000000 | index }
func testReleaseOperand(index uint32) uint32  { return 0x40000000 | index }

// insertTestDelay adds two charged operations per pair for scheduling tests.
func insertTestDelay(code *ir.MicroCode, pc, pairs int) {
	slot := uint32(len(code.Types))
	code.Types = append(code.Types, testType("Bool"))
	for i := range code.Descriptors.Jump {
		if code.Descriptors.Jump[i].Target >= uint32(pc) {
			code.Descriptors.Jump[i].Target += uint32(pairs * 2)
		}
	}
	tail := append([]ir.MicroInstruction(nil), code.Instructions[pc:]...)
	code.Instructions = code.Instructions[:pc]
	for range pairs {
		appendTestMicroCode(code, []ir.Instruction{{Op: ir.OpZero, Payload: testTypePayload("Bool")}, {Op: ir.OpJump, Payload: ir.JumpPayload{Target: uint32(len(code.Instructions) + 2)}}}, [][2][]uint32{{nil, {slot}}, {{testReleaseOperand(slot)}, nil}})
	}
	code.Instructions = append(code.Instructions, tail...)
}

// microcodeLoopArtifact executes four charged instructions per iteration and one
// return. It shares the same canonical program between budget tests and timing.
func microcodeLoopArtifact(t testing.TB, iterations int) ir.Artifact {
	t.Helper()
	integer := types.Builtin(types.PrimitiveInt)
	artifact := ir.NewArtifact("microcode/loop", "main")
	artifact.Constants = []ir.Constant{
		{ID: "one", Type: integer, Value: json.RawMessage(`1`)},
		{ID: "end", Type: integer, Value: json.RawMessage(strconv.Itoa(iterations))},
	}
	code := ir.MicroCode{Types: []types.TypeRef{integer, types.Builtin(types.PrimitiveBool)}, Operands: []ir.RegisterFlow{
		{Inputs: []ir.Operand{{Kind: ir.OperandLocal}, {Kind: ir.OperandConstant}}, Outputs: []uint32{0}},
		{Inputs: []ir.Operand{{Kind: ir.OperandSlot}}, Release: []uint32{0}},
		{Inputs: []ir.Operand{{Kind: ir.OperandLocal}, {Kind: ir.OperandConstant, Index: 1}}, Outputs: []uint32{1}},
		{Inputs: []ir.Operand{{Kind: ir.OperandSlot, Index: 1}}, Release: []uint32{1}},
		{Inputs: []ir.Operand{{Kind: ir.OperandLocal}}},
	}}
	for pc, instruction := range []ir.Instruction{
		{Op: ir.OpBinary, Payload: ir.OperatorPayload{Operator: "+"}},
		{Op: ir.OpStoreLocal, Payload: ir.LocalPayload{Local: "counter"}},
		{Op: ir.OpBinary, Payload: ir.OperatorPayload{Operator: "<"}},
		{Op: ir.OpJumpIf, Payload: ir.JumpPayload{Target: 0}},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
	} {
		descriptor, err := code.Descriptors.Append(instruction.Payload)
		if err != nil {
			t.Fatal(err)
		}
		code.Instructions = append(code.Instructions, ir.MicroInstruction{Op: instruction.Op, Descriptor: descriptor, Operands: uint32(pc), Cost: 1})
	}
	integerMode := uint16(types.PrimitiveInt)
	code.Instructions[0].Mode = integerMode | integerMode<<8
	code.Instructions[1].Mode = integerMode
	code.Instructions[2].Mode = integerMode | uint16(types.PrimitiveBool)<<8
	code.Instructions[3].Mode = uint16(types.PrimitiveBool)
	code.Instructions[4].Mode = integerMode
	code.Blocks = []ir.BasicBlock{
		{First: 0, Count: 4, Fallthrough: 1, Cost: 4},
		{First: 4, Count: 1, Fallthrough: ir.NoBlock, Cost: 1},
	}
	artifact.Functions = []ir.Function{{ID: "fn.entry", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Locals: []ir.Local{{ID: "counter", Type: integer}}, Code: &code}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.entry"}}
	return artifact
}
