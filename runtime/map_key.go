package runtime

import (
	"encoding/binary"
	"fmt"
	"hash/maphash"

	"github.com/d7z-team/mini-go/compiler/types"
)

type vmMapKey struct {
	Kind         uint8
	TypeIdentity string
	Bool         bool
	Int64        int64
	Uint64       uint64
	Text         string
	NonReflexive bool
	Sequence     uint64
}

const (
	vmMapKeyGeneric uint8 = iota
	vmMapKeyBool
	vmMapKeyString
	vmMapKeyInt
	vmMapKeyUint
)

func (key vmMapKey) String() string {
	if key.NonReflexive {
		return fmt.Sprintf("%s:nonreflexive:%d", key.Text, key.Sequence)
	}
	switch key.Kind {
	case vmMapKeyBool:
		return fmt.Sprintf("%s:bool:%t", key.TypeIdentity, key.Bool)
	case vmMapKeyString:
		return fmt.Sprintf("%s:string:%s", key.TypeIdentity, key.Text)
	case vmMapKeyInt:
		return fmt.Sprintf("%s:int:%d", key.TypeIdentity, key.Int64)
	case vmMapKeyUint:
		return fmt.Sprintf("%s:uint:%d", key.TypeIdentity, key.Uint64)
	default:
		return key.Text
	}
}

func (m *moduleInstance) normalizedMapKey(object, key vmValue) (vmMapKey, error) {
	if object.layouts != nil {
		if layout, ok := object.layouts.load(object.Type); ok {
			object.layouts.mu.RLock()
			plan := object.layouts.mapLayouts[layout.ID]
			object.layouts.mu.RUnlock()
			if plan != nil {
				return plan.mapKey(m, key)
			}
		}
	}
	if keyType, _, ok := m.resolvedRuntimeType(object.Type).MapInfo(); ok {
		return m.mapKeyForType(key, keyType)
	}
	return m.mapKey(key)
}

func (m *moduleInstance) mapKeyForType(key vmValue, keyType vmType) (vmMapKey, error) {
	normalized, err := m.coerceAssignableRuntimeValue(key, keyType, false)
	if err != nil {
		return vmMapKey{}, fmt.Errorf("map key: %w", err)
	}
	return m.mapKey(normalized)
}

func (plan *preparedMapLayout) mapKey(m *moduleInstance, key vmValue) (vmMapKey, error) {
	if !key.Type.Equal(plan.keyType) {
		return m.mapKeyForType(key, plan.keyType)
	}
	if plan.keyIdentity != "" {
		switch plan.keyLayout.Primitive {
		case types.PrimitiveBool:
			value, ok := key.boolValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyBool, TypeIdentity: plan.keyIdentity, Bool: value}, nil
			}
		case types.PrimitiveInt, types.PrimitiveInt8, types.PrimitiveInt16, types.PrimitiveInt32, types.PrimitiveInt64:
			value, ok := key.signedValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyInt, TypeIdentity: plan.keyIdentity, Int64: value}, nil
			}
		case types.PrimitiveUint, types.PrimitiveUint8, types.PrimitiveUint16, types.PrimitiveUint32, types.PrimitiveUint64, types.PrimitiveUintptr:
			value, ok := key.unsignedValue()
			if ok {
				return vmMapKey{Kind: vmMapKeyUint, TypeIdentity: plan.keyIdentity, Uint64: value}, nil
			}
		case types.PrimitiveString:
			if value, ok := key.payload().(string); ok {
				return vmMapKey{Kind: vmMapKeyString, TypeIdentity: plan.keyIdentity, Text: value}, nil
			}
		}
	}
	return m.mapKey(key)
}

var managedMapHashSeed = maphash.MakeSeed()

func managedMapKeyHash(key vmMapKey, text []byte) uint32 {
	var hash maphash.Hash
	hash.SetSeed(managedMapHashSeed)
	// Common scalar keys avoid formatting a temporary string for every lookup.
	_, _ = hash.WriteString(key.TypeIdentity)
	_ = hash.WriteByte(key.Kind)
	var raw [8]byte
	switch key.Kind {
	case vmMapKeyBool:
		if key.Bool {
			raw[0] = 1
		}
		_, _ = hash.Write(raw[:1])
	case vmMapKeyInt:
		binary.LittleEndian.PutUint64(raw[:], uint64(key.Int64))
		_, _ = hash.Write(raw[:])
	case vmMapKeyUint:
		binary.LittleEndian.PutUint64(raw[:], key.Uint64)
		_, _ = hash.Write(raw[:])
	default:
		if text != nil {
			_, _ = hash.Write(text)
		} else {
			_, _ = hash.WriteString(key.Text)
		}
	}
	return uint32(hash.Sum64())
}
