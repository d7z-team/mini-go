package rpc

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
)

// EncodeValues serializes validated RPC values using the transport-neutral
// canonical wire shape. It is used by generated MRPC bindings and the FFI
// extension; Endpoint framing remains a separate concern.
func EncodeValues(values []Value, limits Limits) ([]byte, error) {
	return encodeValues(values, limits, nil)
}

func encodeValues(values []Value, limits Limits, types map[string]uint64) ([]byte, error) {
	limits = normalizeLimits(limits)
	if err := validateValuesForSchema(values, limits, types != nil); err != nil {
		return nil, err
	}
	var encoder wireEncoder
	encoder.types = types
	encoder.Uint(uint64(len(values)))
	for _, value := range values {
		if err := encodeBinaryValue(&encoder, value); err != nil {
			return nil, err
		}
	}
	encoded := encoder.data
	if len(encoded) > limits.MaxMessageBytes {
		return nil, fmt.Errorf("%w: encoded bytes", errValueLimit)
	}
	return encoded, nil
}

// DecodeValues decodes one complete canonical value payload.
func DecodeValues(payload []byte, limits Limits) ([]Value, error) {
	return decodeValues(payload, limits, nil)
}

func decodeValues(payload []byte, limits Limits, types []string) ([]Value, error) {
	limits = normalizeLimits(limits)
	if len(payload) > limits.MaxMessageBytes {
		return nil, errors.New("rpc value byte limit exceeded")
	}
	decoder := newWireDecoder(payload, limits.MaxMessageBytes)
	decoder.types = types
	count, err := decoder.Uint()
	if err != nil || count > uint64(limits.MaxValueElements) {
		return nil, errors.New("decode RPC values: invalid value count")
	}
	values := make([]Value, int(count))
	for index := range values {
		values[index], err = decodeBinaryValue(decoder, 0, limits)
		if err != nil {
			return nil, fmt.Errorf("decode RPC value %d: %w", index, err)
		}
	}
	if err := decoder.Done(); err != nil {
		return nil, err
	}
	if err := validateValuesForSchema(values, limits, types != nil); err != nil {
		return nil, err
	}
	return values, nil
}

// ValueKind is the schema wire representation of a value.
type ValueKind byte

const (
	ValueNil ValueKind = iota
	ValueBool
	ValueInt
	ValueUint
	ValueFloat
	ValueComplex
	ValueString
	ValueBytes
	ValueSlice
	ValueMap
	ValueStruct
	ValueOptional
	ValueResource
)

func encodeBinaryValue(encoder *wireEncoder, value Value) error {
	if encoder.types == nil {
		encoder.String(value.Type)
	} else {
		slot, ok := encoder.types[value.Type]
		if !ok {
			return fmt.Errorf("RPC type %q is not in the binding schema", value.Type)
		}
		encoder.Uint(slot)
	}
	if value.Resource != nil {
		encoder.Uint(uint64(ValueResource))
		encoder.Uint(value.Resource.Epoch)
		encoder.Uint(value.Resource.ObjectID)
		encoder.String(value.Resource.TypeHash)
		return nil
	}
	switch data := value.Data.(type) {
	case nil:
		encoder.Uint(uint64(ValueNil))
	case bool:
		encoder.Uint(uint64(ValueBool))
		encoder.Bool(data)
	case int64:
		encoder.Uint(uint64(ValueInt))
		encoder.Int(data)
	case uint64:
		encoder.Uint(uint64(ValueUint))
		encoder.Uint(data)
	case float64:
		encoder.Uint(uint64(ValueFloat))
		encoder.Float64(data)
	case complex128:
		encoder.Uint(uint64(ValueComplex))
		encoder.Complex128(data)
	case string:
		encoder.Uint(uint64(ValueString))
		encoder.String(data)
	case []byte:
		encoder.Uint(uint64(ValueBytes))
		encoder.Raw(data)
	case []Value:
		encoder.Uint(uint64(ValueSlice))
		encoder.Uint(uint64(len(data)))
		for _, item := range data {
			if err := encodeBinaryValue(encoder, item); err != nil {
				return err
			}
		}
	case []MapEntry:
		encoder.Uint(uint64(ValueMap))
		entries := make([]struct {
			key   []byte
			value MapEntry
		}, len(data))
		for index, entry := range data {
			var key wireEncoder
			key.types = encoder.types
			if err := encodeBinaryValue(&key, entry.Key); err != nil {
				return err
			}
			entries[index].key, entries[index].value = key.data, entry
		}
		sort.Slice(entries, func(i, j int) bool { return bytes.Compare(entries[i].key, entries[j].key) < 0 })
		encoder.Uint(uint64(len(entries)))
		for _, entry := range entries {
			encoder.data = append(encoder.data, entry.key...)
			if err := encodeBinaryValue(encoder, entry.value.Value); err != nil {
				return err
			}
		}
	case []Field:
		encoder.Uint(uint64(ValueStruct))
		fields := append([]Field(nil), data...)
		sort.Slice(fields, func(i, j int) bool { return fields[i].ID < fields[j].ID })
		encoder.Uint(uint64(len(fields)))
		for _, field := range fields {
			encoder.Uint(uint64(field.ID))
			if err := encodeBinaryValue(encoder, field.Value); err != nil {
				return err
			}
		}
	case Value:
		encoder.Uint(uint64(ValueOptional))
		return encodeBinaryValue(encoder, data)
	default:
		return fmt.Errorf("unsupported rpc value %T", value.Data)
	}
	return nil
}

func decodeBinaryValue(decoder *wireDecoder, depth int, limits Limits) (Value, error) {
	if depth > limits.MaxValueDepth {
		return Value{}, errors.New("rpc value depth limit exceeded")
	}
	var typeName string
	var err error
	if decoder.types == nil {
		typeName, err = decoder.String()
	} else {
		var slot uint64
		slot, err = decoder.Uint()
		if err == nil {
			if slot >= uint64(len(decoder.types)) {
				err = errors.New("RPC type slot is not in the binding schema")
			} else {
				typeName = decoder.types[slot]
			}
		}
	}
	if err != nil || typeName == "" {
		return Value{}, errors.New("invalid rpc value type")
	}
	kind, err := decoder.Uint()
	if err != nil {
		return Value{}, err
	}
	value := Value{Type: typeName}
	switch kind {
	case uint64(ValueNil):
	case uint64(ValueBool):
		value.Data, err = decoder.Bool()
	case uint64(ValueInt):
		value.Data, err = decoder.Int()
	case uint64(ValueUint):
		value.Data, err = decoder.Uint()
	case uint64(ValueFloat):
		value.Data, err = decoder.Float64()
	case uint64(ValueComplex):
		value.Data, err = decoder.Complex128()
	case uint64(ValueString):
		value.Data, err = decoder.String()
	case uint64(ValueBytes):
		var data []byte
		data, err = decoder.rawView()
		value.Data = append([]byte{}, data...)
	case uint64(ValueSlice):
		var count uint64
		count, err = decoder.Uint()
		if err == nil && count <= uint64(limits.MaxValueElements) {
			items := make([]Value, int(count))
			for index := range items {
				items[index], err = decodeBinaryValue(decoder, depth+1, limits)
				if err != nil {
					break
				}
			}
			value.Data = items
		} else if err == nil {
			err = errors.New("rpc value element limit exceeded")
		}
	case uint64(ValueMap):
		var count uint64
		count, err = decoder.Uint()
		if err == nil && count <= uint64(limits.MaxValueElements) {
			entries := make([]MapEntry, int(count))
			for index := range entries {
				entries[index].Key, err = decodeBinaryValue(decoder, depth+1, limits)
				if err == nil {
					entries[index].Value, err = decodeBinaryValue(decoder, depth+1, limits)
				}
				if err != nil {
					break
				}
			}
			value.Data = entries
		} else if err == nil {
			err = errors.New("rpc value element limit exceeded")
		}
	case uint64(ValueStruct):
		var count uint64
		count, err = decoder.Uint()
		if err == nil && count <= uint64(limits.MaxValueElements) {
			fields := make([]Field, int(count))
			for index := range fields {
				var id uint64
				id, err = decoder.Uint()
				if err == nil && (id == 0 || id > uint64(^uint32(0))) {
					err = errors.New("invalid rpc field ID")
				}
				fields[index].ID = uint32(id)
				if err == nil {
					fields[index].Value, err = decodeBinaryValue(decoder, depth+1, limits)
				}
				if err != nil {
					break
				}
			}
			value.Data = fields
		} else if err == nil {
			err = errors.New("rpc value element limit exceeded")
		}
	case uint64(ValueOptional):
		value.Data, err = decodeBinaryValue(decoder, depth+1, limits)
	case uint64(ValueResource):
		var ref ResourceRef
		ref.Epoch, err = decoder.Uint()
		if err == nil {
			ref.ObjectID, err = decoder.Uint()
		}
		if err == nil {
			ref.TypeHash, err = decoder.String()
		}
		value.Resource = &ref
	default:
		err = errors.New("unknown rpc value kind")
	}
	return value, err
}
