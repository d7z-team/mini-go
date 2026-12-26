package lower

import (
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) validateMapCompositeEntries(expr ast.Expression, keyType string, scope *funcScope) bool {
	seen := map[string]struct{}{}
	for _, entry := range expr.Items {
		if entry.Key == nil {
			l.add("hirgen.composite.map.key.missing", "map composite entry requires a key", expr.Span)
			return false
		}
		key := "nil"
		if !l.semantic.IsNil(*entry.Key) {
			raw, typ, ok := l.constValue(*entry.Key, scope)
			if !ok || typ == "" {
				continue
			}
			if keyType != "" && keyType != "Any" {
				if converted, target, ok := l.convertConstValue(raw, typ, keyType); ok {
					raw, typ = converted, target
				}
			}
			key = l.typeIdentity(typ) + ":" + string(raw.JSON())
		}
		if _, duplicate := seen[key]; duplicate {
			l.add("hirgen.composite.map.duplicate", "map composite literal contains duplicate constant key", entry.Key.Span)
			return false
		}
		seen[key] = struct{}{}
	}
	return true
}

func (l *lowerer) lowerComposite(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	typ := l.resolveSourceTypePtr(expr.Type, scope)
	composite, ok := l.semanticCompositeFact(expr)
	if !ok {
		l.add("hirgen.composite.type", "missing composite literal type", expr.Span)
		return ir.Expression{}, false
	}
	if composite.Type.Valid() && composite.TypeExact {
		typ = l.formatSemanticType(composite.Type)
	}
	switch composite.Shape {
	case types.Array, types.Slice:
		return l.lowerArrayCompositeItems(expr, scope, typ)
	case types.Map:
		keyType := l.formatSemanticType(composite.Key)
		valueType := l.formatSemanticType(composite.Element)
		if !l.validateMapKeyComparable(keyType, expr.Span) {
			return ir.Expression{}, false
		}
		if !l.validateMapCompositeEntries(expr, keyType, scope) {
			return ir.Expression{}, false
		}
		entries := make([]ir.MapEntry, 0, len(expr.Items))
		for _, entry := range expr.Items {
			key, ok := l.lowerCompositeValueInType(*entry.Key, keyType, scope)
			if !ok {
				return ir.Expression{}, false
			}
			value, ok := l.lowerCompositeValueInType(entry.Value, valueType, scope)
			if !ok {
				return ir.Expression{}, false
			}
			entries = append(entries, ir.MapEntry{Key: key, Value: value})
		}
		return ir.Expression{Kind: ir.ExprMap, Type: l.hirType(typ), Entries: entries}, true
	case types.Struct:
		literalFields := composite.Fields
		unkeyed := len(expr.Items) != 0 && expr.Items[0].Key == nil
		for _, item := range expr.Items {
			if (item.Key == nil) != unkeyed {
				l.add("hirgen.composite.struct.mixed", "struct composite literal cannot mix keyed and unkeyed elements", expr.Span)
				return ir.Expression{}, false
			}
		}
		if unkeyed {
			if len(literalFields) != len(expr.Items) {
				l.add("hirgen.composite.struct.field_count", "struct composite element count must match field count", expr.Span)
				return ir.Expression{}, false
			}
			// Local literals evaluate even blank fields. Bind in source order
			// before dropping their values. Package initialization skips them.
			bind := scope != nil && scope.function != nil && scope.function.ID != moduleInitFunctionID &&
				slices.ContainsFunc(literalFields, func(f types.Field) bool { return f.Name == "_" })
			var lets []addressLet
			values := make([]ir.FieldValue, 0, len(expr.Items))
			for i, item := range expr.Items {
				element := item.Value
				field := literalFields[i]
				if field.Name == "" {
					l.add("hirgen.composite.struct.field", "struct composite element requires a named field", element.Span)
					return ir.Expression{}, false
				}
				if composite.External && !isExported(field.Name) {
					l.add("hirgen.composite.struct.unexported", "cannot specify unexported field from another module", element.Span)
					return ir.Expression{}, false
				}
				fieldType := l.formatSemanticType(field.Type)
				value, ok := l.lowerCompositeValueInType(element, fieldType, scope)
				if !ok {
					return ir.Expression{}, false
				}
				if hirResultCount(value) != 1 {
					l.add("hirgen.composite.struct.value", "struct composite element must produce exactly one value", element.Span)
					return ir.Expression{}, false
				}
				if bind {
					local := l.newSyntheticLocal(scope, "composite", fieldType)
					lets = append(lets, addressLet{local: local, value: value})
					value = ir.Expression{Kind: ir.ExprLocal, Local: local}
				}
				if field.Name == "_" {
					continue
				}
				values = append(values, ir.FieldValue{Name: field.Name, Value: value})
			}
			return wrapAddressLets(ir.Expression{Kind: ir.ExprStruct, Type: l.hirType(typ), Fields: values}, lets), true
		}
		entries := expr.Items
		if len(entries) == 0 {
			fields := make([]ir.FieldValue, 0, len(literalFields))
			for _, field := range literalFields {
				if field.Name != "_" && field.Name != "" {
					fields = append(fields, ir.FieldValue{Name: field.Name, Value: ir.Expression{Kind: ir.ExprZero, Type: l.hirType(l.formatSemanticType(field.Type))}})
				}
			}
			return ir.Expression{Kind: ir.ExprStruct, Type: l.hirType(typ), Fields: fields}, true
		}
		for _, selection := range composite.Initializers {
			if len(selection.Index) > 1 {
				return l.lowerPromotedComposite(expr, composite, typ, scope)
			}
		}
		fields := make([]ir.FieldValue, 0, len(entries))
		seen := map[string]struct{}{}
		for i, entry := range entries {
			if entry.Key == nil || entry.Key.Kind != ast.ExprIdent || strings.TrimSpace(entry.Key.Name) == "" {
				l.add("hirgen.composite.struct.field", "struct composite entry requires an identifier field key", expr.Span)
				return ir.Expression{}, false
			}
			fieldName := strings.TrimSpace(entry.Key.Name)
			if fieldName == "_" {
				l.add("hirgen.composite.struct.unknown", "blank field cannot be specified in a keyed struct literal", entry.Key.Span)
				return ir.Expression{}, false
			}
			if _, duplicate := seen[fieldName]; duplicate {
				l.add("hirgen.composite.struct.duplicate", "duplicate struct composite field", entry.Key.Span)
				return ir.Expression{}, false
			}
			seen[fieldName] = struct{}{}
			selection := composite.Initializers[i]
			if len(selection.Index) != 1 {
				l.add("hirgen.composite.struct.unknown", "struct composite field is not declared in literal type", entry.Key.Span)
				return ir.Expression{}, false
			}
			value, ok := l.lowerCompositeValueInType(entry.Value, l.formatSemanticType(selection.Type), scope)
			if !ok {
				return ir.Expression{}, false
			}
			fields = append(fields, ir.FieldValue{Name: fieldName, Value: value})
		}
		return ir.Expression{Kind: ir.ExprStruct, Type: l.hirType(typ), Fields: fields}, true
	default:
		l.add("hirgen.composite.type", "unsupported composite literal type", expr.Span)
		return ir.Expression{}, false
	}
}

// lowerPromotedComposite binds source expressions before assembling embedded
// values, so grouping fields never changes evaluation order.
func (l *lowerer) lowerPromotedComposite(expr ast.Expression, composite check.CompositeInfo, typ string, scope *funcScope) (ir.Expression, bool) {
	var lets []addressLet
	values := make([]ir.Expression, len(expr.Items))
	seen := make(map[string]bool)
	for i, item := range expr.Items {
		selection := composite.Initializers[i]
		if item.Key == nil || item.Key.Kind != ast.ExprIdent || len(selection.Index) == 0 || item.Key.Name == "_" {
			l.add("hirgen.composite.struct.unknown", "struct composite field is not uniquely declared in literal type", expr.Span)
			return ir.Expression{}, false
		}
		if seen[item.Key.Name] {
			l.add("hirgen.composite.struct.duplicate", "duplicate struct composite field", item.Key.Span)
			return ir.Expression{}, false
		}
		seen[item.Key.Name] = true
		fieldType := l.formatSemanticType(selection.Type)
		value, ok := l.lowerCompositeValueInType(item.Value, fieldType, scope)
		if !ok {
			return ir.Expression{}, false
		}
		local := l.newSyntheticLocal(scope, "composite", fieldType)
		lets = append(lets, addressLet{local: local, value: value})
		values[i] = ir.Expression{Kind: ir.ExprLocal, Local: local}
	}
	var assemble func(types.TypeRef, []int) ir.Expression
	assemble = func(ref types.TypeRef, prefix []int) ir.Expression {
		result := ir.Expression{Kind: ir.ExprStruct, Type: l.hirType(l.formatSemanticType(ref))}
		fields, _ := l.semantic.Relations.View(ref).StructFields()
		for index, field := range fields {
			path := append(append([]int(nil), prefix...), index)
			value := ir.Expression{Kind: ir.ExprZero, Type: l.hirType(l.formatSemanticType(field.Type))}
			for i, selection := range composite.Initializers {
				if len(selection.Index) < len(path) {
					continue
				}
				matches := true
				for j, component := range path {
					matches = matches && selection.Index[j] == component
				}
				if !matches {
					continue
				}
				if len(selection.Index) == len(path) {
					value = values[i]
				} else {
					value = assemble(field.Type, path)
				}
				break
			}
			result.Fields = append(result.Fields, ir.FieldValue{Name: field.Name, Value: value})
		}
		return result
	}
	result := assemble(composite.Type, nil)
	result.Type = l.hirType(typ)
	return wrapAddressLets(result, lets), true
}

type arrayAssignment struct {
	index int64
	value ast.Expression
}

func (l *lowerer) lowerArrayCompositeItems(expr ast.Expression, scope *funcScope, typ string) (ir.Expression, bool) {
	assignments := make([]arrayAssignment, 0, len(expr.Items))
	seen := map[int64]struct{}{}
	nextIndex := int64(0)
	maxIndex := int64(-1)
	for _, item := range expr.Items {
		index := nextIndex
		if item.Key != nil {
			key, ok := l.arrayCompositeKeyIndex(*item.Key, scope)
			if !ok {
				l.add("hirgen.composite.array.key", "array composite key must be a non-negative integer constant", item.Key.Span)
				return ir.Expression{}, false
			}
			index = key
		}
		if _, exists := seen[index]; exists {
			l.add("hirgen.composite.array.duplicate", "duplicate array composite index", item.Value.Span)
			return ir.Expression{}, false
		}
		seen[index] = struct{}{}
		assignments = append(assignments, arrayAssignment{index: index, value: item.Value})
		if index > maxIndex {
			maxIndex = index
		}
		nextIndex = index + 1
	}
	return l.lowerArrayAssignments(expr, scope, typ, assignments, maxIndex)
}

func (l *lowerer) lowerArrayAssignments(expr ast.Expression, scope *funcScope, typ string, assignments []arrayAssignment, maxIndex int64) (ir.Expression, bool) {
	length := maxIndex + 1
	elemType := ""
	if expr.Type != nil && expr.Type.Kind == ast.TypeArray && expr.Type.LenInfer {
		if expr.Type.Elem != nil {
			elemType = l.resolveSourceTypeInScope(*expr.Type.Elem, scope)
		}
		if elemType == "" {
			elemType = "Any"
		}
		if length < 0 {
			length = 0
		}
	} else {
		if declared, present, ok := l.arrayCompositeLength(expr, typ, scope); !ok {
			l.add("hirgen.composite.array.length", "array composite length must be a non-negative integer literal", expr.Span)
			return ir.Expression{}, false
		} else if present {
			if maxIndex >= declared {
				l.add("hirgen.composite.array.index", "array composite index exceeds declared length", expr.Span)
				return ir.Expression{}, false
			}
			length = declared
		}
	}
	maxInt := int64(int(^uint(0) >> 1))
	if length > maxInt {
		l.add("hirgen.composite.array.length", "array composite length is too large", expr.Span)
		return ir.Expression{}, false
	}
	if expr.Type != nil && expr.Type.Kind == ast.TypeArray && expr.Type.LenInfer {
		typ = arrayTypeString(length, elemType)
	} else {
		if composite, ok := l.semanticCompositeFact(expr); ok {
			elemType = l.formatSemanticType(composite.Element)
		}
		if elemType == "" {
			elemType = l.indexElementType(typ)
		}
	}
	if elemType == "" {
		elemType = "Any"
	}
	elements := make([]ir.Expression, int(length))
	for i := range elements {
		elements[i] = ir.Expression{Kind: ir.ExprZero, Type: l.hirType(elemType)}
	}
	for _, assignment := range assignments {
		value, ok := l.lowerCompositeValueInType(assignment.value, elemType, scope)
		if !ok {
			return ir.Expression{}, false
		}
		elements[int(assignment.index)] = value
	}
	return ir.Expression{Kind: ir.ExprSequence, Type: l.hirType(typ), Elements: elements}, true
}

func (l *lowerer) arrayCompositeKeyIndex(expr ast.Expression, scope *funcScope) (int64, bool) {
	raw, typ, ok := l.constValue(expr, scope)
	if !ok {
		return 0, false
	}
	converted, convertedType, ok := l.convertConstValue(raw, typ, "Int")
	if !ok {
		return 0, false
	}
	index, ok := l.constInt64(converted, convertedType)
	if !ok || index < 0 {
		return 0, false
	}
	return index, true
}

func (l *lowerer) arrayCompositeLength(expr ast.Expression, typ string, scope *funcScope) (int64, bool, bool) {
	declared, present, ok := l.arrayCompositeDeclaredLength(expr.Type, scope)
	if !ok || present {
		return declared, present, ok
	}
	lengthValue, _, ok := l.arrayTypeInfo(typ)
	if !ok {
		return 0, false, true
	}
	if lengthValue < 0 {
		return 0, true, false
	}
	return lengthValue, true, true
}

func (l *lowerer) arrayCompositeDeclaredLength(typ *ast.TypeExpr, scope *funcScope) (int64, bool, bool) {
	if typ == nil || typ.Kind != ast.TypeArray {
		return 0, false, true
	}
	if typ.Len == nil {
		return 0, false, true
	}
	length, ok := l.arrayLengthConst(typ.Len, scope)
	if !ok {
		return 0, true, false
	}
	return length, true, true
}

func (l *lowerer) lowerOperand(expr ast.Expression, scope *funcScope) (ir.Expression, bool) {
	if expr.Operand == nil {
		l.add("hirgen.operand.missing", "missing operand", expr.Span)
		return ir.Expression{}, false
	}
	return l.lowerExpression(*expr.Operand, scope)
}

func (l *lowerer) lowerExpressions(expressions []ast.Expression, scope *funcScope) ([]ir.Expression, bool) {
	out := make([]ir.Expression, 0, len(expressions))
	for _, expr := range expressions {
		lowered, ok := l.lowerExpression(expr, scope)
		if !ok {
			return nil, false
		}
		out = append(out, lowered)
	}
	return out, true
}

func (l *lowerer) lowerExpressionsInType(expressions []ast.Expression, targetType string, scope *funcScope) ([]ir.Expression, bool) {
	out := make([]ir.Expression, 0, len(expressions))
	for _, expr := range expressions {
		lowered, ok := l.lowerExpressionInType(expr, targetType, scope)
		if !ok {
			return nil, false
		}
		out = append(out, lowered)
	}
	return out, true
}
