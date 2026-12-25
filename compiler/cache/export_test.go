package cache

import (
	"reflect"
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestInlineBodiesPreserveIdentitiesAcrossSerialization(t *testing.T) {
	data, err := FromArtifact(ir.NewArtifact("example/lib", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	call := hir.Expression{Kind: hir.ExprCallDirect, Function: "second", CallSite: &hir.Location{File: "lib.mgo", Line: 4, Column: 9}}
	functions := []hir.Function{{ID: "first", Body: []hir.Statement{{Kind: hir.StmtExpr, Expr: call}}}, {ID: "second"}}
	if err := data.SetInlineBodies(functions); err != nil {
		t.Fatal(err)
	}
	wire, err := EncodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeJSON(wire)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := decoded.InlineFunctions()
	if err != nil || !reflect.DeepEqual(bodies, functions) || !reflect.DeepEqual(data.InlineHashes, decoded.InlineHashes) {
		t.Fatalf("inline stream round trip: %v %v", bodies, err)
	}
	var reversed PackageData
	if err := reversed.SetInlineBodies([]hir.Function{functions[1], functions[0]}); err != nil {
		t.Fatal(err)
	}
	for i, entry := range decoded.InlineHashes {
		if entry.Hash != reversed.InlineHashes[len(functions)-1-i].Hash {
			t.Fatalf("reordering changed identity of %s", entry.Function)
		}
	}
	for _, mutation := range []string{"body", "identity", "fingerprint", "trailing"} {
		t.Run(mutation, func(t *testing.T) {
			changed := clonePackageData(data)
			switch mutation {
			case "body":
				changed.InlineBodies[len(changed.InlineBodies)-1] ^= 255
			case "identity":
				changed.InlineHashes[0].Function = "other"
			case "fingerprint":
				changed.InlineHashes[0].Hash = changed.InlineHashes[1].Hash
			case "trailing":
				changed.InlineBodies = append(changed.InlineBodies, 0)
			}
			if err := changed.Validate(); err == nil {
				t.Fatal("accepted inconsistent inline metadata")
			}
		})
	}
}

func TestArtifactProjectionJSONRoundTrip(t *testing.T) {
	artifact := ir.NewArtifact("example/lib", "lib")
	data, err := FromArtifact(artifact)
	if err != nil {
		t.Fatalf("FromArtifact failed: %v", err)
	}
	encoded, err := EncodeJSON(data)
	if err != nil {
		t.Fatalf("EncodeJSON failed: %v", err)
	}
	decoded, err := DecodeJSON(encoded)
	if err != nil {
		t.Fatalf("DecodeJSON failed: %v", err)
	}
	if decoded.ModulePath != artifact.Module.Path || decoded.ArtifactHash != data.ArtifactHash || decoded.ExportHash != data.ExportHash {
		t.Fatalf("round-trip changed export data: %#v", decoded)
	}

	decoded.Package = "changed"
	if err := decoded.Validate(); err == nil {
		t.Fatal("changed export data passed hash validation")
	}
}

func TestExportHashExcludesRuntimeArtifactIdentity(t *testing.T) {
	first := ir.NewArtifact("example/lib", "lib")
	first.Functions = []ir.Function{{ID: "fn.Value", Code: &ir.MicroCode{}}}
	first.Exports = []ir.Export{{Name: "Value", Kind: "function", ID: "fn.Value"}}
	second := first
	second.Functions = append([]ir.Function(nil), first.Functions...)
	code := &ir.MicroCode{Operands: []ir.RegisterFlow{{}}}
	descriptor, err := code.Descriptors.Append(ir.ReturnPayload{})
	if err != nil {
		t.Fatal(err)
	}
	code.Instructions = []ir.MicroInstruction{{Op: ir.OpReturn, Descriptor: descriptor}}
	second.Functions[0].Code = code
	firstData, err := FromArtifact(first)
	if err != nil {
		t.Fatal(err)
	}
	secondData, err := FromArtifact(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstData.ArtifactHash == secondData.ArtifactHash {
		t.Fatal("private function implementation did not change artifact hash")
	}
	if firstData.ExportHash != secondData.ExportHash {
		t.Fatalf("private function implementation changed export hash: %s != %s", firstData.ExportHash, secondData.ExportHash)
	}
}
