package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestVMSetIndexMapUsesKeyValueTypes(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	setRuntimeTestNamedTypes(&artifact, []testNamedType{{
		Name: "User",
		Type: testType("struct{Name:String}"),
		Fields: []testTypeField{{
			Name: "Name",
			Type: testType("String"),
		}},
	}})
	artifact.Constants = []ir.Constant{
		{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"u"`)},
		{ID: "c.name", Type: testType("String"), Value: json.RawMessage(`"Ada"`)},
	}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() String"),
		Locals:    []ir.Local{{ID: "local.users", Type: testType("Map<String, User>")}},
		Code: testMicroCode([]string{"Map<String, User>", "String", "String", "User"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, User>", 0),
		}, {
			Op:      ir.OpStoreLocal,
			Payload: ir.LocalPayload{Local: "local.users"},
		}, {
			Op:      ir.OpLoadLocal,
			Payload: ir.LocalPayload{Local: "local.users"},
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op:      ir.OpMakeStruct,
			Payload: testStructPayload("User", "Name"),
		}, {
			Op: ir.OpStoreIndex,
		}, {
			Op:      ir.OpLoadLocal,
			Payload: ir.LocalPayload{Local: "local.users"},
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpLoadIndex,
		}, {
			Op:      ir.OpLoadField,
			Payload: ir.FieldPayload{Field: "Name"},
		}, {
			Op:      ir.OpReturn,
			Payload: ir.ReturnPayload{ResultCount: 1},
		}}, [][2][]uint32{{nil, {0}}, {{0}, nil}, {nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {[]uint32{testConstantOperand(1)}, {2}}, {{2}, {3}}, {{0, 1, 3}, nil}, {nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, {3}}, {{3}, {1}}, {{1}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	vm, err := loadTestEngine(artifact)
	if err != nil {
		t.Fatalf("load test engine failed: %v", err)
	}
	result, err := runTestModuleExport(vm, "Main")
	if err != nil {
		t.Fatalf("run export failed: %v", err)
	}
	requireValues(t, result.Values, newVMValue("String", "Ada"))
}

func TestLoaderSetIndexMapRejectsWrongValueType(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	setRuntimeTestNamedTypes(&artifact, []testNamedType{{
		Name: "User",
		Type: testType("struct{Name:String}"),
		Fields: []testTypeField{{
			Name: "Name",
			Type: testType("String"),
		}},
	}})
	artifact.Constants = []ir.Constant{
		{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"u"`)},
		{ID: "c.bad", Type: testType("String"), Value: json.RawMessage(`"bad"`)},
	}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{"Map<String, User>", "String", "String"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, User>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpStoreIndex,
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {[]uint32{testConstantOperand(1)}, {2}}, {{0, 1, 2}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	_, err := loadTestEngine(artifact)
	if err == nil || !strings.Contains(err.Error(), "String is not assignable to example/module.User") {
		t.Fatalf("expected slot validation error, got %v", err)
	}
}

func TestLoaderMapIndexRejectsWrongKeyType(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	setRuntimeTestNamedTypes(&artifact, []testNamedType{{
		Name: "User",
		Type: testType("struct{Name:String}"),
		Fields: []testTypeField{{
			Name: "Name",
			Type: testType("String"),
		}},
	}})
	artifact.Constants = []ir.Constant{{ID: "c.bad", Type: testType("Int64"), Value: json.RawMessage(`1`)}}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{"Map<String, User>", "Int64", "User"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, User>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Int64")}}, {
			Op: ir.OpLoadIndex,
		}, {
			Op: ir.OpJump, Payload: ir.JumpPayload{Target: 4},
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, {2}}, {{testReleaseOperand(2)}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	_, err := loadTestEngine(artifact)
	if err == nil || !strings.Contains(err.Error(), "Int64 is not assignable to String") {
		t.Fatalf("expected slot validation error, got %v", err)
	}
}

func TestLoaderDeleteMapRejectsWrongKeyType(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	setRuntimeTestNamedTypes(&artifact, []testNamedType{{
		Name: "User",
		Type: testType("struct{Name:String}"),
		Fields: []testTypeField{{
			Name: "Name",
			Type: testType("String"),
		}},
	}})
	artifact.Constants = []ir.Constant{{ID: "c.bad", Type: testType("Int64"), Value: json.RawMessage(`1`)}}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{"Map<String, User>", "Int64"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, User>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Int64")}}, {
			Op: ir.OpDelete,
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	_, err := loadTestEngine(artifact)
	if err == nil || !strings.Contains(err.Error(), "Int64 is not assignable to String") {
		t.Fatalf("expected slot validation error, got %v", err)
	}
}

func TestVMMapIndexMissingNamedStructReturnsZeroValue(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	setRuntimeTestNamedTypes(&artifact, []testNamedType{{
		Name: "User",
		Type: testType("struct{Name:String}"),
		Fields: []testTypeField{{
			Name: "Name",
			Type: testType("String"),
		}},
	}})
	artifact.Constants = []ir.Constant{{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"missing"`)}}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() String"),
		Code: testMicroCode([]string{"Map<String, User>", "String", "User"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, User>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpLoadIndex,
		}, {
			Op:      ir.OpLoadField,
			Payload: ir.FieldPayload{Field: "Name"},
		}, {
			Op:      ir.OpReturn,
			Payload: ir.ReturnPayload{ResultCount: 1},
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, {2}}, {{2}, {1}}, {{1}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	vm, err := loadTestEngine(artifact)
	if err != nil {
		t.Fatalf("load test engine failed: %v", err)
	}
	result, err := runTestModuleExport(vm, "Main")
	if err != nil {
		t.Fatalf("run export failed: %v", err)
	}
	requireValues(t, result.Values, newVMValue("String", ""))
}

func TestVMMapIndexMissingPrimitiveReturnsZeroValue(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	artifact.Constants = []ir.Constant{{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"missing"`)}}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() Int64"),
		Code: testMicroCode([]string{"Map<String, Int64>", "String", "Int64"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, Int64>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpLoadIndex,
		}, {
			Op:      ir.OpReturn,
			Payload: ir.ReturnPayload{ResultCount: 1},
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, {2}}, {{2}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	vm, err := loadTestEngine(artifact)
	if err != nil {
		t.Fatalf("load test engine failed: %v", err)
	}
	result, err := runTestModuleExport(vm, "Main")
	if err != nil {
		t.Fatalf("run export failed: %v", err)
	}
	requireValues(t, result.Values, newVMValue("Int64", int64(0)))
}

func TestVMLoadIndexOKReturnsValueAndPresence(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	artifact.Constants = []ir.Constant{
		{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"u"`)},
		{ID: "c.value", Type: testType("Int64"), Value: json.RawMessage(`42`)},
	}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() tuple(Int64, Bool)"),
		Code: testMicroCode([]string{"String", "Int64", "Map<String, Int64>", "Bool"}, []ir.Instruction{{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Int64")}}, {
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, Int64>", 1),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpLoadIndexOK,
		}, {
			Op:      ir.OpReturn,
			Payload: ir.ReturnPayload{ResultCount: 2},
		}}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {[]uint32{testConstantOperand(1)}, {1}}, {{0, 1}, {2}}, {[]uint32{testConstantOperand(0)}, {0}}, {{2, 0}, {1, 3}}, {{1, 3}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	vm, err := loadTestEngine(artifact)
	if err != nil {
		t.Fatalf("load test engine failed: %v", err)
	}
	result, err := runTestModuleExport(vm, "Main")
	if err != nil {
		t.Fatalf("run export failed: %v", err)
	}
	requireValues(t, result.Values, newVMValue("Int64", int64(42)), newVMValue("Bool", true))
}

func TestVMLoadIndexOKMissingReturnsZeroValueAndFalse(t *testing.T) {
	artifact := ir.NewArtifact("example/module", "main")
	artifact.Constants = []ir.Constant{{ID: "c.key", Type: testType("String"), Value: json.RawMessage(`"missing"`)}}
	artifact.Functions = []ir.Function{{
		ID:        "fn.main",
		Signature: testSignature("function() tuple(Int64, Bool)"),
		Code: testMicroCode([]string{"Map<String, Int64>", "String", "Int64", "Bool"}, []ir.Instruction{{
			Op:      ir.OpMakeMap,
			Payload: testMapPayload("Map<String, Int64>", 0),
		}, {Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}}, {
			Op: ir.OpLoadIndexOK,
		}, {
			Op:      ir.OpReturn,
			Payload: ir.ReturnPayload{ResultCount: 2},
		}}, [][2][]uint32{{nil, {0}}, {[]uint32{testConstantOperand(0)}, {1}}, {{0, 1}, {2, 3}}, {{2, 3}, nil}}),
	}}
	artifact.Exports = []ir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}}

	vm, err := loadTestEngine(artifact)
	if err != nil {
		t.Fatalf("load test engine failed: %v", err)
	}
	result, err := runTestModuleExport(vm, "Main")
	if err != nil {
		t.Fatalf("run export failed: %v", err)
	}
	requireValues(t, result.Values, newVMValue("Int64", int64(0)), newVMValue("Bool", false))
}
