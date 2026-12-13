package rpc

import (
	"bytes"
	"math"
	"testing"
	"unicode/utf8"
)

func FuzzValueCodecRoundTrip(f *testing.F) {
	f.Add(uint8(0), int64(-1), uint64(1), uint64(0x3ff0000000000000), uint64(0x8000000000000000), "value", []byte("bytes"))
	f.Add(uint8(8), int64(42), uint64(7), uint64(0x7ff8000000000001), uint64(0x0000000000000001), "key", []byte{0, 1, 2})
	f.Add(uint8(10), int64(0), uint64(0), uint64(0), uint64(0), "optional", []byte(nil))
	f.Add(uint8(11), int64(0), uint64(99), uint64(0), uint64(0), "", []byte(nil))
	f.Add(uint8(13), int64(0), uint64(0), uint64(0), uint64(0), "\xff\x00", []byte(nil))

	limits := Limits{}
	schema, err := NewSchema([]string{
		"bool", "int64", "uint64", "float64", "complex128", "string", "[]uint8", "[]int64",
		"map[string][]uint8", "fuzz.Message", "optional[string]", testResourceHash, "bytestring",
	}, limits)
	if err != nil {
		f.Fatal(err)
	}
	generic, err := NewSchema(nil, limits)
	if err != nil {
		f.Fatal(err)
	}

	f.Fuzz(func(t *testing.T, kind uint8, signed int64, unsigned, realBits, imagBits uint64, text string, data []byte) {
		if len(text) > 4096 || len(data) > 4096 {
			t.Skip()
		}
		var value Value
		str := Value{Type: "string", Data: text}
		kind %= 14
		switch kind {
		case 0:
			value = Value{Type: "bool", Data: unsigned&1 != 0}
		case 1:
			value = Value{Type: "int64", Data: signed}
		case 2:
			value = Value{Type: "uint64", Data: unsigned}
		case 3:
			value = Value{Type: "float64", Data: math.Float64frombits(realBits)}
		case 4:
			value = Value{Type: "complex128", Data: complex(math.Float64frombits(realBits), math.Float64frombits(imagBits))}
		case 5:
			value = str
		case 6:
			value = Value{Type: "[]uint8", Data: data}
		case 7:
			value = Value{Type: "[]int64", Data: []Value{{Type: "int64", Data: signed}, {Type: "int64", Data: int64(unsigned)}}}
		case 8:
			value = Value{Type: "map[string][]uint8", Data: []MapEntry{{
				Key:   str,
				Value: Value{Type: "[]uint8", Data: data},
			}}}
		case 9:
			value = Value{Type: "fuzz.Message", Data: []Field{
				{ID: 1, Value: str},
				{ID: 2, Value: Value{Type: "int64", Data: signed}},
			}}
		case 10:
			value = Value{Type: "optional[string]", Data: str}
		case 11:
			value = Value{Type: testResourceHash, Resource: &ResourceRef{
				Epoch: unsigned | 1, ObjectID: realBits | 1, TypeHash: testResourceHash,
			}}
		case 12:
			value = Value{Type: "optional[string]"}
		case 13:
			value = Value{Type: "bytestring", Data: []byte(text)}
		}

		values := []Value{value}
		encoded, err := EncodeValues(values, limits)
		wire, wireErr := schema.Encode(values)
		if (kind == 5 || kind == 8 || kind == 9 || kind == 10) && !utf8.ValidString(text) {
			if err == nil || wireErr == nil {
				t.Fatalf("%s accepted invalid UTF-8: generic %v, bound %v", value.Type, err, wireErr)
			}
			return
		}
		if err != nil || wireErr != nil {
			t.Fatalf("encode %s: generic %v, bound %v", value.Type, err, wireErr)
		}
		decoded, err := DecodeValues(encoded, limits)
		if err != nil {
			t.Fatalf("encoded value failed to decode: %v", err)
		}
		if value.Type == "bytestring" && !bytes.Equal(decoded[0].Data.([]byte), []byte(text)) {
			t.Fatal("byte string changed during encoding or decoding")
		}
		again, err := EncodeValues(decoded, limits)
		if err != nil {
			t.Fatalf("decoded value failed to encode: %v", err)
		}
		if !bytes.Equal(encoded, again) {
			t.Fatalf("wire value changed after round trip: %#v != %#v", encoded, again)
		}
		raw, err := schema.Parse(wire)
		if err != nil {
			t.Fatal(err)
		}
		converted, err := generic.Convert(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(converted.Bytes(), encoded) {
			t.Fatalf("raw conversion changed the value: %x != %x", converted.Bytes(), encoded)
		}
		decoded, err = schema.Decode(wire)
		if err != nil {
			t.Fatal(err)
		}
		canonical, err := EncodeValues(decoded, limits)
		if err != nil || !bytes.Equal(canonical, encoded) {
			t.Fatalf("schema changed the value: %x != %x: %v", canonical, encoded, err)
		}
	})
}
