package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestFullOptimizationInlinesSmallPureFunction(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	parameter := hir.Expression{Kind: hir.ExprLocal, Local: "value", Type: integer}
	one := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}
	program := hir.Program{Functions: []hir.Function{
		{ID: "increment", Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}}, Locals: []hir.Local{{ID: "value", Type: integer}}, Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &parameter, Right: &one}}}}},
		{ID: "main", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, Function: "increment", ResultCount: 1, Args: []hir.Expression{{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("41")}}}}}}},
	}}
	optimized, err := Apply(program, LevelFull)
	if err != nil {
		t.Fatal(err)
	}
	result := optimized.Functions[1].Body[0].Results[0]
	if result.Kind != hir.ExprBinary || result.Left == nil || result.Left.Kind != hir.ExprLiteral {
		t.Fatalf("small pure call was not inlined: %#v", result)
	}
}

func TestFullOptimizationKeepsCallsWithRepeatedArgumentsOrPanickingBodies(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	parameter := hir.Expression{Kind: hir.ExprLocal, Local: "value", Type: integer}
	one := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}
	for _, expr := range []hir.Expression{
		{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &parameter, Right: &parameter},
		{Kind: hir.ExprBinary, Type: integer, Operator: "/", Left: &one, Right: &parameter},
	} {
		callee := hir.Function{
			ID: "kernel", Locals: []hir.Local{{ID: "value", Type: integer}},
			Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}},
			Body:      []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{expr}}},
		}
		call := hir.Expression{Kind: hir.ExprCallDirect, Function: callee.ID, ResultCount: 1, Args: []hir.Expression{one}}
		caller := hir.Function{ID: "main", Body: []hir.Statement{{Kind: hir.StmtExpr, Expr: call}}}
		optimized := inlineSmallPureCalls([]hir.Function{callee, caller})
		if got := optimized[1].Body[0].Expr; got.Kind != hir.ExprCallDirect || got.Function != callee.ID {
			t.Errorf("call to %s body expanded to %s", expr.Operator, got.Kind)
		}
	}
}
