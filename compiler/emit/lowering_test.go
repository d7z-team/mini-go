package emit

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestLowerProducesExecutableInstructions(t *testing.T) {
	left := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`2`)}
	right := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`3`)}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() Int64"),
			Body: []hir.Statement{{
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:     hir.ExprBinary,
					Operator: "+",
					Left:     &left,
					Right:    &right,
				}},
			}},
		}},
		Exports: []hir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	if len(artifact.Constants) != 2 {
		t.Fatalf("expected two constants, got %d", len(artifact.Constants))
	}
	if got := functionOperations(t, artifact.Functions[0])[0].Op; got != ir.OpBinary {
		t.Fatalf("expected binary instruction, got %q", got)
	}
	if got := functionOperations(t, artifact.Functions[0])[1].Op; got != ir.OpReturn {
		t.Fatalf("expected return instruction, got %q", got)
	}
}

func TestLabelLocationsShareTheFollowingExecutablePC(t *testing.T) {
	artifact, symbols, err := LowerUnvalidatedWithSymbols(hir.Program{
		ModulePath: "example/module", Package: "main",
		Functions: []hir.Function{{ID: "fn.main", Name: "main", Body: []hir.Statement{
			{Kind: hir.StmtLabel, Label: "entry", SourcePoints: []hir.Location{{File: "main.mgo", Line: 2, Column: 1}}},
			{Kind: hir.StmtReturn, SourcePoints: []hir.Location{{File: "main.mgo", Line: 3, Column: 1}}},
			{Kind: hir.StmtLabel, Label: "end", SourcePoints: []hir.Location{{File: "main.mgo", Line: 4, Column: 1}}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	locations := symbols.Functions[0].Locations
	if len(artifact.Functions[0].Code.Instructions) != 1 || len(locations) != 1 || locations[0].PC != 0 {
		t.Fatalf("executable symbols: %+v", locations)
	}
	if len(locations[0].Points) != 2 || locations[0].Points[0].Line != 2 || locations[0].Points[1].Line != 3 {
		t.Fatalf("label and return locations: %+v", locations[0].Points)
	}
}

func TestInlineSourceOwnerAcrossGeneratedCall(t *testing.T) {
	_, symbols, err := LowerUnvalidatedWithSymbols(hir.Program{
		ModulePath: "app", Package: "main",
		Functions: []hir.Function{{ID: "fn.main", Body: []hir.Statement{{
			Kind: hir.StmtReturn,
			Inline: []hir.InlineSite{
				{Module: "lib", Function: "fn.wrapper", LocalPrefix: ".inline.1."},
				{Module: "util", Function: "fn.work", LocalPrefix: ".inline.2.", Call: hir.Location{File: "lib.mgo", Line: 2}},
			},
			SourcePoints: []hir.Location{{File: "util.mgo", Line: 4}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fn := symbols.Functions[0]
	if len(fn.InlineSites) != 1 || fn.InlineSites[0].Call.Module != "lib" ||
		len(fn.Locations) != 1 || len(fn.Locations[0].Points) != 1 || fn.Locations[0].Points[0].Module != "util" {
		t.Fatalf("inline source ownership: %+v", fn)
	}
}

func TestLowerLogicalBinaryUsesShortCircuitControlFlow(t *testing.T) {
	left := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Bool"), Value: constant.Scalar(`false`)}
	right := hir.Expression{Kind: hir.ExprCallDirect, Function: "fn.fail", ResultCount: 1}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.fail",
			Name:      "Fail",
			Signature: testHIRSignature("function() Bool"),
			Body: []hir.Statement{{
				Kind:    hir.StmtReturn,
				Results: []hir.Expression{{Kind: hir.ExprLiteral, Type: testHIRType("Bool"), Value: constant.Scalar(`true`)}},
			}},
		}, {
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() Bool"),
			Body: []hir.Statement{{
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:     hir.ExprBinary,
					Operator: "&&",
					Left:     &left,
					Right:    &right,
				}},
			}},
		}},
		Exports: []hir.Export{{Name: "Main", Kind: "function", ID: "fn.main"}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	fn := artifact.Functions[1]
	var sawJumpIf, sawLogicalBinary bool
	for _, inst := range functionOperations(t, fn) {
		sawJumpIf = sawJumpIf || inst.Op == ir.OpJumpIf
		if inst.Op == ir.OpBinary {
			var payload ir.OperatorPayload
			if err := ir.ReadInstructionPayload(inst.Payload, &payload); err != nil {
				t.Fatalf("decode operator payload: %v", err)
			}
			sawLogicalBinary = sawLogicalBinary || payload.Operator == "&&"
		}
	}
	if !sawJumpIf || sawLogicalBinary {
		t.Fatalf("expected short-circuit control flow without logical binary, locals=%#v instructions=%#v", fn.Locals, functionOperations(t, fn))
	}
}

func TestLowerBuiltinLenCapExpressions(t *testing.T) {
	array := hir.Expression{
		Kind: hir.ExprSequence,
		Type: testHIRType("Slice<Int64>"),
		Elements: []hir.Expression{
			{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)},
			{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`2`)},
		},
	}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() tuple(Int, Int)"),
			Body: []hir.Statement{{
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:    hir.ExprLen,
					Operand: &array,
				}, {
					Kind:    hir.ExprCap,
					Operand: &array,
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	var sawLen, sawCap bool
	for _, inst := range functionOperations(t, artifact.Functions[0]) {
		sawLen = sawLen || inst.Op == ir.OpLen
		sawCap = sawCap || inst.Op == ir.OpCap
	}
	if !sawLen || !sawCap {
		t.Fatalf("expected len/cap instructions, got %#v", functionOperations(t, artifact.Functions[0]))
	}
}

func TestLowerBuiltinAppendDeleteExpressions(t *testing.T) {
	array := hir.Expression{
		Kind: hir.ExprSequence,
		Type: testHIRType("Slice<Int64>"),
		Elements: []hir.Expression{
			{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)},
		},
	}
	key := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)}
	value := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`2`)}
	m := hir.Expression{
		Kind:    hir.ExprMap,
		Type:    testHIRType("Map<Int64, Int64>"),
		Entries: []hir.MapEntry{{Key: key, Value: value}},
	}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() Slice<Int64>"),
			Body: []hir.Statement{{
				Kind: hir.StmtExpr,
				Expr: hir.Expression{
					Kind:    hir.ExprDelete,
					Operand: &m,
					Index:   &key,
				},
			}, {
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:    hir.ExprAppend,
					Operand: &array,
					Args: []hir.Expression{
						{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`2`)},
						{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`3`)},
					},
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	var sawAppend, sawDelete bool
	for _, inst := range functionOperations(t, artifact.Functions[0]) {
		sawAppend = sawAppend || inst.Op == ir.OpAppend
		sawDelete = sawDelete || inst.Op == ir.OpDelete
	}
	if !sawAppend || !sawDelete {
		t.Fatalf("expected append/delete instructions, got %#v", functionOperations(t, artifact.Functions[0]))
	}
}

func TestLowerMapIndexOKExpression(t *testing.T) {
	key := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("String"), Value: constant.String("k", "String", false).Ref()}
	value := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`42`)}
	m := hir.Expression{
		Kind:    hir.ExprMap,
		Type:    testHIRType("Map<String, Int64>"),
		Entries: []hir.MapEntry{{Key: key, Value: value}},
	}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() tuple(Int64, Bool)"),
			Body: []hir.Statement{{
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:    hir.ExprLoadIndexOK,
					Operand: &m,
					Index:   &key,
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	var sawMapIndexOK bool
	for _, inst := range functionOperations(t, artifact.Functions[0]) {
		sawMapIndexOK = sawMapIndexOK || inst.Op == ir.OpLoadIndexOK
	}
	if !sawMapIndexOK {
		t.Fatalf("expected load_index_ok instruction, got %#v", functionOperations(t, artifact.Functions[0]))
	}
}

func TestLowerBuiltinAppendEllipsisPayload(t *testing.T) {
	array := hir.Expression{
		Kind: hir.ExprSequence,
		Type: testHIRType("Slice<Int64>"),
		Elements: []hir.Expression{
			{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)},
		},
	}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() Slice<Int64>"),
			Body: []hir.Statement{{
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:     hir.ExprAppend,
					Operand:  &array,
					Args:     []hir.Expression{array},
					Ellipsis: true,
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	for _, inst := range functionOperations(t, artifact.Functions[0]) {
		if inst.Op != ir.OpAppend {
			continue
		}
		var payload ir.CountPayload
		if err := ir.ReadInstructionPayload(inst.Payload, &payload); err != nil {
			t.Fatalf("decode append payload failed: %v", err)
		}
		if payload.Count != 1 || !payload.Expand {
			t.Fatalf("expected expanded append payload, got %#v", payload)
		}
		return
	}
	t.Fatalf("expected append instruction, got %#v", functionOperations(t, artifact.Functions[0]))
}

func TestLowerBuiltinClearCopyExpressions(t *testing.T) {
	key := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)}
	value := hir.Expression{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`2`)}
	array := hir.Expression{
		Kind: hir.ExprSequence,
		Type: testHIRType("Slice<Int64>"),
		Elements: []hir.Expression{
			{Kind: hir.ExprLiteral, Type: testHIRType("Int64"), Value: constant.Scalar(`1`)},
		},
	}
	m := hir.Expression{
		Kind:    hir.ExprMap,
		Type:    testHIRType("Map<Int64, Int64>"),
		Entries: []hir.MapEntry{{Key: key, Value: value}},
	}
	artifact, err := lowerTestProgram(t, hir.Program{
		ModulePath: "example/module",
		Package:    "main",
		Functions: []hir.Function{{
			ID:        "fn.main",
			Name:      "main",
			Signature: testHIRSignature("function() Int"),
			Body: []hir.Statement{{
				Kind: hir.StmtExpr,
				Expr: hir.Expression{
					Kind:    hir.ExprClear,
					Operand: &m,
				},
			}, {
				Kind: hir.StmtReturn,
				Results: []hir.Expression{{
					Kind:  hir.ExprCopy,
					Left:  &array,
					Right: &array,
				}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("Lower failed: %v", err)
	}
	var sawClear, sawCopy bool
	for _, inst := range functionOperations(t, artifact.Functions[0]) {
		sawClear = sawClear || inst.Op == ir.OpClear
		sawCopy = sawCopy || inst.Op == ir.OpCopy
	}
	if !sawClear || !sawCopy {
		t.Fatalf("expected clear/copy instructions, got %#v", functionOperations(t, artifact.Functions[0]))
	}
}
