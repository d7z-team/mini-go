package optimize

import (
	"maps"
	"slices"
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestScalarSchedulingPreservesDependenciesAndCallBoundary(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	a := hir.Expression{Kind: hir.ExprLocal, Local: "a", Type: integer}
	b := hir.Expression{Kind: hir.ExprLocal, Local: "b", Type: integer}
	x := hir.Expression{Kind: hir.ExprLocal, Local: "x", Type: integer}
	y := hir.Expression{Kind: hir.ExprLocal, Local: "y", Type: integer}
	body := []hir.Statement{
		{Kind: hir.StmtStoreLocal, Local: "a", Expr: x},
		{Kind: hir.StmtStoreLocal, Local: "b", Expr: y},
		{Kind: hir.StmtStoreLocal, Local: "c", Expr: hir.Expression{Kind: hir.ExprBinary, Operator: "+", Left: &a, Right: &x, Type: integer}},
		{Kind: hir.StmtStoreLocal, Local: "a", Expr: b},
		{Kind: hir.StmtStoreLocal, Local: "d", Expr: hir.Expression{Kind: hir.ExprBinary, Operator: "+", Left: &a, Right: &y, Type: integer}},
		{Kind: hir.StmtExpr, Expr: hir.Expression{Kind: hir.ExprCallDirect, Function: "observe"}},
		{Kind: hir.StmtStoreLocal, Local: "b", Expr: hir.Expression{Kind: hir.ExprLocal, Local: "c", Type: integer}},
		{Kind: hir.StmtStoreLocal, Local: "a", Expr: y},
		{Kind: hir.StmtStoreLocal, Local: "e", Expr: b},
	}
	fn := hir.Function{Body: slices.Clone(body)}
	facts := functionFacts{function: &fn}
	if !facts.scheduleScalarStores(&types.TypeTable{}) {
		t.Fatal("independent producer blocked the ready consumer")
	}
	// This small reference evaluates copies and additions and observes locals
	// at the call. Reordering must preserve RAW/WAR/WAW and the call snapshot.
	run := func(statements []hir.Statement, left, right int64) []map[string]int64 {
		values := map[string]int64{"x": left, "y": right}
		var observed []map[string]int64
		for _, statement := range statements {
			if statement.Kind == hir.StmtExpr {
				observed = append(observed, maps.Clone(values))
				continue
			}
			expression := statement.Expr
			if expression.Kind == hir.ExprBinary {
				values[statement.Local] = values[expression.Left.Local] + values[expression.Right.Local]
			} else {
				values[statement.Local] = values[expression.Local]
			}
		}
		return append(observed, values)
	}
	for left := int64(-3); left <= 3; left++ {
		for right := int64(-3); right <= 3; right++ {
			want, got := run(body, left, right), run(fn.Body, left, right)
			if !slices.EqualFunc(want, got, maps.Equal[map[string]int64, map[string]int64]) {
				t.Fatalf("inputs %d,%d: got %v, want %v", left, right, got, want)
			}
		}
	}
}
