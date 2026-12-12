package lower

import (
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/constant"
)

type exactComplex struct {
	realPart      constant.Rational
	imaginaryPart constant.Rational
}

func foldExactRationalBinary(operator string, left, right constant.Rational) (constant.Rational, bool) {
	switch operator {
	case "+":
		return constant.AddRational(left, right)
	case "-":
		return constant.SubtractRational(left, right)
	case "*":
		return constant.MultiplyRational(left, right)
	case "/":
		return constant.DivideRational(left, right)
	default:
		return constant.Rational{}, false
	}
}

func foldExactRationalCompare(operator string, left, right constant.Rational) (*constant.Value, bool) {
	comparison := constant.CompareRational(left, right)
	switch operator {
	case "==":
		return booleanConstant(comparison == 0), true
	case "!=":
		return booleanConstant(comparison != 0), true
	case "<":
		return booleanConstant(comparison < 0), true
	case "<=":
		return booleanConstant(comparison <= 0), true
	case ">":
		return booleanConstant(comparison > 0), true
	case ">=":
		return booleanConstant(comparison >= 0), true
	default:
		return nil, false
	}
}

func foldExactComplexBinary(operator string, left, right exactComplex) (exactComplex, bool) {
	value, ok := constant.Binary(operator,
		constant.Value{Real: left.realPart.String(), Imag: left.imaginaryPart.String(), Type: "Complex128"},
		constant.Value{Real: right.realPart.String(), Imag: right.imaginaryPart.String(), Type: "Complex128"})
	if !ok {
		return exactComplex{}, false
	}
	return decodeExactComplex(&value)
}

func exactRationalConstant(number constant.Rational) (*constant.Value, bool) {
	value, ok := constant.Numeric(number.String(), "Float64", true)
	return value.Ref(), ok
}

func constantRational(value *constant.Value) (constant.Rational, bool) {
	if value == nil {
		return constant.Rational{}, false
	}
	return value.Rational()
}

func constantNegativeZero(value *constant.Value) bool {
	if value == nil || !strings.HasPrefix(value.Text, "-") {
		return false
	}
	number, ok := value.Rational()
	return ok && number.IsZero()
}

func decodeExactComplex(value *constant.Value) (exactComplex, bool) {
	if value == nil || value.Kind() != constant.ComplexValue {
		return exactComplex{}, false
	}
	realPart, realOK := constant.ParseRationalLiteral(value.Real)
	imagPart, imagOK := constant.ParseRationalLiteral(value.Imag)
	return exactComplex{realPart: realPart, imaginaryPart: imagPart}, realOK && imagOK
}

func (l *lowerer) constExactRational(raw *constant.Value, typ string) (constant.Rational, bool) {
	kind := l.underlyingConstType(typ)
	if raw != nil && isComplexType(kind) && raw.Imag == "0" {
		return constant.ParseRationalLiteral(raw.Real)
	}
	if !isIntegerType(kind) && !isFloatType(kind) {
		return constant.Rational{}, false
	}
	return constantRational(raw)
}

func (l *lowerer) constExactComplex(raw *constant.Value, typ string) (exactComplex, bool) {
	kind := l.underlyingConstType(typ)
	if isComplexType(kind) {
		return decodeExactComplex(raw)
	}
	if isIntegerType(kind) || isFloatType(kind) {
		realPart, ok := constantRational(raw)
		if !ok {
			return exactComplex{}, false
		}
		zero, _ := constant.NewRational("0", "1")
		return exactComplex{realPart: realPart, imaginaryPart: zero}, true
	}
	return exactComplex{}, false
}

func (l *lowerer) rationalConstantForType(value constant.Rational, typ string, untyped bool) (*constant.Value, bool) {
	if untyped {
		return exactRationalConstant(value)
	}
	kind := l.underlyingConstType(typ)
	bits := 64
	if kind == "Float32" {
		bits = 32
	}
	converted, ok := constant.RationalFloat(value, bits)
	if !ok {
		return nil, false
	}
	return floatConstant(converted)
}

func (l *lowerer) complexConstantForType(value exactComplex, typ string, untyped bool) (*constant.Value, bool) {
	if untyped {
		return &constant.Value{
			Real: value.realPart.String(), Imag: value.imaginaryPart.String(),
			Type: "Complex128", Untyped: true,
		}, value.realPart.Valid() && value.imaginaryPart.Valid()
	}
	kind := l.underlyingConstType(typ)
	bits := 64
	if kind == "Complex128" {
		bits = 128
	}
	componentBits := bits / 2
	realPart, realOK := constant.RationalFloat(value.realPart, componentBits)
	imagPart, imagOK := constant.RationalFloat(value.imaginaryPart, componentBits)
	if !realOK || !imagOK {
		return nil, false
	}
	return &constant.Value{
		Real: strconv.FormatFloat(realPart, 'g', -1, 64),
		Imag: strconv.FormatFloat(imagPart, 'g', -1, 64),
		Type: "Complex128",
	}, true
}
