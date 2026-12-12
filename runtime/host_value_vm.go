package runtime

import (
	"context"
	"fmt"
	"math"
	"strings"
)

func hostValueToVM(ctx context.Context, module *moduleInstance, expected string, value HostValue) (vmValue, error) {
	if err := ctx.Err(); err != nil {
		return vmValue{}, err
	}
	if expected == "" {
		expected = value.typ
	}
	if value.typ != expected && expected != "Any" {
		return vmValue{}, fmt.Errorf("host value type mismatch: got %s, want %s", value.typ, expected)
	}
	var out vmValue
	switch value.kind {
	case HostNilKind:
		out = newVMValue(expected, nil)
	case HostBoolKind:
		out = newVMValue(expected, value.boolValue)
	case HostIntKind:
		out = newVMValue(expected, value.intValue)
	case HostUintKind:
		out = newVMValue(expected, value.uintValue)
	case HostFloatKind:
		if expected == "Float32" {
			out = newVMValue(expected, math.Float32frombits(uint32(value.floatBits)))
		} else {
			out = newVMValue(expected, math.Float64frombits(value.floatBits))
		}
	case HostComplexKind:
		if expected == "Complex64" {
			out = newVMValue(expected, complex(math.Float32frombits(uint32(value.realBits)), math.Float32frombits(uint32(value.imagBits))))
		} else {
			out = newVMValue(expected, complex(math.Float64frombits(value.realBits), math.Float64frombits(value.imagBits)))
		}
	case HostStringKind:
		out = newVMValue(expected, value.text)
	case HostBytesKind:
		bytes := append([]byte(nil), value.bytes...)
		out = newByteSliceHeaderValue(expected, bytes, len(bytes), cap(bytes))
	case HostArrayKind, HostSliceKind:
		items := make([]vmValue, len(value.items))
		elementType := module.sequenceElementType(expected)
		for i := range value.items {
			if i&255 == 0 {
				if err := ctx.Err(); err != nil {
					return vmValue{}, err
				}
			}
			input := value.items[i]
			input.typ = elementType
			item, err := hostValueToVM(ctx, module, elementType, input)
			if err != nil {
				return vmValue{}, fmt.Errorf("host collection item %d: %w", i, err)
			}
			items[i] = item
		}
		if value.kind == HostSliceKind {
			out = newSliceValue(expected, items)
		} else {
			out = newVMValue(expected, items)
		}
	case HostMapKind:
		pairs := make([]vmValue, 0, len(value.entries)*2)
		keyType, valueType, _ := module.mapKeyValueTypes(expected)
		for i := range value.entries {
			if i&255 == 0 {
				if err := ctx.Err(); err != nil {
					return vmValue{}, err
				}
			}
			keyInput := value.entries[i].Key
			keyInput.typ = keyType
			key, err := hostValueToVM(ctx, module, keyType, keyInput)
			if err != nil {
				return vmValue{}, fmt.Errorf("host map key %d: %w", i, err)
			}
			valueInput := value.entries[i].Value
			valueInput.typ = valueType
			item, err := hostValueToVM(ctx, module, valueType, valueInput)
			if err != nil {
				return vmValue{}, fmt.Errorf("host map value %d: %w", i, err)
			}
			pairs = append(pairs, key, item)
		}
		var err error
		out, err = newMapValue(module, expected, pairs)
		if err != nil {
			return vmValue{}, err
		}
	case HostStructKind:
		names := make([]string, 0, len(value.fields))
		values := make([]vmValue, 0, len(value.fields))
		fieldTypes, _ := moduleStructFields(module, expected)
		typesByName := make(map[string]string, len(fieldTypes))
		for _, field := range fieldTypes {
			typesByName[field.Name] = field.Type
		}
		for index, field := range value.fields {
			if index&255 == 0 {
				if err := ctx.Err(); err != nil {
					return vmValue{}, err
				}
			}
			fieldType := typesByName[field.Name]
			if fieldType == "" {
				fieldType = field.Value.typ
			}
			input := field.Value
			input.typ = fieldType
			item, err := hostValueToVM(ctx, module, fieldType, input)
			if err != nil {
				return vmValue{}, fmt.Errorf("host struct field %s: %w", field.Name, err)
			}
			names = append(names, field.Name)
			values = append(values, item)
		}
		var err error
		out, err = newStructValue(module, expected, names, values)
		if err != nil {
			return vmValue{}, err
		}
	case HostAnyKind:
		inner, err := hostValueToVM(ctx, module, value.dynamic.typ, *value.dynamic)
		if err != nil {
			return vmValue{}, err
		}
		out = newVMValue("Any", inner)
	default:
		return vmValue{}, fmt.Errorf("unsupported host value kind %q", value.kind)
	}
	return module.coerceAssignableValue(out, expected)
}

func moduleStructFields(module *moduleInstance, typ string) ([]structFieldType, bool) {
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return nil, false
	}
	runtimeType := coerceRuntimeType(typ)
	if module != nil {
		runtimeType = module.resolvedRuntimeType(typ)
	}
	if fields, ok := runtimeStructFieldTypes(runtimeType); ok {
		return fields, true
	}
	if module == nil || module.executable == nil {
		return nil, false
	}
	owner := module
	name := typ
	if resolved, resolvedName, ok := module.qualifiedTypeModule(typ); ok {
		owner = resolved
		name = resolvedName
	}
	if owner == nil || owner.executable == nil {
		return nil, false
	}
	decl, ok := owner.executable.Types[name]
	if !ok {
		return nil, false
	}
	if typeFields := owner.executable.typeFields(decl); len(typeFields) != 0 {
		fields := make([]structFieldType, 0, len(typeFields))
		for _, field := range typeFields {
			name := strings.TrimSpace(field.Name)
			fieldType := strings.TrimSpace(owner.formatType(field.Type))
			if name == "" || name == "_" || fieldType == "" {
				continue
			}
			fields = append(fields, structFieldType{Name: name, Type: fieldType})
		}
		return fields, true
	}
	return runtimeStructFieldTypes(owner.resolvedRuntimeType(owner.formatType(decl.Underlying)))
}
