package runtime

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/types"
)

// conversionMetadata is prepared with a convert instruction's target type.
// Primitive conversions only need this small amount of type information; in
// particular, they must not enter the structural underlying-type resolver.
type conversionMetadata struct {
	numeric     types.NumericInfo
	numericOK   bool
	primitive   types.PrimitiveKind
	primitiveOK bool
}

func conversionMetadataFor(target vmType) conversionMetadata {
	metadata := conversionMetadata{}
	metadata.numeric, metadata.numericOK = target.NumericInfo()
	if target.table() != nil && target.ref().Kind == types.Named {
		underlying := target.table().Underlying(target.ref())
		if underlying.Kind == types.Primitive {
			metadata.primitive = underlying.Primitive
			metadata.primitiveOK = true
		}
	} else if target.ref().Kind == types.Primitive {
		metadata.primitive = target.ref().Primitive
		metadata.primitiveOK = true
	}
	return metadata
}

func (metadata conversionMetadata) scalarTarget() bool {
	return metadata.numericOK || (metadata.primitiveOK &&
		(metadata.primitive == types.PrimitiveBool || metadata.primitive == types.PrimitiveString))
}

// convertPrimitiveValue handles conversions whose source and target are
// scalar values. It deliberately runs before same-underlying composite
// matching, which otherwise resolves and parses structural type text for
// every scalar conversion. handled is false when the generic conversion path
// still needs to inspect the value shape.
func convertPrimitiveValue(value vmValue, target vmType, metadata conversionMetadata) (out vmValue, handled bool, err error) {
	if !metadata.scalarTarget() {
		return vmValue{}, false, nil
	}
	if metadata.numericOK {
		if !isNumericValue(value) || isComplexValue(value) != (metadata.numeric.Kind == types.NumericComplex) {
			return vmValue{}, true, fmt.Errorf("cannot convert %s to %s", value.Type, target)
		}
		switch metadata.numeric.Kind {
		case types.NumericUnsigned:
			n, conversionErr := numericAsUint64(value)
			if conversionErr != nil {
				return vmValue{}, true, conversionErr
			}
			return normalizeUnsignedValue(target, n), true, nil
		case types.NumericSigned:
			n, conversionErr := numericAsInt64(value)
			if conversionErr != nil {
				return vmValue{}, true, conversionErr
			}
			return normalizeSignedValue(target, n), true, nil
		case types.NumericFloat:
			n, conversionErr := numericAsFloat64(value)
			if conversionErr != nil {
				return vmValue{}, true, conversionErr
			}
			return normalizeFloatValue(target, n), true, nil
		case types.NumericComplex:
			n, conversionErr := numericAsComplex128(value)
			if conversionErr != nil {
				return vmValue{}, true, conversionErr
			}
			return normalizeComplexValue(target, n), true, nil
		}
	}
	if !metadata.primitiveOK {
		return vmValue{}, false, nil
	}
	switch metadata.primitive {
	case types.PrimitiveBool:
		if !value.Type.Primitive(types.PrimitiveBool) {
			return vmValue{}, true, fmt.Errorf("cannot convert %s to %s", value.Type, target)
		}
		boolean, ok := value.boolValue()
		if !ok {
			return vmValue{}, true, fmt.Errorf("cannot convert %s to %s", value.Type, target)
		}
		return newVMValue(target, boolean), true, nil
	case types.PrimitiveString:
		if value.Type.Primitive(types.PrimitiveString) {
			text, ok := value.payload().(string)
			if !ok {
				return vmValue{}, true, fmt.Errorf("cannot convert %s to %s", value.Type, target)
			}
			return newVMValue(target, text), true, nil
		}
		if !isIntegerValue(value) {
			_, numeric := value.Type.NumericInfo()
			if value.Type.Primitive(types.PrimitiveBool) || numeric || isComplexValue(value) {
				return vmValue{}, true, fmt.Errorf("cannot convert %s to %s", value.Type, target)
			}
			return vmValue{}, false, nil
		}
		n, conversionErr := numericAsInt64(value)
		if conversionErr != nil {
			return vmValue{}, true, conversionErr
		}
		if n < 0 || n > utf8.MaxRune {
			n = utf8.RuneError
		}
		return newVMValue(target, string(rune(n))), true, nil
	default:
		return vmValue{}, false, nil
	}
}

func (m *moduleInstance) convertValue(value vmValue, target any) (vmValue, error) {
	return m.convertValueWithVariadic(value, target, false)
}

func (m *moduleInstance) convertValueWithVariadic(value vmValue, target any, targetVariadic bool) (vmValue, error) {
	targetType := m.resolvedRuntimeType(target)
	targetText := targetType.String()
	if targetText == "" {
		return vmValue{}, errors.New("missing target type")
	}
	if targetType.ref().Kind == types.Any {
		if value.Type.ref().Kind == types.Any {
			return value, nil
		}
		return newVMValue(targetType, value), nil
	}
	if _, interfaceTarget := targetType.InterfaceInfo(); interfaceTarget {
		out, ok := m.assertInterfaceValue(value, targetType)
		if !ok {
			return vmValue{}, fmt.Errorf("cannot convert %s to %s: missing interface methods", value.Type, targetText)
		}
		out.Type = targetType
		return out, nil
	}
	if value.Type.ref().Kind == types.Any {
		return vmValue{}, fmt.Errorf("cannot convert Any to %s; use a type assertion", targetText)
	} else if m.isInterfaceType(value.Type) {
		return vmValue{}, fmt.Errorf("cannot convert %s to %s; use a type assertion", value.Type, targetText)
	}
	if value.Type.Equal(targetType) {
		return value, nil
	}
	if out, handled, err := convertPrimitiveValue(value, targetType, conversionMetadataFor(targetType)); handled || err != nil {
		return out, err
	}
	if m.sameRuntimeType(value.Type, targetType) {
		value.Type = targetType
		return value, nil
	}
	if sourceElem, sourcePointer := value.Type.PointerElem(); sourcePointer && value.Type.ref().Kind != types.Named && targetType.ref().Kind != types.Named {
		if targetElem, targetPointer := targetType.PointerElem(); targetPointer &&
			m.conversionUnderlyingIdentical(sourceElem, targetElem) {
			pointer, ok := value.payload().(*vmPointer)
			if !ok && value.payload() != nil {
				return vmValue{}, fmt.Errorf("invalid pointer payload for %s", value.Type)
			}
			if pointer == nil {
				return newVMValue(targetType, (*vmPointer)(nil)), nil
			}
			// A typed view always points directly at the original storage.
			if pointer.original != nil {
				pointer = pointer.original
			}
			if m.sameRuntimeType(pointer.Type, targetElem) {
				return newVMValue(targetType, pointer), nil
			}
			return newVMValue(targetType, &vmPointer{Type: targetElem, Identity: pointer.Identity, original: pointer}), nil
		}
	}
	if sourceWaitable, sourceOK := value.Type.WaitableInfo(); sourceOK {
		if targetWaitable, targetOK := targetType.WaitableInfo(); targetOK {
			if !m.sameRuntimeType(sourceWaitable.Elem, targetWaitable.Elem) {
				return vmValue{}, fmt.Errorf("cannot convert %s to %s: channel element types differ", value.Type, targetText)
			}
			if sourceWaitable.Direction != targetWaitable.Direction && (sourceWaitable.Direction != types.ChannelBoth || value.Type.ref().Kind == types.Named && targetType.ref().Kind == types.Named) {
				return vmValue{}, fmt.Errorf("cannot convert %s to %s: channel directions are incompatible", value.Type, targetText)
			}
			value.Type = targetType
			return value, nil
		}
	}
	if out, ok := m.convertSameUnderlyingComposite(value, targetType); ok {
		return out, nil
	}
	if _, ok := value.payload().(functionRef); ok && m.isFunctionType(targetText) {
		if !m.functionValueAssignable(value, targetText, &targetVariadic) {
			return vmValue{}, fmt.Errorf("cannot convert %s to %s: function signatures differ", value.Type, targetText)
		}
		value.Type = targetType
		return value, nil
	}
	if value.Type.Primitive(types.PrimitiveString) {
		if elem := m.textSliceElement(targetType); elem.Valid() {
			return stringToSlice(value, targetType, elem)
		}
	} else if targetType.Primitive(types.PrimitiveString) {
		if elem := m.textSliceElement(value.Type); elem.Valid() {
			return sliceToString(value, targetType, elem)
		}
	} else if elem, ok := m.resolvedRuntimeType(value.Type).SliceElem(); ok {
		return m.convertSliceToArray(value, elem, targetType)
	}
	return vmValue{}, fmt.Errorf("unsupported conversion from %s to %s", value.Type, targetText)
}

func (m *moduleInstance) convertSliceToArray(value vmValue, sourceElem, target vmType) (vmValue, error) {
	arrayType := target
	pointee, pointer := target.PointerElem()
	if pointer {
		arrayType = m.resolvedRuntimeType(pointee)
	}
	length, elem, ok := arrayType.ArrayInfo()
	if !ok || length > uint64(1<<strconv.IntSize-1) {
		return vmValue{}, fmt.Errorf("unsupported conversion from %s to %s", value.Type, target)
	}
	elem = m.resolvedRuntimeType(elem)
	if !m.sameRuntimeType(sourceElem, elem) {
		return vmValue{}, fmt.Errorf("cannot convert %s to %s: element types differ", value.Type, target)
	}
	data := value.payload()
	slice, ok := data.(*vmSlice)
	if !ok && data != nil {
		return vmValue{}, fmt.Errorf("cannot convert %s to %s: invalid slice backing", value.Type, target)
	}
	size := 0
	if slice != nil {
		size = slice.Len
	}
	n := int(length)
	if size < n {
		return vmValue{}, newGuestPanic(fmt.Errorf("cannot convert slice with length %d to array or pointer to array with length %d", size, n))
	}
	if slice == nil {
		if pointer {
			return newVMValue(target, (*vmPointer)(nil)), nil
		}
		return newVMValue(target, []vmValue{}), nil
	}
	capacity := 0
	switch {
	case slice.managedHeap != nil && slice.managedRef.valid():
		capacity = slice.Cap
	case slice.inlineRaw != nil && slice.inlineElem.Stride != 0:
		capacity = len(slice.inlineRaw)/int(slice.inlineElem.Stride) - slice.Start
	case slice.vmSliceStorage != nil:
		capacity = slice.capacity - slice.Start
	}
	if slice.Start < 0 || n > capacity {
		return vmValue{}, fmt.Errorf("cannot convert %s to %s: invalid slice backing", value.Type, target)
	}
	if pointer {
		view := newTargetPointer(&vmPointer{
			Type: arrayType, Identity: "slice-array:" + slice.elementIdentity(0),
			target: pointerArray, module: m, array: slice, arrayLen: n,
		})
		view.Type = target
		return view, nil
	}
	// Snapshot just the prefix before cloning nested value types for the array.
	prefix := *slice
	prefix.Len = n
	out := prefix.values()
	for i, item := range out {
		normalized, err := m.coerceAssignableRuntimeValue(item, elem, false)
		if err != nil {
			return vmValue{}, fmt.Errorf("array element %d: %w", i, err)
		}
		out[i] = m.cloneValueForStore(normalized)
	}
	return newVMValue(target, out), nil
}

func (m *moduleInstance) convertSameUnderlyingComposite(value vmValue, target vmType) (vmValue, bool) {
	if !isCompositeConversionShape(value.Type.ShapeKind()) || !isCompositeConversionShape(target.ShapeKind()) {
		return vmValue{}, false
	}
	if !m.conversionUnderlyingIdentical(value.Type, target) {
		return vmValue{}, false
	}
	out := m.cloneValueForStore(value)
	out.Type = target
	return out, true
}

func isCompositeConversionShape(shape types.Kind) bool {
	switch shape {
	case types.Slice, types.Array, types.Map, types.Waitable, types.Struct, types.Pointer, types.Function:
		return true
	default:
		return false
	}
}

func (m *moduleInstance) conversionUnderlyingIdentical(source, target any) bool {
	left := m.underlyingRuntimeType(source)
	right := m.underlyingRuntimeType(target)
	if left == "" || right == "" {
		return false
	}
	if left == right {
		return true
	}
	table := types.NewTable()
	parser := types.NewParser("", table)
	leftRef, leftErr := parser.Parse(left)
	rightRef, rightErr := parser.Parse(right)
	return leftErr == nil && rightErr == nil && types.NewRelations(table).UnderlyingIdenticalIgnoringTags(leftRef, rightRef).OK
}

func (m *moduleInstance) underlyingType(typ string) (string, bool) {
	if m == nil || m.executable == nil {
		return "", false
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return "", false
	}
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	if cached, ok := m.underlyingTypeCache.load(typ); ok && cached.revision == revision {
		return cached.text, cached.found
	}
	original := typ
	seen := map[string]struct{}{}
	for i := 0; i < 32; i++ {
		if _, ok := seen[typ]; ok {
			break
		}
		seen[typ] = struct{}{}
		if module, name, ok := m.qualifiedTypeModule(typ); ok {
			decl, ok := module.executable.Types[name]
			if !ok {
				break
			}
			next := strings.TrimSpace(module.qualifyLocalType(module.formatType(decl.Underlying)))
			if next == "" || next == typ {
				break
			}
			typ = next
			continue
		}
		decl, ok := m.executable.Types[typ]
		if !ok {
			break
		}
		next := strings.TrimSpace(m.formatType(decl.Underlying))
		if next == "" || next == typ {
			break
		}
		typ = next
	}

	found := typ != original
	m.underlyingTypeCache.store(original, typeTextResolution{text: typ, revision: revision, found: found})
	return typ, found
}
