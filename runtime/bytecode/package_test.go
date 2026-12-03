package bytecode

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestPackagePayloadSurvivesImageEncoding(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	payload, err := EncodeJSON(&artifact)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := DecodePackage(append(append([]byte(" \n"), payload...), '\n'), DefaultValidationLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pkg.Encoded(), payload) {
		t.Fatal("decoding changed the package payload")
	}
	for _, archive := range []PackageArchive{pkg.Archive(), {Artifact: payload, ArtifactHash: pkg.Hash()}} {
		image := ExecutionImage{Packages: map[string]PackageArchive{"example/main": archive}}
		image.Hash, err = HashExecutionImage(image)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := EncodeExecutionImage(&image)
		if err != nil {
			t.Fatal(err)
		}
		var decoded ExecutionImage
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		restored, err := decoded.Packages["example/main"].Open(DefaultValidationLimits())
		if err != nil || restored.Hash() != pkg.Hash() || !bytes.Equal(restored.Encoded(), payload) {
			t.Fatalf("package payload round trip: hash=%s err=%v", restored.Hash(), err)
		}
	}
}

func TestFreezePackageValidatesInput(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	artifact.Format = "invalid"
	if _, err := FreezePackage(artifact); err == nil {
		t.Fatal("accepted invalid format")
	}
}

func TestPackageCopiesPreserveCodeAndAnalysis(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	artifact.Functions = []Function{{ID: "fn.main", Code: &MicroCode{Instructions: []MicroInstruction{{Op: OpReturn}}, Operands: []RegisterFlow{{}}, Descriptors: DescriptorTables{Return: []ReturnPayload{{}}}}}}
	pkg, err := FreezePackage(artifact)
	if err != nil {
		t.Fatal(err)
	}
	artifact.Functions[0].Code.Instructions[0].Op = OpPanic
	mutable := pkg.Copy()
	mutable.Functions[0].Code.Instructions[0].Op = OpPanic
	graph, err := pkg.CopyControlFlow("fn.main")
	if err != nil {
		t.Fatal(err)
	}
	graph.WireToExecutable[0] = 99
	graph.Blocks[0].End = 99
	data := pkg.Encoded()
	decoded, err := DecodePackage(data, DefaultValidationLimits())
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if decoded.Hash() != pkg.Hash() {
		t.Fatal("decode changed code identity")
	}
	for _, value := range []Package{pkg, decoded} {
		code := value.FunctionCode(0)
		flows := code.CopyOperands()
		flows[0].Outputs = []uint32{99}
		declarations := value.CopyDeclarations()
		declarations.Functions[0].ID = "other"
		for _, instruction := range code.Instructions() {
			if instruction.Op != OpReturn {
				t.Fatal("editing a package copy changed frozen instructions")
			}
		}
		if len(code.CopyOperands()[0].Outputs) != 0 || value.CopyDeclarations().Functions[0].ID != "fn.main" {
			t.Fatal("backend scratch changed frozen code")
		}
		editable := value.Copy()
		if err := ValidateArtifact(&editable); err != nil {
			t.Fatal(err)
		}
		fresh, err := value.CopyControlFlow("fn.main")
		if err != nil || fresh.WireToExecutable[0] != 0 || fresh.Blocks[0].End != 1 {
			t.Fatalf("analysis ownership: %+v %v", fresh, err)
		}
	}
}

func TestPackageAppliesEachLoadersLimits(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	artifact.Functions = []Function{{ID: "fn.main", Code: &MicroCode{Instructions: []MicroInstruction{{Op: OpReturn}, {Op: OpReturn}}, Operands: []RegisterFlow{{}}, Descriptors: DescriptorTables{Return: []ReturnPayload{{}}}}}}
	pkg, err := FreezePackage(artifact)
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultValidationLimits()
	limits.MaxInstructions = 1
	if _, err := pkg.Archive().Open(limits); err == nil {
		t.Fatal("a frozen package bypassed stricter load limits")
	}
	limits.MaxInstructions = 2
	if _, err := pkg.Archive().Open(limits); err != nil {
		t.Fatal(err)
	}
}

func TestPackageSelectionPreservesOriginalCode(t *testing.T) {
	artifact := NewArtifact("example/main", "main")
	for _, id := range []string{"kept", "unused"} {
		artifact.Functions = append(artifact.Functions, Function{ID: id, Code: &MicroCode{Instructions: []MicroInstruction{{Op: OpReturn}}, Operands: []RegisterFlow{{}}, Descriptors: DescriptorTables{Return: []ReturnPayload{{}}}}})
		artifact.Exports = append(artifact.Exports, Export{Name: id, Kind: "function", ID: id})
	}
	pkg, err := FreezePackage(artifact)
	if err != nil {
		t.Fatal(err)
	}
	unchanged, err := pkg.Select(PackageSelection{Functions: []string{"kept", "unused"}, Exports: []string{"kept", "unused"}})
	if err != nil || unchanged.Hash() != pkg.Hash() {
		t.Fatalf("unchanged selection: %s %v", unchanged.Hash(), err)
	}
	selected, err := pkg.Select(PackageSelection{Functions: []string{"kept"}, Exports: []string{"kept"}})
	if err != nil {
		t.Fatal(err)
	}
	if selected.Hash() == pkg.Hash() {
		t.Fatal("changed content kept the original code identity")
	}
	editable := selected.Copy()
	if len(editable.Functions) != 1 || editable.Functions[0].ID != "kept" || len(editable.Exports) != 1 || editable.Exports[0].Name != "kept" {
		t.Fatalf("selection: %+v", editable)
	}
	editable.Functions[0].Code.Instructions[0].Op = OpPanic
	for _, value := range []Package{pkg, selected} {
		editable := value.Copy()
		hash, err := Hash(&editable)
		if err != nil || hash != value.Hash() {
			t.Fatalf("selection shared editable code: %s %v", hash, err)
		}
	}
}
