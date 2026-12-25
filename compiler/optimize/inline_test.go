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
	increment := hir.Function{
		ID: "increment", Locals: []hir.Local{{ID: "value", Type: integer}},
		Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}},
		Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{
			Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &parameter, Right: &one,
		}}}},
	}
	call := hir.Expression{
		Kind: hir.ExprCallDirect, Function: increment.ID, ResultCount: 1,
		Args: []hir.Expression{{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("41")}},
	}
	main := hir.Function{
		ID: "main", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}},
		Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{call}}},
	}
	program := hir.Program{Functions: []hir.Function{increment, main}}
	optimized, err := Apply(program, LevelFull)
	if err != nil {
		t.Fatal(err)
	}
	result := optimized.Functions[1].Body[0].Results[0]
	if result.Kind != hir.ExprBinary || result.Operator != "+" || result.Left == nil || result.Left.Kind != hir.ExprLiteral || result.Left.Value.Text != "41" {
		t.Fatalf("small pure call was not inlined: %#v", result)
	}
}

func TestInlineTypeConflictPreservesCaller(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	local := types.TypeNode{ID: "local", Kind: types.Named, Identity: types.TypeKey{ModulePath: "shared", DeclID: "Count"}, Underlying: integer}
	foreign := local
	foreign.ID = "foreign"
	slice := types.TypeNode{ID: "counts", Kind: types.Slice, Elem: types.Ref(foreign)}
	imports := map[string]InlineModule{"lib": {
		Types: types.NewTable(slice, foreign),
		Functions: []hir.Function{{
			ID: "work", Locals: []hir.Local{{ID: "values", Type: types.Ref(slice)}},
			Body: []hir.Statement{{Kind: hir.StmtReturn}},
		}},
	}}
	program := hir.Program{ModulePath: "app", TypeTable: *types.NewTable(local), Functions: []hir.Function{{
		ID: "main", Body: []hir.Statement{{Kind: hir.StmtExpr, Expr: hir.Expression{Kind: hir.ExprCallDirect, ModulePath: "lib", Function: "work"}}},
	}}}
	var decision InlineDecision
	inlineSourceCalls(&program, imports, func(d InlineDecision) { decision = d }, nil)
	if decision.Expanded || decision.Reason != "duplicate type identity shared.Count" || program.Functions[0].Body[0].Expr.Kind != hir.ExprCallDirect {
		t.Fatalf("expected a residual call on type conflict: %+v", decision)
	}
	if _, ok := program.TypeTable.Node(types.Ref(slice)); ok || len(program.TypeTable.Nodes) != 1 {
		t.Fatalf("partial type import: %+v", program.TypeTable.Nodes)
	}
}

func TestImportedInlineGrowthPreservesRemainingCallDependencies(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	parameter := hir.Expression{Kind: hir.ExprLocal, Local: "value", Type: integer}
	imports := make(map[string]InlineModule)
	modules := []string{"a", "b", "c", "d", "e"}
	for index, module := range modules {
		expression := parameter
		if index+1 < len(modules) {
			expression = hir.Expression{Kind: hir.ExprCallDirect, ModulePath: modules[index+1], Function: "fn.Value", Type: integer, Args: []hir.Expression{parameter}, ResultCount: 1, ResultTypes: []types.TypeRef{integer}}
		}
		for range 24 {
			left := expression
			expression = hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &left, Right: &parameter}
		}
		imports[module] = InlineModule{Types: &types.TypeTable{}, Functions: []hir.Function{{
			ID: "fn.Value", Locals: []hir.Local{{ID: "value", Type: integer}},
			Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}},
			Body:      []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{expression}}},
		}}}
	}
	requirements := []hir.Requirement{{Kind: "source", ModulePath: "a"}, {Kind: "source", ModulePath: "other"}}
	program := hir.Program{ModulePath: "main", Package: "main", Requirements: requirements[:1], Functions: []hir.Function{{
		ID: "fn.Main", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}},
		Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, ModulePath: "a", Function: "fn.Value", Type: integer, Args: []hir.Expression{{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}}, ResultCount: 1, ResultTypes: []types.TypeRef{integer}}}}},
	}}}
	stoppedAtGrowthLimit := false
	optimized, err := ApplyWithImports(program, LevelFull, imports, func(decision InlineDecision) {
		stoppedAtGrowthLimit = stoppedAtGrowthLimit || decision.CalleeModule == "d" && decision.Reason == "call-site growth or depth exceeds budget"
	})
	if err != nil {
		t.Fatal(err)
	}
	if requirements[1].ModulePath != "other" {
		t.Fatalf("inlining overwrote an unrelated dependency: %+v", requirements[1])
	}
	if !stoppedAtGrowthLimit {
		t.Fatal("scenario did not reach the caller growth limit")
	}
	if _, err := emit.Lower(optimized); err != nil {
		t.Fatalf("bounded inlining must preserve transitive call dependencies: %v", err)
	}
}

func TestLeafSubstitutionRequiresSingleUseAndSafeOperators(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	parameter := hir.Expression{Kind: hir.ExprLocal, Local: "value", Type: integer}
	one := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}
	zero := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("0")}
	for _, operator := range []string{"/", "%"} {
		expr := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: operator, Left: &parameter, Right: &one}
		if substitutionCost(&expr, &types.TypeTable{}, nil) == 0 {
			t.Errorf("expected a safe expression for value %s 1", operator)
		}
	}
	for _, expr := range []hir.Expression{
		{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &parameter, Right: &parameter},
		{Kind: hir.ExprBinary, Type: integer, Operator: "%", Left: &parameter, Right: &zero},
		{Kind: hir.ExprBinary, Type: integer, Operator: "/", Left: &one, Right: &parameter},
	} {
		callee := hir.Function{
			ID: "kernel", Locals: []hir.Local{{ID: "value", Type: integer}},
			Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: integer}}, Results: []types.TypeRef{integer}},
			Body:      []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{expr}}},
		}
		call := hir.Expression{Kind: hir.ExprCallDirect, Function: callee.ID, ResultCount: 1, Args: []hir.Expression{one}}
		caller := hir.Function{ID: "main", Body: []hir.Statement{{Kind: hir.StmtExpr, Expr: call}}}
		program := hir.Program{Functions: []hir.Function{callee, caller}}
		inlineSmallPureCalls(&program)
		if got := program.Functions[1].Body[0].Expr; got.Kind != hir.ExprCallDirect || got.Function != callee.ID {
			t.Errorf("call to %s body expanded to %s", expr.Operator, got.Kind)
		}
	}
}

func TestLeafSubstitutionPreservesErrorComparison(t *testing.T) {
	// Comparing two errors can panic when the dynamic type is a slice.
	operand := hir.Expression{Kind: hir.ExprLocal, Type: types.Builtin(types.PrimitiveError), Local: "err"}
	comparison := hir.Expression{Kind: hir.ExprBinary, Operator: "==", Type: types.Builtin(types.PrimitiveBool), Left: &operand, Right: &operand}
	ignore := hir.Function{
		Locals:    []hir.Local{{ID: "unused"}},
		Signature: types.FunctionSignature{Params: []types.TypeParam{{Type: comparison.Type}}},
		Body:      []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprLiteral, Value: constant.Scalar("7")}}}},
	}
	call := hir.Expression{Kind: hir.ExprCallDirect, Args: []hir.Expression{comparison}}
	if substituteLeaf(&call, &ignore, &types.TypeTable{}) {
		t.Fatal("discarded a potentially panicking error comparison")
	}
}
