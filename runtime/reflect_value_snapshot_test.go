package runtime

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestReflectedFunctionMetadataRetainsCapturedRevision(t *testing.T) {
	var revisions []*moduleInstance
	for _, kind := range []types.PrimitiveKind{types.PrimitiveInt, types.PrimitiveString} {
		typ := types.Builtin(kind)
		function := &loadedFunction{Decl: ir.Function{
			ID: "fn.saved",
			Signature: types.FunctionSignature{
				Params: []types.TypeParam{{Type: typ}}, Results: []types.TypeRef{typ},
			},
		}}
		revisions = append(revisions, newModuleInstance(&executable{
			Artifact:  ir.NewArtifact("example/library", "library"),
			Functions: map[string]*loadedFunction{function.Decl.ID: function},
		}, nil))
	}
	saved := newVMValue("Function", functionRef{ModulePath: "example/library", FunctionID: "fn.saved", exact: revisions[0]})
	info := reflectTypeInfoForValue(revisions[1], saved)
	if info.Kind != "function" || info.Type != "function(Int) Int" {
		t.Fatalf("captured function metadata: %+v", info)
	}
}
