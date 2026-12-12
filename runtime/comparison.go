package runtime

import (
	"cmp"
	"fmt"
)

func evalLogic(operator preparedOperator, left, right vmValue) (vmValue, error) {
	l, err := truthy(left)
	if err != nil {
		return vmValue{}, err
	}
	r, err := truthy(right)
	if err != nil {
		return vmValue{}, err
	}
	switch operator {
	case operatorAnd:
		return newBoolValue(l && r), nil
	case operatorOr:
		return newBoolValue(l || r), nil
	default:
		return vmValue{}, fmt.Errorf("unsupported logic operator %q", operator)
	}
}

func compareOrdered[T cmp.Ordered](operator preparedOperator, left, right T) bool {
	switch operator {
	case operatorEqual:
		return left == right
	case operatorNotEqual:
		return left != right
	case operatorLess:
		return left < right
	case operatorGreater:
		return left > right
	case operatorLessEqual:
		return left <= right
	case operatorGreaterEqual:
		return left >= right
	default:
		return false
	}
}

func isStringValue(value vmValue) bool {
	_, ok := value.payload().(string)
	return ok
}

func asInt64(value vmValue) (int64, error) {
	if !isIntegerValue(value) {
		return 0, fmt.Errorf("expected integer value, got %s data=%#v", value.Type, value.payload())
	}
	return numericAsInt64(value)
}

func equalNumericValues(left, right vmValue) (bool, error) {
	if isComplexValue(left) || isComplexValue(right) {
		l, err := numericAsComplex128(left)
		if err != nil {
			return false, err
		}
		r, err := numericAsComplex128(right)
		if err != nil {
			return false, err
		}
		return l == r, nil
	}
	return compareNumericValues(operatorEqual, left, right)
}

func compareNumericValues(operator preparedOperator, left, right vmValue) (bool, error) {
	if isIntegerValue(left) && isIntegerValue(right) {
		if left.scalarKind == right.scalarKind {
			if left.scalarKind == vmScalarSigned {
				return compareOrdered(operator, int64(left.scalar), int64(right.scalar)), nil
			}
		} else {
			// A negative signed value always sorts below an unsigned value.
			if left.scalarKind == vmScalarSigned && int64(left.scalar) < 0 {
				return compareOrdered(operator, -1, 0), nil
			}
			if right.scalarKind == vmScalarSigned && int64(right.scalar) < 0 {
				return compareOrdered(operator, 0, -1), nil
			}
		}
		return compareOrdered(operator, left.scalar, right.scalar), nil
	}
	if !isFloatValue(left) && !isFloatValue(right) {
		return false, fmt.Errorf("invalid integer operands %s and %s", left.Type, right.Type)
	}
	l, err := numericAsFloat64(left)
	if err != nil {
		return false, err
	}
	r, err := numericAsFloat64(right)
	if err != nil {
		return false, err
	}
	return compareOrdered(operator, l, r), nil
}
