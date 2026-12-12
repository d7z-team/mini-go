package specialize_test

import (
	"reflect"
	"testing"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/lower"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/specialize"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestMaterializationReusesIndependentBindings(t *testing.T) {
	first := parser.ParseSource("example", "types.mgo", `package example
type Box[T any] struct{ Value T }
type Reader struct{}
func (Reader) Read() Box[int] { return Box[int]{7} }
func makeReader() Reader { return Reader{} }
func stable(x int) int {
	type Count int
	n := Count(x)
	return func() int { return int(n + 1) }()
}
`)
	second := parser.ParseSource("example", "main.mgo", `package example
var result = makeReader().Read().Value
func Main() int { return stable(result) }
`)
	if len(first.Diagnostics)+len(second.Diagnostics) != 0 {
		t.Fatal(first.Diagnostics, second.Diagnostics)
	}
	input := first.Program
	input.Files = append(input.Files, second.Program.Files...)
	original := semantic.Check(input)
	if len(original.Info.Diagnostics) != 0 {
		t.Fatal(original.Info.Diagnostics)
	}
	before := ast.CloneProgram(original.Program)
	// A published type table can be a prefix of a larger, caller-owned slice.
	nodes := make([]types.TypeNode, len(original.Info.TypeTable.Nodes)+1)
	end := copy(nodes, original.Info.TypeTable.Nodes)
	nodes[end].ID = "other-package"
	original.Info.TypeTable.Nodes = nodes[:end]
	stable, _ := original.Info.Lookup(original.Info.PackageScope, "stable")
	rewritten, diagnostics, err := specialize.ApplyWithLimits(original, nil, specialize.Limits{})
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("specialize: %v %v", err, diagnostics)
	}
	if nodes[end].ID != "other-package" {
		t.Fatal("specialization overwrote a neighboring type in the caller's backing array")
	}
	concrete := semantic.CheckMaterialized(original, rewritten.Program, semantic.AnalyzeOptions{})
	if len(concrete.Info.Diagnostics) != 0 {
		t.Fatal(concrete.Info.Diagnostics)
	}
	gotStable, _ := concrete.Info.Lookup(concrete.Info.PackageScope, "stable")
	if gotStable != stable {
		t.Fatalf("independent declaration: got %+v, want %+v", gotStable, stable)
	}
	result, _ := concrete.Info.Lookup(concrete.Info.PackageScope, "result")
	if result.Type != types.Builtin(types.PrimitiveInt) {
		t.Fatalf("dependent initializer lacks concrete field type: %+v", result.Type)
	}
	if _, diagnostics := lower.Lower(concrete, lower.Options{}); len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	if !reflect.DeepEqual(before, original.Program) {
		t.Fatal("materialization changed the published source tree")
	}

	limited, diagnostics, err := specialize.ApplyWithLimits(original, nil, specialize.Limits{})
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("specialize for budget check: %v %v", err, diagnostics)
	}
	checked := semantic.CheckMaterialized(original, limited.Program, semantic.AnalyzeOptions{Limits: ast.Limits{MaxNodes: 10}})
	if !source.HasErrors(checked.Info.Diagnostics) || checked.Info.Diagnostics[0].Code != "ast.limit.nodes" {
		t.Fatalf("combined package exceeded its AST budget: %v", checked.Info.Diagnostics)
	}
}
