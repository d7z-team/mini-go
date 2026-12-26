package runtime

import (
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestLoaderValidatesSlotDestinationsForStructuredAndJSONInputs(t *testing.T) {
	artifact := ir.NewArtifact("test/slots", "slots")
	artifact.Functions = []ir.Function{{
		ID: "fn.value", Signature: testSignature("function() Bool"),
		Code: testMicroCode([]string{"Bool"}, []ir.Instruction{
			{Op: ir.OpZero, Payload: testTypePayload("Bool")},
			{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
		}, [][2][]uint32{{nil, {0}}, {{0}, nil}}),
	}}
	attachRuntimeTestTypeNodes(&artifact)
	for _, destination := range []uint32{0, 1, 0} {
		artifact.Functions[0].Code.Operands[0].Outputs[0] = destination
		// Encode the malformed slot too, so both loaders validate it themselves.
		data, _, err := ir.EncodeValidatedJSONAndHash(&artifact)
		if err != nil {
			t.Fatal(err)
		}
		for _, jsonInput := range []bool{false, true} {
			var loaded *executable
			if jsonInput {
				loaded, err = newLoader().loadJSON(data)
			} else {
				loaded, err = newLoader().load(artifact)
			}
			if destination == 1 {
				if err == nil || !strings.Contains(err.Error(), "output slot out of range") {
					t.Fatalf("invalid destination, JSON=%t: %v", jsonInput, err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if fn := loaded.Functions["fn.value"]; len(fn.Decl.Code.Types) != 1 || fn.Instructions[0].operands.Outputs[0] != 0 {
				t.Fatal("prepared function lost its destination layout")
			}
		}
	}
}
