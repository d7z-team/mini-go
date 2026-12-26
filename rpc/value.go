package rpc

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errValueLimit = errors.New("rpc value limit exceeded")

type Value struct {
	Type     string
	Data     any
	Resource *ResourceRef
}

type MapEntry struct {
	Key   Value
	Value Value
}

type Field struct {
	ID    uint32
	Value Value
}

func cloneValues(values []Value) []Value {
	out := make([]Value, len(values))
	for i, value := range values {
		out[i] = cloneValue(value)
	}
	return out
}

func cloneValue(value Value) Value {
	out := value
	if value.Resource != nil {
		ref := *value.Resource
		out.Resource = &ref
	}
	switch data := value.Data.(type) {
	case []byte:
		out.Data = append([]byte{}, data...)
	case []Value:
		out.Data = cloneValues(data)
	case []MapEntry:
		entries := make([]MapEntry, len(data))
		for index, entry := range data {
			entries[index] = MapEntry{Key: cloneValue(entry.Key), Value: cloneValue(entry.Value)}
		}
		out.Data = entries
	case []Field:
		fields := make([]Field, len(data))
		for index, field := range data {
			fields[index] = Field{ID: field.ID, Value: cloneValue(field.Value)}
		}
		out.Data = fields
	case Value:
		out.Data = cloneValue(data)
	}
	return out
}

func validateValues(values []Value, limits Limits, typeSlots bool) error {
	bytes, elements := 0, 0
	var validate func(Value, int, string) error
	validate = func(value Value, depth int, expected string) error {
		if !validTypeName(value.Type) || expected != "" && value.Type != expected {
			return errors.New("invalid RPC value type")
		}
		if depth > limits.MaxValueDepth {
			return fmt.Errorf("%w: depth", errValueLimit)
		}
		if !typeSlots {
			bytes += len(value.Type)
		}
		elements++
		if bytes > limits.MaxMessageBytes || elements > limits.MaxValueElements {
			return fmt.Errorf("%w: size", errValueLimit)
		}
		if value.Resource != nil {
			if depth != 0 {
				return errors.New("rpc resource must be a top-level value")
			}
			if value.Data != nil || validateResourceRef(*value.Resource) != nil || value.Type != value.Resource.TypeHash {
				return errors.New("invalid rpc resource value")
			}
			return nil
		}
		var kind ValueKind
		var number int64
		switch data := value.Data.(type) {
		case nil:
			kind = ValueNil
		case bool:
			kind = ValueBool
		case int64:
			kind, number = ValueInt, data
		case uint64:
			kind = ValueUint
		case float64:
			kind = ValueFloat
		case complex128:
			kind = ValueComplex
		case string:
			kind = ValueString
			if !utf8.ValidString(data) {
				return errors.New("rpc string value is not valid UTF-8")
			}
			bytes += len(data)
		case []byte:
			kind = ValueBytes
			bytes += len(data)
		case []Value:
			kind = ValueSlice
		case []MapEntry:
			kind = ValueMap
		case []Field:
			kind = ValueStruct
		case Value:
			kind = ValueOptional
		default:
			return fmt.Errorf("unsupported rpc value %T", value.Data)
		}
		key, elem, ok := checkValueKind(value.Type, kind, number)
		if !ok {
			return fmt.Errorf("rpc value %s has data %T", value.Type, value.Data)
		}
		remaining := limits.MaxValueElements - elements
		switch data := value.Data.(type) {
		case []Value:
			if len(data) > remaining {
				return errValueLimit
			}
			for _, item := range data {
				if err := validate(item, depth+1, elem); err != nil {
					return err
				}
			}
		case []MapEntry:
			if len(data) > remaining/2 {
				return errValueLimit
			}
			for _, entry := range data {
				if err := validate(entry.Key, depth+1, key); err != nil {
					return err
				}
				if err := validate(entry.Value, depth+1, elem); err != nil {
					return err
				}
			}
		case []Field:
			if len(data) > remaining {
				return errValueLimit
			}
			seen := make(map[uint32]struct{}, len(data))
			for _, field := range data {
				if field.ID == 0 {
					return errors.New("rpc struct field has no ID")
				}
				if _, duplicate := seen[field.ID]; duplicate {
					return errors.New("duplicate rpc struct field")
				}
				seen[field.ID] = struct{}{}
				if err := validate(field.Value, depth+1, ""); err != nil {
					return err
				}
			}
		case Value:
			return validate(data, depth+1, elem)
		}
		if bytes > limits.MaxMessageBytes || elements > limits.MaxValueElements {
			return fmt.Errorf("%w: size", errValueLimit)
		}
		return nil
	}
	for _, value := range values {
		if err := validate(value, 0, ""); err != nil {
			return err
		}
	}
	return nil
}

func validTypeName(typ string) bool {
	return typ != "" && utf8.ValidString(typ) && !strings.ContainsFunc(typ, unicode.IsSpace)
}

// checkValueKind checks a wire kind and returns the expected types of its children.
// A named value can represent a message or a signed 32-bit enum.
func checkValueKind(typ string, kind ValueKind, number int64) (key, elem string, ok bool) {
	if kind == ValueNil {
		return "", "", typ != "string" && typ != "bytestring"
	}
	switch typ {
	case "bool":
		ok = kind == ValueBool
	case "string":
		ok = kind == ValueString
	case "bytestring", "[]uint8":
		ok = kind == ValueBytes
	case "uint8", "uint16", "uint32", "uint64":
		ok = kind == ValueUint
	case "int8", "int16", "int32", "int64":
		ok = kind == ValueInt
	case "float32", "float64":
		ok = kind == ValueFloat
	case "complex64", "complex128":
		ok = kind == ValueComplex
	default:
		switch {
		case strings.HasPrefix(typ, "optional["):
			if kind == ValueOptional && len(typ) > len("optional[]") && strings.HasSuffix(typ, "]") {
				elem, ok = typ[len("optional["):len(typ)-1], true
			}
		case strings.HasPrefix(typ, "[]"):
			elem, ok = typ[2:], kind == ValueSlice && len(typ) > 2
		case strings.HasPrefix(typ, "map["):
			if kind == ValueMap {
				return rpcMapTypes(typ)
			}
		default:
			ok = kind == ValueStruct || kind == ValueInt && strings.Contains(typ, ".") && number >= -1<<31 && number <= 1<<31-1
		}
	}
	return key, elem, ok
}

func rpcMapTypes(typ string) (string, string, bool) {
	depth := 1
	for index := len("map["); index < len(typ); index++ {
		switch typ[index] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				key, value := typ[len("map["):index], typ[index+1:]
				return key, value, key != "" && value != ""
			}
		}
	}
	return "", "", false
}
