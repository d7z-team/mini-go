package runtime

import (
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestFixedGlobalReadsRespectCallableInitializer(t *testing.T) {
	for _, callable := range []bool{false, true} {
		artifact := patchGlobalArtifact(1)
		artifact.Exports = nil
		artifact.Functions = []ir.Function{
			{ID: moduleInitFunctionID, Signature: testSignature("function()"), Code: testMicroCode([]string{"Int64", "Int64"}, []ir.Instruction{
				{Op: ir.OpLoadGlobal, Payload: ir.GlobalPayload{Global: "global.total"}},
				{Op: ir.OpBinary, Payload: ir.OperatorPayload{Operator: "+"}},
				{Op: ir.OpStoreGlobal, Payload: ir.GlobalPayload{Global: "global.total"}},
				{Op: ir.OpReturn, Payload: ir.ReturnPayload{}},
			}, [][2][]uint32{{nil, {0}}, {{0, testConstantOperand(0)}, {1}}, {{1}, nil}, {nil, nil}})},
			{ID: "fn.read", Signature: testSignature("function() Int64"), Code: testMicroCode([]string{"Int64"}, []ir.Instruction{
				{Op: ir.OpLoadGlobal, Payload: ir.GlobalPayload{Global: "global.total"}},
				{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
			}, [][2][]uint32{{nil, {0}}, {{0}, nil}})},
		}
		attachRuntimeTestTypeNodes(&artifact)
		code, err := newLoader().load(artifact)
		if err != nil {
			t.Fatal(err)
		}
		var entries []ir.Entry
		if callable {
			entries = []ir.Entry{{ModulePath: artifact.Module.Path, FunctionID: moduleInitFunctionID}}
		}
		prepareStableGlobals(map[string]*executable{artifact.Module.Path: code}, entries)
		if read := code.Functions["fn.read"].Instructions[0]; read.private == callable {
			t.Fatalf("callable init=%t: read requires owner=%t", callable, !read.private)
		}
	}
}

func TestPatchCodeModeFailureKeepsCurrentRevision(t *testing.T) {
	for _, modes := range [][2]ir.CodeMode{{ir.CodeFixed, ir.CodeReloadable}, {ir.CodeReloadable, ir.CodeFixed}} {
		before := patchTestProgram(t, patchGlobalArtifact(1), "before")
		after := patchTestProgram(t, patchGlobalArtifact(2), "after")
		before.code.image.CodeMode = modes[0]
		after.code.image.CodeMode = modes[1]
		instance, err := before.Instantiate(t.Context(), InstanceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		original := instance.Revision()
		_, err = instance.PreparePatch(t.Context(), after)
		if patchErrorCode(err) != "code_mode" || instance.Revision() != original {
			t.Fatalf("patch mode: %v %+v", err, instance.Revision())
		}
		if instance.pendingPatch != nil {
			t.Fatal("failed patch published pending plan")
		}
		instance.Close()
	}
}

func TestClonedModuleCacheBelongsToEachInstance(t *testing.T) {
	dependency := ir.NewArtifact("patch/dep", "dep")
	dependency.Globals = []ir.Global{{ID: "global.total", Type: testType("Int64")}}
	dependency.Functions = []ir.Function{{ID: "fn.value", Signature: testSignature("function() Int64"), Code: testMicroCode([]string{"Int64"}, []ir.Instruction{
		{Op: ir.OpLoadGlobal, Payload: ir.GlobalPayload{Global: "global.total"}},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
	}, [][2][]uint32{{nil, {0}}, {{0}, nil}})}}
	dependency.Exports = []ir.Export{{Name: "Value", Kind: "function", ID: "fn.value"}}
	program := patchMultiModuleProgram(t, patchMultiRootArtifact(0), dependency, "stable-global-owners")
	program.code.image.CodeMode = ir.CodeFixed
	prepareStableGlobals(program.code.modules, program.code.image.Entries)
	first, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := first.Call(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
	left := first.vm.rootModule().registry.modules["patch/dep"].globalCells[0].stable
	right := second.vm.rootModule().registry.modules["patch/dep"].globalCells[0].stable
	if left == nil || right == nil || left == right || len(left.bytes) == 0 || len(right.bytes) != 0 {
		t.Fatal("warming one instance must preserve its own cache and leave the other instance cold")
	}
	if _, err := second.Call(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
	if len(right.bytes) == 0 {
		t.Fatal("the second instance did not bind its own stable storage")
	}
}
