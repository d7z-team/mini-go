package rpc

import (
	"bytes"
	"errors"
	"fmt"
	"math"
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
	if err := validateValues(values, limits, types != nil); err != nil {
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
	decoder := valueTreeDecoder{
		wireDecoder: newWireDecoder(payload, limits.MaxMessageBytes),
		remaining:   limits.MaxValueElements,
		maxDepth:    limits.MaxValueDepth,
	}
	decoder.types = types
	count, err := decoder.count(1)
	if err != nil {
		return nil, fmt.Errorf("decode RPC values: %w", err)
	}
	values := make([]Value, count)
	for index := range values {
		values[index], err = decoder.value(0, "")
		if err != nil {
			return nil, fmt.Errorf("decode RPC value %d: %w", index, err)
		}
	}
	if err := decoder.Done(); err != nil {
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
		encoder.resourceRef(*value.Resource)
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

func (d *wireDecoder) valueType() (string, error) {
	if d.types == nil {
		typ, err := d.String()
		if err == nil && !validTypeName(typ) {
			return "", errors.New("invalid RPC type name")
		}
		return typ, err
	}
	slot, err := d.Uint()
	if err != nil || slot >= uint64(len(d.types)) {
		return "", errors.New("RPC type slot is not bound")
	}
	return d.types[slot], nil
}

// Both wire readers check the declared shape before allocating children.
// The signed value is consumed here because named enums require an int32.
type valueHeader struct {
	typ, key, elem string
	kind           ValueKind
	kindStart      int
	integer        int64
}

func (d *wireDecoder) readValueHeader(expected string, h *valueHeader) error {
	typ, err := d.valueType()
	if err != nil {
		return err
	}
	if expected != "" && typ != expected {
		return errors.New("RPC element type mismatch")
	}
	// All valid kinds have a one-byte canonical varint.
	h.kindStart = d.offset
	kind, err := d.byte()
	if err != nil || kind > byte(ValueResource) {
		return errors.New("invalid RPC value kind")
	}
	h.typ, h.kind = typ, ValueKind(kind)
	if h.kind == ValueResource {
		return nil
	}
	if h.kind == ValueInt {
		h.integer, err = d.Int()
		if err != nil {
			return err
		}
	}
	var ok bool
	h.key, h.elem, ok = checkValueKind(typ, h.kind, h.integer)
	if !ok {
		return errors.New("RPC type and kind mismatch")
	}
	return nil
}

func (d *wireDecoder) fieldID(seen map[uint32]bool) (uint32, error) {
	id, err := d.Uint()
	if err != nil || id == 0 || id > math.MaxUint32 || seen[uint32(id)] {
		return 0, errors.New("invalid RPC field ID")
	}
	seen[uint32(id)] = true
	return uint32(id), nil
}

func (d *wireDecoder) valueResource(typ string, depth int) (ResourceRef, error) {
	if depth != 0 {
		return ResourceRef{}, errors.New("RPC resource must be top-level")
	}
	ref, err := d.resourceRef()
	if err != nil || ref.TypeHash != typ || validateResourceRef(ref) != nil {
		return ResourceRef{}, errors.New("invalid RPC resource value")
	}
	return ref, nil
}

type valueTreeDecoder struct {
	*wireDecoder
	remaining int
	maxDepth  int
}

// Reserve every child before allocating its container, including both sides
// of a map entry. Each child needs at least a type slot and a kind byte.
func (d *valueTreeDecoder) count(width int) (int, error) {
	count, err := d.Uint()
	if err != nil {
		return 0, err
	}
	if d.remaining < 0 || count > uint64(d.remaining/width) {
		return 0, fmt.Errorf("%w: elements", errValueLimit)
	}
	if count > uint64(d.Remaining()/(2*width)) {
		return 0, errors.New("truncated RPC value collection")
	}
	d.remaining -= int(count) * width
	return int(count), nil
}

func (d *valueTreeDecoder) value(depth int, expected string) (Value, error) {
	if depth > d.maxDepth {
		return Value{}, fmt.Errorf("%w: depth", errValueLimit)
	}
	var h valueHeader
	err := d.readValueHeader(expected, &h)
	if err != nil {
		return Value{}, err
	}
	value := Value{Type: h.typ}
	switch h.kind {
	case ValueNil:
	case ValueBool:
		value.Data, err = d.Bool()
	case ValueInt:
		value.Data = h.integer
	case ValueUint:
		value.Data, err = d.Uint()
	case ValueFloat:
		value.Data, err = d.Float64()
	case ValueComplex:
		value.Data, err = d.Complex128()
	case ValueString:
		value.Data, err = d.String()
	case ValueBytes:
		var data []byte
		data, err = d.rawView()
		value.Data = append([]byte{}, data...)
	case ValueSlice:
		count, countErr := d.count(1)
		if countErr != nil {
			return Value{}, countErr
		}
		items := make([]Value, count)
		for index := range items {
			items[index], err = d.value(depth+1, h.elem)
			if err != nil {
				return Value{}, err
			}
		}
		value.Data = items
	case ValueMap:
		count, countErr := d.count(2)
		if countErr != nil {
			return Value{}, countErr
		}
		entries := make([]MapEntry, count)
		for index := range entries {
			entries[index].Key, err = d.value(depth+1, h.key)
			if err == nil {
				entries[index].Value, err = d.value(depth+1, h.elem)
			}
			if err != nil {
				return Value{}, err
			}
		}
		value.Data = entries
	case ValueStruct:
		count, countErr := d.count(1)
		if countErr != nil {
			return Value{}, countErr
		}
		fields := make([]Field, count)
		seen := make(map[uint32]bool, count)
		for index := range fields {
			fields[index].ID, err = d.fieldID(seen)
			if err == nil {
				fields[index].Value, err = d.value(depth+1, "")
			}
			if err != nil {
				return Value{}, err
			}
		}
		value.Data = fields
	case ValueOptional:
		if d.remaining == 0 {
			return Value{}, fmt.Errorf("%w: optional element", errValueLimit)
		}
		d.remaining--
		value.Data, err = d.value(depth+1, h.elem)
	case ValueResource:
		var ref ResourceRef
		ref, err = d.valueResource(h.typ, depth)
		value.Resource = &ref
	}
	return value, err
}
