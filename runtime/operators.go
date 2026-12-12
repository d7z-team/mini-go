package runtime

import (
	"errors"
	"fmt"

	"github.com/d7z-team/mini-go/compiler/types"
)

var errIntegerDivide = errors.New("runtime error: integer divide by zero")

func (m *moduleInstance) evalUnary(operator preparedOperator, value vmValue, numeric types.PrimitiveKind) (vmValue, error) {
	resultType := value.Type
	if value.Type.ref().Kind != types.Primitive {
		value = m.numericOperandValue(value, numeric)
	}
	switch operator {
	case operatorNot:
		out, ok := value.boolValue()
		if !ok {
			return vmValue{}, fmt.Errorf("operator %s expects Bool, got %s", operator, value.Type)
		}
		return newBoolValue(!out), nil
	case operatorReal, operatorImag:
		if !isComplexValue(value) {
			return vmValue{}, fmt.Errorf("operator %s expects complex value, got %s", operator, value.Type)
		}
		out, err := numericAsComplex128(value)
		if err != nil {
			return vmValue{}, err
		}
		part := real(out)
		if operator == operatorImag {
			part = imag(out)
		}
		resultType := "Float64"
		if value.Type.Primitive(types.PrimitiveComplex64) {
			resultType = "Float32"
		}
		return normalizeFloatValue(coerceRuntimeType(resultType), part), nil
	case operatorSub:
		if isComplexValue(value) {
			out, err := numericAsComplex128(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeComplexValue(value.Type, -out)), nil
		}
		if isFloatValue(value) {
			out, err := numericAsFloat64(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeFloatValue(value.Type, -out)), nil
		}
		if isUnsignedIntegerValue(value) {
			out, err := numericAsUint64(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeUnsignedValue(value.Type, -out)), nil
		}
		if isSignedIntegerValue(value) {
			out, err := numericAsInt64(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeSignedValue(value.Type, -out)), nil
		}
		return vmValue{}, fmt.Errorf("operator %s expects numeric value, got %s", operator, value.Type)
	case operatorBitXor:
		if isUnsignedIntegerValue(value) {
			out, err := numericAsUint64(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeUnsignedValue(value.Type, ^out)), nil
		}
		if isSignedIntegerValue(value) {
			out, err := numericAsInt64(value)
			if err != nil {
				return vmValue{}, err
			}
			return restoreNumericType(resultType, normalizeSignedValue(value.Type, ^out)), nil
		}
		return vmValue{}, fmt.Errorf("operator %s expects integer value, got %s", operator, value.Type)
	default:
		return vmValue{}, fmt.Errorf("unsupported unary operator %q", operator)
	}
}

func (m *moduleInstance) evalBinary(operator preparedOperator, left, right vmValue, numeric [2]types.PrimitiveKind) (vmValue, error) {
	if (operator == operatorEqual || operator == operatorNotEqual) &&
		(m.isDynamicComparableWrapper(left) || m.isDynamicComparableWrapper(right)) {
		return m.evalCompare(operator, left, right)
	}
	resultType := left.Type
	if left.Type.ref().Kind != types.Primitive {
		left = m.numericOperandValue(left, numeric[0])
	}
	if right.Type.ref().Kind != types.Primitive {
		right = m.numericOperandValue(right, numeric[1])
	}
	if isIntegerValue(left) && isIntegerValue(right) {
		lk, rk := left.scalarKind, right.scalarKind
		if lk != rk {
			// A shift retains the count's signedness. Mixed comparisons need
			// the original signs to order negative values before unsigned ones.
			switch operator {
			case operatorAdd, operatorSub, operatorMul, operatorDiv, operatorMod:
				lk, rk = vmScalarUnsigned, vmScalarUnsigned
			case operatorBitAnd, operatorBitOr, operatorBitXor, operatorBitClear:
				rk = lk
			}
		}
		bits, kind, err := evalIntegerBits(operator, lk, left.scalar, rk, right.scalar)
		if err != nil {
			return vmValue{}, err
		}
		switch kind {
		case vmScalarSigned:
			return restoreNumericType(resultType, normalizeSignedValue(left.Type, int64(bits))), nil
		case vmScalarUnsigned:
			return restoreNumericType(resultType, normalizeUnsignedValue(left.Type, bits)), nil
		case vmScalarBool:
			return newBoolValue(bits != 0), nil
		}
	}
	switch operator {
	case operatorAdd, operatorSub, operatorMul, operatorDiv, operatorMod:
		if operator == operatorAdd && (isStringValue(left) || isStringValue(right)) {
			if !isStringValue(left) || !isStringValue(right) || !left.Type.Equal(right.Type) {
				return vmValue{}, fmt.Errorf("operator %s requires matching String operands, got %s and %s", operator, left.Type, right.Type)
			}
			text := left.payload().(string) + right.payload().(string)
			return newVMValue(left.Type, text), nil
		}
		out, err := evalFloatOrComplex(operator, left, right)
		return restoreNumericType(resultType, out), err
	case operatorBitAnd, operatorBitOr, operatorBitXor, operatorBitClear, operatorShiftLeft, operatorShiftRight:
		return vmValue{}, fmt.Errorf("operator %s expects integer operands", operator)
	case operatorComplex:
		l, err := numericAsFloat64(left)
		if err != nil {
			return vmValue{}, err
		}
		r, err := numericAsFloat64(right)
		if err != nil {
			return vmValue{}, err
		}
		resultType := "Complex128"
		if left.Type.Primitive(types.PrimitiveFloat32) && right.Type.Primitive(types.PrimitiveFloat32) {
			resultType = "Complex64"
		}
		return normalizeComplexValue(coerceRuntimeType(resultType), complex(l, r)), nil
	case operatorEqual, operatorNotEqual, operatorLess, operatorGreater, operatorLessEqual, operatorGreaterEqual:
		return m.evalCompare(operator, left, right)
	case operatorAnd, operatorOr:
		return evalLogic(operator, left, right)
	default:
		return vmValue{}, fmt.Errorf("unsupported binary operator %q", operator)
	}
}

func evalIntegerBits(operator preparedOperator, leftKind vmScalarKind, leftBits uint64, rightKind vmScalarKind, rightBits uint64) (uint64, vmScalarKind, error) {
	if leftKind == vmScalarSigned {
		l := int64(leftBits)
		if rightKind == vmScalarSigned {
			r := int64(rightBits)
			switch operator {
			case operatorAdd:
				return uint64(l + r), vmScalarSigned, nil
			case operatorSub:
				return uint64(l - r), vmScalarSigned, nil
			case operatorMul:
				return uint64(l * r), vmScalarSigned, nil
			case operatorDiv:
				if r == 0 {
					return 0, leftKind, newGuestPanic(errIntegerDivide)
				}
				return uint64(l / r), vmScalarSigned, nil
			case operatorMod:
				if r == 0 {
					return 0, leftKind, newGuestPanic(errIntegerDivide)
				}
				return uint64(l % r), vmScalarSigned, nil
			case operatorBitAnd:
				return uint64(l & r), vmScalarSigned, nil
			case operatorBitOr:
				return uint64(l | r), vmScalarSigned, nil
			case operatorBitXor:
				return uint64(l ^ r), vmScalarSigned, nil
			case operatorBitClear:
				return uint64(l &^ r), vmScalarSigned, nil
			case operatorShiftLeft, operatorShiftRight:
				if r < 0 {
					return 0, leftKind, newGuestPanic(errors.New("negative shift amount"))
				}
				if operator == operatorShiftLeft {
					return uint64(l << r), vmScalarSigned, nil
				}
				return uint64(l >> r), vmScalarSigned, nil
			case operatorEqual, operatorNotEqual, operatorLess, operatorGreater, operatorLessEqual, operatorGreaterEqual:
				result := l == r
				switch operator {
				case operatorNotEqual:
					result = l != r
				case operatorLess:
					result = l < r
				case operatorGreater:
					result = l > r
				case operatorLessEqual:
					result = l <= r
				case operatorGreaterEqual:
					result = l >= r
				}
				var bits uint64
				if result {
					bits = 1
				}
				return bits, vmScalarBool, nil
			}
		}
		if rightKind == vmScalarUnsigned && (operator == operatorShiftLeft || operator == operatorShiftRight) {
			r := rightBits
			if operator == operatorShiftLeft {
				return uint64(l << r), vmScalarSigned, nil
			}
			return uint64(l >> r), vmScalarSigned, nil
		}
	}
	if leftKind == vmScalarUnsigned {
		l := leftBits
		var r uint64
		switch rightKind {
		case vmScalarUnsigned:
			r = rightBits
		case vmScalarSigned:
			value := int64(rightBits)
			if operator != operatorShiftLeft && operator != operatorShiftRight {
				return 0, 0, nil
			}
			if value < 0 {
				return 0, leftKind, newGuestPanic(errors.New("negative shift amount"))
			}
			r = uint64(value)
		default:
			return 0, 0, nil
		}
		switch operator {
		case operatorAdd:
			return l + r, vmScalarUnsigned, nil
		case operatorSub:
			return l - r, vmScalarUnsigned, nil
		case operatorMul:
			return l * r, vmScalarUnsigned, nil
		case operatorDiv:
			if r == 0 {
				return 0, leftKind, newGuestPanic(errIntegerDivide)
			}
			return l / r, vmScalarUnsigned, nil
		case operatorMod:
			if r == 0 {
				return 0, leftKind, newGuestPanic(errIntegerDivide)
			}
			return l % r, vmScalarUnsigned, nil
		case operatorBitAnd:
			return l & r, vmScalarUnsigned, nil
		case operatorBitOr:
			return l | r, vmScalarUnsigned, nil
		case operatorBitXor:
			return l ^ r, vmScalarUnsigned, nil
		case operatorBitClear:
			return l &^ r, vmScalarUnsigned, nil
		case operatorShiftLeft:
			return l << r, vmScalarUnsigned, nil
		case operatorShiftRight:
			return l >> r, vmScalarUnsigned, nil
		case operatorEqual, operatorNotEqual, operatorLess, operatorGreater, operatorLessEqual, operatorGreaterEqual:
			result := l == r
			switch operator {
			case operatorNotEqual:
				result = l != r
			case operatorLess:
				result = l < r
			case operatorGreater:
				result = l > r
			case operatorLessEqual:
				result = l <= r
			case operatorGreaterEqual:
				result = l >= r
			}
			var bits uint64
			if result {
				bits = 1
			}
			return bits, vmScalarBool, nil
		}
	}
	return 0, 0, nil
}

func (m *moduleInstance) numericOperandValue(value vmValue, primitive types.PrimitiveKind) vmValue {
	if primitive != types.PrimitiveInvalid {
		value.Type = runtimeTypeWithTable(types.Builtin(primitive), nil)
		return value
	}
	underlyingType := value.Type.Underlying()
	if underlyingType.ref().Kind == types.Named {
		underlyingType = m.resolvedRuntimeType(value.Type).Underlying()
	}
	if !underlyingType.Valid() || underlyingType.Equal(value.Type) {
		return value
	}
	if _, ok := underlyingType.NumericInfo(); !ok {
		return value
	}
	value.Type = underlyingType
	return value
}

func restoreNumericType(resultType vmType, value vmValue) vmValue {
	if resultType.Valid() && !resultType.Equal(value.Type) && !value.Type.Primitive(types.PrimitiveBool) {
		value.Type = resultType
	}
	return value
}

func evalFloatOrComplex(operator preparedOperator, left, right vmValue) (vmValue, error) {
	if isComplexValue(left) || isComplexValue(right) {
		l, err := numericAsComplex128(left)
		if err != nil {
			return vmValue{}, err
		}
		r, err := numericAsComplex128(right)
		if err != nil {
			return vmValue{}, err
		}
		target := coerceRuntimeType("Complex128")
		if isComplexValue(left) && left.Type.Valid() {
			target = left.Type
		} else if isComplexValue(right) && right.Type.Valid() {
			target = right.Type
		}
		switch operator {
		case operatorAdd:
			return normalizeComplexValue(target, l+r), nil
		case operatorSub:
			return normalizeComplexValue(target, l-r), nil
		case operatorMul:
			return normalizeComplexValue(target, l*r), nil
		case operatorDiv:
			return normalizeComplexValue(target, l/r), nil
		default:
			return vmValue{}, fmt.Errorf("operator %s requires non-complex operands", operator)
		}
	}
	if isFloatValue(left) || isFloatValue(right) {
		l, err := numericAsFloat64(left)
		if err != nil {
			return vmValue{}, err
		}
		r, err := numericAsFloat64(right)
		if err != nil {
			return vmValue{}, err
		}
		target := coerceRuntimeType("Float64")
		if isFloatValue(left) && left.Type.Valid() {
			target = left.Type
		} else if isFloatValue(right) && right.Type.Valid() {
			target = right.Type
		}
		switch operator {
		case operatorAdd:
			return normalizeFloatValue(target, l+r), nil
		case operatorSub:
			return normalizeFloatValue(target, l-r), nil
		case operatorMul:
			return normalizeFloatValue(target, l*r), nil
		case operatorDiv:
			return normalizeFloatValue(target, l/r), nil
		default:
			return vmValue{}, fmt.Errorf("operator %s requires integer operands", operator)
		}
	}
	if !isIntegerValue(left) {
		return vmValue{}, fmt.Errorf("invalid %s numeric value", left.Type)
	}
	return vmValue{}, fmt.Errorf("invalid %s numeric value", right.Type)
}
