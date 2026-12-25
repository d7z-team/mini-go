package optimize

import (
	"math"
	"strconv"
	"testing"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func TestIntegerComparisonPreservesEffectsAndUnknownLoopBounds(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	boolean := types.Builtin(types.PrimitiveBool)
	local := hir.Expression{Kind: hir.ExprLocal, Type: integer, Local: "index"}
	seven := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("7")}
	eight := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("8")}
	mask := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "&", Left: &local, Right: &seven}
	condition := hir.Expression{Kind: hir.ExprBinary, Type: boolean, Operator: "<", Left: &mask, Right: &eight}
	for _, variant := range []string{"bounded", "call", "unknown_bound", "division"} {
		t.Run(variant, func(t *testing.T) {
			expression := cloneExpression(condition)
			switch variant {
			case "call":
				expression.Left.Left = &hir.Expression{Kind: hir.ExprCallDirect, Function: "effect", Type: integer}
			case "unknown_bound":
				expression.Left = &local
			case "division":
				expression.Left.Operator = "/"
				expression.Left.Right = &hir.Expression{Kind: hir.ExprLocal, Local: "divisor", Type: integer}
			}
			function := hir.Function{Body: []hir.Statement{{Kind: hir.StmtReturn, Results: []hir.Expression{expression}}}}
			foldIntegerComparisons(&function, &types.TypeTable{})
			result := function.Body[0].Results[0]
			if variant == "bounded" {
				if result.Kind != hir.ExprLiteral || result.Value == nil || result.Value.Text != "true" {
					t.Fatalf("bounded comparison = %+v", result)
				}
			} else if result.Kind != hir.ExprBinary {
				t.Fatalf("comparison with %s = %+v", variant, result)
			}
		})
	}
}

func TestLoopInvariantDivisionRequiresNonzeroRange(t *testing.T) {
	integer := types.Builtin(types.PrimitiveInt)
	local := hir.Expression{Kind: hir.ExprLocal, Local: "input", Type: integer}
	seven := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("7")}
	one := hir.Expression{Kind: hir.ExprLiteral, Type: integer, Value: constant.Scalar("1")}
	mask := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "&", Left: &local, Right: &seven}
	nonzero := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "+", Left: &mask, Right: &one}
	for _, divisor := range []hir.Expression{nonzero, local} {
		division := hir.Expression{Kind: hir.ExprBinary, Type: integer, Operator: "/", Left: &local, Right: &divisor}
		function := hir.Function{Body: []hir.Statement{
			{Kind: hir.StmtStoreLocal, Local: "result", Expr: one},
			{Kind: hir.StmtLabel, Label: "loop"},
			{Kind: hir.StmtStoreLocal, Local: "result", Expr: division},
			{Kind: hir.StmtJump, Label: "loop"},
		}}
		(&functionFacts{function: &function}).reuseFunctionValues(&types.TypeTable{})
		if divisor.Kind == hir.ExprBinary {
			if got := function.Body[1]; got.Kind != hir.StmtStoreLocal || got.Expr.Kind != hir.ExprBinary || got.Expr.Operator != "/" {
				t.Fatalf("nontrapping invariant = %+v", function.Body)
			}
		} else if got := function.Body[1]; got.Kind != hir.StmtLabel {
			t.Fatalf("possibly trapping division moved: %+v", function.Body)
		}
	}
}

func FuzzIntegerExpressionRanges(f *testing.F) {
	f.Add(byte(0), int64(-128), int64(127), int64(1), false)
	f.Add(byte(0), int64(127), int64(7), int64(127), false)
	f.Add(byte(3), int64(math.MaxInt64), int64(math.MaxInt64), int64(1), false)
	f.Add(byte(3), int64(-1), int64(-1), int64(math.MinInt64), true)
	f.Fuzz(func(t *testing.T, width byte, input, mask, offset int64, subtract bool) {
		kind := [...]types.PrimitiveKind{types.PrimitiveInt8, types.PrimitiveInt16, types.PrimitiveInt32, types.PrimitiveInt64}[width%4]
		typ := types.Builtin(kind)
		normalize := func(value int64) int64 {
			switch kind {
			case types.PrimitiveInt8:
				return int64(int8(value))
			case types.PrimitiveInt16:
				return int64(int16(value))
			case types.PrimitiveInt32:
				return int64(int32(value))
			default:
				return value
			}
		}
		input, mask, offset = normalize(input), normalize(mask), normalize(offset)
		local := hir.Expression{Kind: hir.ExprLocal, Local: "input", Type: typ}
		maskValue := hir.Expression{Kind: hir.ExprLiteral, Type: typ, Value: constant.Scalar(strconv.FormatInt(mask, 10))}
		offsetValue := hir.Expression{Kind: hir.ExprLiteral, Type: typ, Value: constant.Scalar(strconv.FormatInt(offset, 10))}
		masked := hir.Expression{Kind: hir.ExprBinary, Type: typ, Operator: "&", Left: &local, Right: &maskValue}
		expression := hir.Expression{Kind: hir.ExprBinary, Type: typ, Operator: "+", Left: &masked, Right: &offsetValue}
		value := normalize((input & mask) + offset)
		if subtract {
			expression.Operator = "-"
			value = normalize((input & mask) - offset)
		}
		bounds, safe := integerExpressionRange(expression, &types.TypeTable{}, 16)
		if !safe || value < bounds.minimum || value > bounds.maximum {
			t.Fatalf("type=%v (%d & %d) %s %d = %d outside [%d, %d], safe=%t", kind, input, mask, expression.Operator, offset, value, bounds.minimum, bounds.maximum, safe)
		}
	})
}
