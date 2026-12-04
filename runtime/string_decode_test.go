package runtime

import (
	"encoding/json"
	"strconv"
	"testing"
	"unicode/utf8"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func FuzzStringDecodeRune(f *testing.F) {
	f.Add([]byte("Aé世"), uint8(1), true)
	f.Add([]byte{0xff, 0x80, 'a'}, uint8(0), false)
	f.Add([]byte{}, uint8(0), true)
	f.Fuzz(func(t *testing.T, data []byte, offset uint8, local bool) {
		if len(data) > 64 {
			return
		}
		index := int(offset) % (len(data) + 1)
		artifact := ir.NewArtifact("decode/rune", "main")
		artifact.Constants = []ir.Constant{
			{ID: "text", Type: testType("String"), Value: ir.EncodeStringConstant(string(data))},
			{ID: "index", Type: testType("Int"), Value: json.RawMessage(strconv.Itoa(index))},
		}
		code := testMicroCode([]string{"String", "Int32", "Int"}, []ir.Instruction{
			{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}},
			{Op: ir.OpStringDecodeRune},
			{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 2}},
		}, [][2][]uint32{{{testConstantOperand(0)}, {0}}, {{0, testConstantOperand(1)}, {1, 2}}, {{1, 2}, nil}})
		fn := ir.Function{ID: "fn.entry", Signature: testSignature("function() tuple(Int32, Int)"), Code: code}
		if local {
			fn.Locals = []ir.Local{{ID: "rune", Type: testType("Int32")}, {ID: "next", Type: testType("Int")}}
			code.Operands[1].Outputs = []uint32{ir.LocalOutput, ir.LocalOutput | 1}
			code.Operands[2] = ir.RegisterFlow{Inputs: []ir.Operand{{Kind: ir.OperandLocal}, {Kind: ir.OperandLocal, Index: 1}}}
		}
		artifact.Functions = []ir.Function{fn}
		program := patchTestProgram(t, artifact, "string-decode")
		for _, profile := range []GuestProfileOptions{{}, {SampleEvery: 1, MaxEntries: 8}} {
			instance, err := program.Instantiate(t.Context(), InstanceOptions{GuestProfile: profile})
			if err != nil {
				t.Fatal(err)
			}
			result, callErr := instance.Call(t.Context(), "run")
			if index == len(data) {
				if callErr == nil {
					_ = instance.Close()
					t.Fatal("out-of-range decode succeeded")
				}
				if _, err := instance.Start("run"); err == nil {
					_ = instance.Close()
					t.Fatal("faulted instance accepted another call")
				}
			} else {
				if callErr != nil {
					_ = instance.Close()
					t.Fatal(callErr)
				}
				runeValue, width := utf8.DecodeRune(data[index:])
				gotRune, _ := result.Values[0].Int64()
				gotNext, _ := result.Values[1].Int64()
				if gotRune != int64(runeValue) || gotNext != int64(index+width) {
					_ = instance.Close()
					t.Fatalf("decode(%x,%d)=(%d,%d), want (%d,%d)", data, index, gotRune, gotNext, runeValue, index+width)
				}
			}
			if err := instance.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
