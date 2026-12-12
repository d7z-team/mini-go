package runtime

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func (m *moduleInstance) decodeConstant(typ vmType, raw json.RawMessage) (vmValue, error) {
	// Resolve the declared reference once. Looking up its display text can
	// bind a primitive such as String to a package declaration of that name.
	typ = m.resolvedRuntimeType(typ)
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if typ.Is(types.Slice) {
			return newVMValue(typ, (*vmSlice)(nil)), nil
		}
		return newVMValue(typ, nil), nil
	}
	switch {
	case typ.Primitive(types.PrimitiveBool):
		var out bool
		if err := json.Unmarshal(raw, &out); err != nil {
			return vmValue{}, err
		}
		return newVMValue(typ, out), nil
	case typ.Primitive(types.PrimitiveString):
		out, err := bytecode.DecodeStringConstant(raw)
		if err != nil {
			return vmValue{}, err
		}
		return newVMValue(typ, out), nil
	case m.isByteSliceType(typ):
		var encoded string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return vmValue{}, err
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return vmValue{}, err
		}
		return newByteSliceHeaderValue(typ, data, len(data), len(data)), nil
	}
	if out, ok, err := decodeNumericConstant(typ, raw); ok || err != nil {
		return out, err
	}
	var number json.Number
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err == nil {
		out, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil {
			return vmValue{}, err
		}
		return newVMValue(typ, out), nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return vmValue{}, err
	}
	return newVMValue(typ, out), nil
}

func truthy(value vmValue) (bool, error) {
	if out, ok := value.boolValue(); ok {
		return out, nil
	}
	if value.payload() == nil {
		return false, nil
	}
	return false, fmt.Errorf("expected Bool condition, got %s", value.Type)
}
