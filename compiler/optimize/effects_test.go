package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestInlineWrapperRetainsRecursiveCallAndLoadsOnlyUsedBody(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	site := hir.Location{File: "lib.mgo", Line: 5, Column: 8}
	call := hir.Expression{Kind: hir.ExprCallDirect, Function: "recursive", Type: integer, ResultCount: 1, CallSite: &site}
	functions := []hir.Function{
		{ID: "recursive", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{call}}}},
		{ID: "wrapper", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{call}}}},
		{ID: "unused", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprZero, Type: integer}}}}},
	}
	module := hir.Program{ModulePath: "lib", Functions: functions}
	effects := AnalyzeEffects(module, nil)
	if effects["recursive"]&effectRecursive == 0 || effects["wrapper"]&effectRecursive != 0 {
		t.Fatalf("SCC effects: %v", effects)
	}
	loads := map[string]int{}
	receipts := map[string]bool{}
	effectReceipts := map[string]bool{}
	imports := map[string]InlineModule{"lib": {Types: &types.TypeTable{}, Effects: effects, Load: func(id string) (hir.Function, bool) {
		loads[id]++
		for _, fn := range functions {
			if fn.ID == id {
				return fn, true
			}
		}
		return hir.Function{}, false
	}, RecordEffect: func(id string) { effectReceipts[id] = true }, RecordUse: func(id string) { receipts[id] = true }}}
	program := hir.Program{ModulePath: "app", Functions: []hir.Function{{ID: "main", Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, ModulePath: "lib", Function: "wrapper", Type: integer, ResultCount: 1}}}}}}}
	var recursive InlineDecision
	inlineSourceCalls(&program, imports, func(d InlineDecision) {
		if d.Callee == "recursive" {
			recursive = d
		}
	}, nil)
	if program.Functions[0].Body[0].Results[0].Kind != hir.ExprBlock {
		t.Fatal("wrapper was not expanded")
	}
	residual := false
	visitPostorder(&program.Functions[0].Body[0].Results[0], func(e *hir.Expression) {
		residual = residual || e.Kind == hir.ExprCallDirect && e.ModulePath == "lib" && e.Function == "recursive"
	})
	if !residual || loads["wrapper"] != 1 || loads["recursive"] != 0 || loads["unused"] != 0 || !effectReceipts["recursive"] || !receipts["wrapper"] {
		t.Fatalf("residual=%v loads=%v receipts=%v", residual, loads, receipts)
	}
	if recursive.Reason != "recursive call boundary" || recursive.Expanded ||
		recursive.CallerModule != "lib" || recursive.Caller != "wrapper" || recursive.Site != site {
		t.Fatalf("recursive trace: %+v", recursive)
	}
}

func TestEffectsPropagateFrameAndUnknownBoundaries(t *testing.T) {
	for kind, want := range map[hir.ExpressionKind]uint32{hir.ExprRecover: effectFrame, hir.ExprCallValue: effectUnknown} {
		program := hir.Program{Functions: []hir.Function{
			{ID: "leaf", Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: kind}}}}},
			{ID: "wrapper", Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, Function: "leaf"}}}}},
		}}
		effects := AnalyzeEffects(program, nil)
		if effects["wrapper"] != want {
			t.Fatalf("lost %s boundary: %v", kind, effects)
		}
	}
}

func TestInlineUsesProvidedEffectsForPartialBodies(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	imports := map[string]InlineModule{"lib": {
		Types: &types.TypeTable{}, Effects: map[string]uint32{"wrapper": 0, "hidden": 0},
		Functions: []hir.Function{{ID: "wrapper", Signature: types.FunctionSignature{Results: []types.TypeRef{integer}}, Body: []hir.Statement{{
			Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, Function: "hidden", Type: integer, ResultCount: 1}},
		}}}},
	}}
	program := hir.Program{ModulePath: "app", Functions: []hir.Function{{ID: "main", Body: []hir.Statement{{
		Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprCallDirect, ModulePath: "lib", Function: "wrapper", Type: integer, ResultCount: 1}},
	}}}}}
	inlineSourceCalls(&program, imports, nil, nil)
	result := program.Functions[0].Body[0].Results[0]
	residual := false
	visitPostorder(&result, func(e *hir.Expression) {
		residual = residual || e.Kind == hir.ExprCallDirect && e.ModulePath == "lib" && e.Function == "hidden"
	})
	if result.Kind != hir.ExprBlock || !residual {
		t.Fatalf("partial body lost its complete effect summary: %+v", result)
	}
}
