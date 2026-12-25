package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestValueReuseInvalidatesChangedOperands(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	a := hir.Expression{Kind: hir.ExprLocal, Type: integer, Local: "a"}
	b := hir.Expression{Kind: hir.ExprLocal, Type: integer, Local: "b"}
	sum := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &a, Right: &b}
	function := hir.Function{Body: []hir.Statement{
		{Kind: hir.StmtStoreResults, Targets: []hir.StoreTarget{{Kind: "local", Local: "saved"}}, Expr: cloneExpression(sum)},
		{Kind: hir.StmtStoreLocal, Local: "copy", Expr: cloneExpression(sum)},
		{Kind: hir.StmtStoreValues, Targets: []hir.StoreTarget{{Kind: "local", Local: "a"}, {Kind: "local", Local: "b"}}, Values: []hir.Expression{b, a}},
		{Kind: hir.StmtReturn, Results: []hir.Expression{cloneExpression(sum)}},
	}}
	(&functionFacts{function: &function}).reuseFunctionValues(&types.TypeTable{})
	if got := function.Body[1].Expr; got.Kind != hir.ExprLocal || got.Local != "saved" {
		t.Fatalf("reused value = %+v", got)
	}
	if got := function.Body[3].Results[0]; got.Kind != hir.ExprBinary {
		t.Fatalf("sum after operand writes = %+v", got)
	}
}

func TestValueReuseDistinguishesComplexComponents(t *testing.T) {
	complexType := types.Builtin(types.PrimitiveComplex128)
	function := hir.Function{Body: []hir.Statement{
		{Kind: hir.StmtStoreLocal, Local: "first", Expr: hir.Expression{Kind: hir.ExprLiteral, Type: complexType, Value: &constant.Value{Real: "1", Imag: "2"}}},
		{Kind: hir.StmtStoreLocal, Local: "second", Expr: hir.Expression{Kind: hir.ExprLiteral, Type: complexType, Value: &constant.Value{Real: "1", Imag: "3"}}},
		{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprLiteral, Type: complexType, Value: &constant.Value{Real: "1", Imag: "2"}}}},
	}}
	(&functionFacts{function: &function}).reuseFunctionValues(&types.TypeTable{})
	if got := function.Body[1].Expr; got.Kind != hir.ExprLiteral || got.Value.Imag != "3" {
		t.Fatalf("distinct complex literal = %+v", got)
	}
	if got := function.Body[2].Results[0]; got.Kind != hir.ExprLocal || got.Local != "first" {
		t.Fatalf("repeated complex literal = %+v", got)
	}
}

func TestLoopInvariantKeepsTrapsAndMutableOperandsInLoop(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	boolean := types.Builtin(types.PrimitiveBool)
	text := hir.Expression{Kind: hir.ExprLocal, Local: "text", Type: types.Builtin(types.PrimitiveString)}
	index := hir.Expression{Kind: hir.ExprLocal, Local: "index", Type: integer}
	divisor := hir.Expression{Kind: hir.ExprLocal, Local: "divisor", Type: integer}
	length := hir.Expression{Kind: hir.ExprLen, Type: integer, Operand: &text}
	division := hir.Expression{Kind: hir.ExprBinary, Operator: "/", Type: integer, Left: &index, Right: &divisor}
	condition := hir.Expression{Kind: hir.ExprBinary, Operator: "<", Type: boolean, Left: &index, Right: &length}
	locals := []hir.Local{{ID: "other"}}
	function := hir.Function{Locals: locals[:0], Body: []hir.Statement{
		{Kind: hir.StmtStoreLocal, Local: "index", Expr: hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("0")}},
		{Kind: hir.StmtLabel, Label: "loop"},
		{Kind: hir.StmtJumpIf, Label: "exit", Expr: condition},
		{Kind: hir.StmtStoreLocal, Local: "result", Expr: division},
		{Kind: hir.StmtStoreLocal, Local: "index", Expr: hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}},
		{Kind: hir.StmtJump, Label: "loop"},
		{Kind: hir.StmtLabel, Label: "exit"},
	}}
	optimized, err := Apply(hir.Program{Functions: []hir.Function{function}}, LevelFull)
	if err != nil {
		t.Fatal(err)
	}
	function = optimized.Functions[0]
	if len(function.Locals) != 1 || !function.Locals[0].Generated || locals[0].ID != "other" {
		t.Fatalf("loop temporary: got %+v, input %+v", function.Locals, locals)
	}
	if got := function.Body[1]; got.Kind != hir.StmtStoreLocal || got.Expr.Kind != hir.ExprLen {
		t.Fatalf("loop preheader = %+v", got)
	}
	for _, statement := range function.Body {
		if statement.Kind == hir.StmtJumpIf && (statement.Expr.Kind != hir.ExprBinary || statement.Expr.Right.Kind != hir.ExprLocal) {
			t.Fatalf("loop condition = %+v", statement.Expr)
		}
		if statement.Local == "result" && statement.Expr.Kind != hir.ExprBinary {
			t.Fatalf("division moved or replaced: %+v", statement)
		}
	}
}

func TestLoopInvariantRequiresFallthroughPreheader(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	text := hir.Expression{Kind: hir.ExprLocal, Local: "text", Type: types.Builtin(types.PrimitiveString)}
	for _, preheader := range []hir.Statement{
		{Kind: hir.StmtJump},
		{Kind: hir.StmtJumpIf, Expr: hir.Expression{Kind: hir.ExprLocal, Local: "condition", Type: types.Builtin(types.PrimitiveBool)}},
		{Kind: hir.StmtTypeDispatch, Local: "subject"},
		{Kind: hir.StmtSwitchValue, Expr: hir.Expression{Kind: hir.ExprLocal, Local: "tag", Type: integer}},
	} {
		t.Run(string(preheader.Kind), func(t *testing.T) {
			preheader.Label = "loop"
			function := hir.Function{Body: []hir.Statement{
				preheader,
				{Kind: hir.StmtLabel, Label: "loop"},
				{Kind: hir.StmtStoreLocal, Local: "size", Expr: hir.Expression{Kind: hir.ExprLen, Type: integer, Operand: &text}},
				{Kind: hir.StmtJump, Label: "loop"},
			}}
			(&functionFacts{function: &function}).reuseFunctionValues(&types.TypeTable{})
			if got := function.Body[1]; got.Kind != hir.StmtLabel {
				t.Fatalf("invariant initialization can be bypassed: %+v", got)
			}
		})
	}
}
