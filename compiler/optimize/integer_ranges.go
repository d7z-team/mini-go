package optimize

import (
	"math"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

type integerRange struct{ minimum, maximum int64 }

// integerExpressionRange bounds a pure, nontrapping integer expression. A
// wrapped result falls back to its type's bounds. The analysis is deliberately
// bounded and does not infer a relationship between unrelated input locals.
func integerExpressionRange(expression hir.Expression, table *types.TypeTable, budget int) (integerRange, bool) {
	info, integer := types.NumericTypeInfo(table, expression.Type)
	if budget <= 0 || !integer || info.Kind != types.NumericSigned && info.Kind != types.NumericUnsigned || len(expression.Statements) != 0 {
		return integerRange{}, false
	}
	full := integerRange{math.MinInt64, math.MaxInt64}
	if info.Kind == types.NumericUnsigned {
		if info.Bits == 64 {
			return integerRange{}, false
		}
		full = integerRange{0, 1<<info.Bits - 1}
	} else if info.Bits < 64 {
		full = integerRange{-1 << (info.Bits - 1), 1<<(info.Bits-1) - 1}
	}
	bounded := full
	switch expression.Kind {
	case hir.ExprLocal:
	case hir.ExprZero:
		bounded = integerRange{}
	case hir.ExprLiteral:
		if expression.Value == nil {
			return integerRange{}, false
		}
		number, valid := expression.Value.Rational()
		if !valid || number.Denominator != "1" {
			return integerRange{}, false
		}
		value, err := strconv.ParseInt(number.Numerator, 10, 64)
		if err != nil {
			return integerRange{}, false
		}
		bounded = integerRange{value, value}
	case hir.ExprLen, hir.ExprCap:
		if expression.Operand == nil || expression.Operand.Kind != hir.ExprLocal || len(expression.Operand.Statements) != 0 {
			return integerRange{}, false
		}
		view := types.View(table, expression.Operand.Type)
		primitive, _ := view.Primitive()
		if view.Shape() != types.Array && view.Shape() != types.Slice && (primitive != types.PrimitiveString || expression.Kind == hir.ExprCap) {
			return integerRange{}, false
		}
		bounded.minimum = 0
	case hir.ExprConvert, hir.ExprUnary:
		if expression.Operand == nil {
			return integerRange{}, false
		}
		operand, safe := integerExpressionRange(*expression.Operand, table, budget-1)
		if !safe {
			return integerRange{}, false
		}
		if expression.Kind == hir.ExprConvert || expression.Operator == "+" {
			bounded = operand
		} else if expression.Operator == "-" {
			if operand.minimum != math.MinInt64 {
				bounded = integerRange{-operand.maximum, -operand.minimum}
			}
		} else if expression.Operator != "^" {
			return integerRange{}, false
		}
	case hir.ExprBinary:
		if expression.Left == nil || expression.Right == nil {
			return integerRange{}, false
		}
		left, leftSafe := integerExpressionRange(*expression.Left, table, budget/2)
		right, rightSafe := integerExpressionRange(*expression.Right, table, budget/2)
		if !leftSafe || !rightSafe {
			return integerRange{}, false
		}
		switch expression.Operator {
		case "+", "-":
			if expression.Operator == "-" {
				if right.minimum == math.MinInt64 {
					return full, true
				}
				right = integerRange{-right.maximum, -right.minimum}
			}
			low, high := left.minimum+right.minimum, left.maximum+right.maximum
			lowOverflow := right.minimum > 0 && low < left.minimum || right.minimum < 0 && low > left.minimum
			highOverflow := right.maximum > 0 && high < left.maximum || right.maximum < 0 && high > left.maximum
			if !lowOverflow && !highOverflow {
				bounded = integerRange{low, high}
			}
		case "&":
			if right.minimum == right.maximum && right.minimum >= 0 {
				bounded = integerRange{0, right.maximum}
			} else if left.minimum == left.maximum && left.minimum >= 0 {
				bounded = integerRange{0, left.maximum}
			} else if left.minimum >= 0 && right.minimum >= 0 {
				bounded = integerRange{0, min(left.maximum, right.maximum)}
			}
		case "*", "|", "^", "&^":
		case "/", "%":
			if right.minimum <= 0 && right.maximum >= 0 {
				return integerRange{}, false
			}
		default:
			return integerRange{}, false
		}
	default:
		return integerRange{}, false
	}
	if bounded.minimum < full.minimum || bounded.maximum > full.maximum {
		return full, true
	}
	return bounded, true
}

func foldIntegerComparisons(function *hir.Function, table *types.TypeTable) bool {
	if function.Assembly {
		return false
	}
	changed := false
	for i := range function.Body {
		for expression := range statementExpressions(&function.Body[i]) {
			visitValueExpression(expression, func(expression *hir.Expression) bool {
				if expression.Kind != hir.ExprBinary || expression.Left == nil || expression.Right == nil || len(expression.Statements) != 0 {
					return true
				}
				left, leftSafe := integerExpressionRange(*expression.Left, table, 16)
				right, rightSafe := integerExpressionRange(*expression.Right, table, 16)
				if !leftSafe || !rightSafe {
					return true
				}
				var always, never bool
				switch expression.Operator {
				case "<":
					always, never = left.maximum < right.minimum, left.minimum >= right.maximum
				case "<=":
					always, never = left.maximum <= right.minimum, left.minimum > right.maximum
				case ">":
					always, never = left.minimum > right.maximum, left.maximum <= right.minimum
				case ">=":
					always, never = left.minimum >= right.maximum, left.maximum < right.minimum
				case "==", "!=":
					always = left.minimum == left.maximum && left == right
					never = left.maximum < right.minimum || right.maximum < left.minimum
					if expression.Operator == "!=" {
						always, never = never, always
					}
				}
				if always || never {
					*expression = booleanExpression(*expression, always)
					changed = true
					return false
				}
				return true
			})
		}
	}
	return changed
}
