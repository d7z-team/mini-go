package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/emit"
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

func TestImportedInlineGrowthPreservesRemainingCallDependencies(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	parameter := hir.Expression{Kind: hir.ExprLocal, Local: "value", Type: integer}
	imports := make(map[string]InlineModule)
	for index, module := range []string{"a", "b", "c"} {
		expression := parameter
		if module != "c" {
			expression = hir.Expression{Kind: hir.ExprCallDirect, ModulePath: []string{"b", "c"}[index], Function: "fn.Value", Type: integer, Args: []hir.Expression{parameter}, ResultCount: 1, ResultTypes: []types.TypeRef{integer}}
		}
		for range 35 {
			left := expression
			expression = hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &left, Right: &parameter}
		}
		imports[module] = InlineModule{Types: &types.TypeTable{}, Functions: []hir.Function{{
			Assembly: true, ID: "fn.Value", Locals: []hir.Local{{ID: "value", Type: integer}},
			Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}},
			Body:      []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{expression}}},
		}}}
	}
	program := hir.Program{ModulePath: "main", Package: "main", Requirements: []hir.Requirement{{Kind: "source", ModulePath: "a"}}, Functions: []hir.Function{{
		ID: "fn.Main", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}},
		Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, ModulePath: "a", Function: "fn.Value", Type: integer, Args: []hir.Expression{{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}}, ResultCount: 1, ResultTypes: []types.TypeRef{integer}}}}},
	}}}
	stoppedAtGrowthLimit := false
	optimized, err := ApplyWithImports(program, LevelFull, imports, func(decision InlineDecision) {
		stoppedAtGrowthLimit = stoppedAtGrowthLimit || decision.CalleeModule == "c" && !decision.Expanded
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stoppedAtGrowthLimit {
		t.Fatal("scenario did not reach the caller growth limit")
	}
	if _, err := emit.Lower(optimized); err != nil {
		t.Fatalf("bounded inlining must preserve transitive call dependencies: %v", err)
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
		optimized, _ := inlineSmallPureCalls([]hir.Function{callee, caller})
		if got := optimized[1].Body[0].Expr; got.Kind != hir.ExprCallDirect || got.Function != callee.ID {
			t.Errorf("call to %s body expanded to %s", expr.Operator, got.Kind)
		}
	}
}
