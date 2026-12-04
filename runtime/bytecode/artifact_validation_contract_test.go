package bytecode

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReflectMapLookupRegisterContract(t *testing.T) {
	d, _ := IntrinsicForSource("reflect", "mapLookup")
	for _, tt := range []struct {
		key, value string
		op         ReflectOp
		want       string
	}{
		{"Any", "Any", d.Reflect, ""},
		{"Int", "Any", d.Reflect, "input 1 requires Any"},
		{"Any", "Int", d.Reflect, "output 0 requires Any"},
		{"Any", "Any", 0xffff, "unknown reflection operation"},
	} {
		a := NewArtifact("sample", "sample")
		a.Functions = []Function{{
			ID: "fn.lookup", Signature: testSignature("function() Void"),
			Code: testMicroCode([]string{"Any", tt.key, tt.value, "Bool"}, []Instruction{
				{Op: OpZero, Payload: TypePayload{Type: testType("Any")}},
				{Op: OpZero, Payload: TypePayload{Type: testType(tt.key)}},
				{Op: OpReflect, Payload: ReflectPayload{Op: tt.op}},
				{Op: OpReturn, Payload: ReturnPayload{}},
			}, [][2][]uint32{{nil, {0}}, {nil, {1}}, {{0, 1}, {2, 3}}, {nil, nil}}),
		}}
		err := testValidateArtifact(&a)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Fatalf("reflect %d (%s, %s): %v, want %q", tt.op, tt.key, tt.value, err, tt.want)
		}
	}
}

func TestValidationReadsPayloadEditsBetweenAnalyses(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code:      testMicroCode([]string{}, []Instruction{{Op: OpReturn, Payload: ReturnPayload{ResultCount: 0}}}, [][2][]uint32{{nil, nil}}),
	}}
	if err := testValidateArtifact(&artifact); err != nil {
		t.Fatal(err)
	}
	code := artifact.Functions[0].Code
	for _, count := range []int{1, -1} {
		code.Descriptors.Return[0].ResultCount = count
		if err := testValidateArtifact(&artifact); err == nil {
			t.Fatalf("accepted modified result count %d", count)
		}
	}
	code.Descriptors.Return[0].ResultCount = 0
	code.Instructions[0].Descriptor = 1
	if err := testValidateArtifact(&artifact); err == nil {
		t.Fatal("accepted out-of-range descriptor after a prior successful validation")
	}
	code.Instructions[0].Descriptor = 0
	if err := testValidateArtifact(&artifact); err != nil {
		t.Fatal(err)
	}
}

func TestValidateArtifactRejectsUnknownExportRequirement(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{"Any"}, []Instruction{{
			Op:      OpLoadExport,
			Payload: ExportPayload{ModulePath: "example/lib", Export: "Missing"},
		}, {
			Op: OpJump, Payload: JumpPayload{Target: 2},
		}}, [][2][]uint32{{nil, {0}}, {{testReleaseOperand(0)}, nil}}),
	}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), "unknown module requirement") {
		t.Fatalf("expected unknown module requirement error, got %v", err)
	}
}

func TestValidateArtifactRejectsUnknownInitModuleRequirement(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{}, []Instruction{{
			Op:      OpInitModule,
			Payload: InitModulePayload{ModulePath: "example/lib"},
		}}, [][2][]uint32{{nil, nil}}),
	}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), "unknown module requirement") {
		t.Fatalf("expected unknown module requirement error, got %v", err)
	}
}

func TestValidateArtifactRejectsUnknownExportTarget(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Exports = []Export{{Name: "Main", Kind: "function", ID: "fn.missing"}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), "unknown function id") {
		t.Fatalf("expected unknown function id error, got %v", err)
	}
}

func TestValidateArtifactRejectsDuplicateExportNames(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Exports = []Export{
		{Name: "Value", Kind: "type", ID: "type.First", Type: testType("Int64")},
		{Name: "Value", Kind: "type", ID: "type.Second", Type: testType("String")},
	}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), `duplicate export "Value"`) {
		t.Fatalf("expected duplicate export error, got %v", err)
	}
}

func TestValidateArtifactAcceptsConstExportTarget(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Constants = []Constant{{ID: "const.Answer", Type: testType("Int64"), Value: json.RawMessage(`42`)}}
	artifact.Exports = []Export{{Name: "Answer", Kind: "const", ID: "const.Answer", Type: testType("Int64")}}

	if err := testValidateArtifact(&artifact); err != nil {
		t.Fatalf("ValidateArtifact failed: %v", err)
	}
}

func TestValidateArtifactAcceptsTypeAliasExport(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Exports = []Export{{Name: "Alias", Kind: "type", ID: "type.Alias", Type: testType("Int64")}}

	if err := testValidateArtifact(&artifact); err != nil {
		t.Fatalf("ValidateArtifact failed: %v", err)
	}
}

func TestValidateArtifactRejectsTypeAliasExportWithoutType(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Exports = []Export{{Name: "Alias", Kind: "type", ID: "type.Alias"}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), `unknown type id "type.Alias"`) {
		t.Fatalf("expected unknown type id error, got %v", err)
	}
}

func TestValidateArtifactRejectsOutOfRangeJumpTarget(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{}, []Instruction{{
			Op:      OpJump,
			Payload: JumpPayload{Target: 2},
		}}, [][2][]uint32{{nil, nil}}),
	}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), "outside function") {
		t.Fatalf("expected out-of-range target error, got %v", err)
	}
}

func TestValidateArtifactRejectsUnknownOpcode(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{}, []Instruction{{
			Op: Opcode(65535),
		}}, [][2][]uint32{{nil, nil}}),
	}}

	err := testValidateArtifact(&artifact)
	if err == nil || !strings.Contains(err.Error(), "unknown opcode") {
		t.Fatalf("expected unknown opcode error, got %v", err)
	}
}

func TestValidateInstructionRejectsDuplicateStructFields(t *testing.T) {
	payload := MakeStructPayload{Type: testType("struct{Value:Int64}"), Fields: []string{"Value", "Value"}}
	err := validateInstruction("instruction", &Instruction{Op: OpMakeStruct, Payload: payload})
	if err == nil || !strings.Contains(err.Error(), `duplicate struct field "Value"`) {
		t.Fatalf("expected duplicate struct field error, got %v", err)
	}
}

func TestValidateArtifactWithLimitsRejectsInstructionLimit(t *testing.T) {
	artifact := NewArtifact("example/module", "main")
	artifact.Constants = []Constant{{ID: "c.zero", Type: testType("Int64"), Value: json.RawMessage(`0`)}}
	artifact.Functions = []Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Int64"),
		Code: testMicroCode([]string{"Int64"}, []Instruction{{
			Op: OpConvert,

			Payload: TypePayload{Type: testType("Int64")},
		}, {
			Op:      OpReturn,
			Payload: ReturnPayload{ResultCount: 1},
		}}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {{0}, nil}}),
	}}
	limits := DefaultValidationLimits()
	limits.MaxInstructions = 1

	err := ValidateArtifactWithLimits(&artifact, limits)
	if err == nil || !strings.Contains(err.Error(), "instructions: limit exceeded") {
		t.Fatalf("expected instruction limit error, got %v", err)
	}
}
