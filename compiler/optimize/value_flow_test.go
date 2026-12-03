package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/lower"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestRecordProjectionsPreserveInitializerEvaluationOrder(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	recordType := types.TypeRef{Kind: types.Struct, Node: "pair"}
	table := types.TypeTable{Nodes: []types.TypeNode{{ID: "pair", Kind: types.Struct, Fields: []types.Field{
		{Name: "Left", Type: integer}, {Name: "Right", Type: integer},
	}}}}
	local := hir.Expression{Kind: hir.ExprLocal, Type: recordType, Local: "record"}
	function := hir.Function{Locals: []hir.Local{{ID: "record", Type: recordType}}, Body: []hir.Statement{
		{Kind: hir.StmtStoreLocal, Local: "record", Expr: hir.Expression{Kind: hir.ExprStruct, Type: recordType, Fields: []hir.FieldValue{
			{Name: "Right", Value: hir.Expression{Kind: hir.ExprCallDirect, Function: "second", Type: integer}},
			{Name: "Left", Value: hir.Expression{Kind: hir.ExprCallDirect, Function: "first", Type: integer}},
		}}},
		{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprLoadField, Type: integer, Operand: &local, Field: "Left"}}},
	}}
	(&functionFacts{function: &function}).scalarizePrivateRecords(&table)
	if function.Body[0].Expr.Function != "second" || function.Body[1].Expr.Function != "first" {
		t.Fatalf("initializer evaluation order = %+v", function.Body)
	}
	result := function.Body[2].Results[0]
	if result.Kind != hir.ExprLocal || result.Local != function.Body[1].Local || !result.Type.Equal(integer) {
		t.Fatalf("field projection = %+v", result)
	}
}

func TestKnownInterfaceCallUsesDominatingConcreteValue(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	concrete := types.TypeRef{Kind: types.Named, Node: "number", Named: types.TypeKey{ModulePath: "test", DeclID: "Number"}}
	contract := types.TypeRef{Kind: types.Interface, Node: "reader"}
	for _, conditional := range []bool{false, true} {
		program := hir.Program{ModulePath: "test", TypeTable: types.TypeTable{Nodes: []types.TypeNode{
			{ID: "number", Kind: types.Named, Identity: concrete.Named, Underlying: integer, Methods: []types.Method{
				{Name: "Read", Receiver: concrete, FunctionID: "method.Number.Read", ModulePath: "test"},
			}},
			{ID: "reader", Kind: types.Interface},
		}}}
		receiver := hir.Expression{Kind: hir.ExprLocal, Local: "reader", Type: contract}
		function := hir.Function{Locals: []hir.Local{{ID: "reader", Type: contract}}, Body: []hir.Statement{
			{Kind: hir.StmtStoreLocal, Local: "reader", Expr: hir.Expression{Kind: hir.ExprZero, Type: concrete}},
			{Kind: hir.StmtLabel, Label: "call"},
			{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallInterface, Type: contract, Field: "Read", Operand: &receiver, ResultCount: 1, ResultTypes: []types.TypeRef{integer}}}},
		}}
		if conditional {
			function.Body = append([]hir.Statement{{Kind: hir.StmtJumpIf, Label: "call", Expr: hir.Expression{Kind: hir.ExprLocal, Local: "condition"}}}, function.Body...)
		}
		(&functionFacts{function: &function}).devirtualizeKnownInterfaces(&program)
		call := function.Body[len(function.Body)-1].Results[0]
		if conditional {
			if call.Kind != hir.ExprCallInterface {
				t.Fatalf("conditional receiver = %+v", call)
			}
		} else if call.Kind != hir.ExprCallDirect || call.Function != "method.Number.Read" || call.Args[0].Kind != hir.ExprTypeAssert ||
			call.Args[0].Operand.Local != "reader" || !call.Args[0].Type.Equal(concrete) {
			t.Fatalf("concrete call = %+v", call)
		}
	}
}

func TestKnownInterfaceConversionBindsLoweredMethod(t *testing.T) {
	parsed := parser.ParseSource("test", "main.mgo", `package main
type Reader interface { Read() int }
type Number int
func (n Number) Read() int { return int(n) }
func Main(seed int) int { var reader Reader = Number(seed); return reader.Read() }
`)
	if len(parsed.Diagnostics) != 0 {
		t.Fatal(parsed.Diagnostics)
	}
	program, diagnostics := lower.Lower(semantic.Check(parsed.Program), lower.Options{})
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	for i := range program.Functions {
		function := &program.Functions[i]
		if function.ID != "fn.Main" {
			continue
		}
		(&functionFacts{function: function}).devirtualizeKnownInterfaces(&program)
		bound := false
		for i := range function.Body {
			for expression := range statementExpressions(&function.Body[i]) {
				visitValueExpression(expression, func(expression *hir.Expression) bool {
					if expression.Kind == hir.ExprCallInterface {
						t.Fatalf("lowered call remains dynamic: %+v", expression)
					}
					if expression.Kind == hir.ExprCallDirect && expression.Function == "method.Number.Read" {
						bound = expression.Args[0].Kind == hir.ExprTypeAssert
					}
					return true
				})
			}
		}
		if !bound {
			t.Fatalf("lowered method did not retain the interface snapshot: %+v", function.Body)
		}
		return
	}
	t.Fatal("entry was not lowered")
}
