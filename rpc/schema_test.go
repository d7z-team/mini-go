package rpc

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestSharedSchemaWire(t *testing.T) {
	data, err := os.ReadFile("../testdata/rpc/wire/schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name           string
		Types          []string
		Values, Schema string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, item := range cases {
		t.Run(item.Name, func(t *testing.T) {
			schema, err := NewSchema(item.Types, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			source, err := hex.DecodeString(item.Values)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := hex.DecodeString(item.Schema)
			if err != nil {
				t.Fatal(err)
			}
			values, err := DecodeValues(source, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := schema.Encode(values)
			if err != nil || !bytes.Equal(encoded, wire) {
				t.Fatalf("schema = %x / %v, want %x", encoded, err, wire)
			}
			decoded, err := schema.Decode(wire)
			if err != nil || !reflect.DeepEqual(decoded, values) {
				t.Fatalf("decode = %#v / %v", decoded, err)
			}
			raw, err := schema.Parse(wire)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err = raw.Values()
			if err != nil || !reflect.DeepEqual(decoded, values) {
				t.Fatalf("raw decode = %#v / %v", decoded, err)
			}
			generic, _ := NewSchema(nil, Limits{})
			converted, err := generic.Convert(raw)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(converted.Bytes(), source) {
				t.Fatalf("generic = %x, want %x", converted.Bytes(), source)
			}
			reversed := append([]string(nil), item.Types...)
			for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
				reversed[i], reversed[j] = reversed[j], reversed[i]
			}
			target, _ := NewSchema(reversed, Limits{})
			rebound, err := target.Convert(raw)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err = rebound.Values()
			if err != nil || !reflect.DeepEqual(decoded, values) {
				t.Fatalf("rebound = %#v / %v", decoded, err)
			}
			back, err := schema.Convert(rebound)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(back.Bytes(), wire) {
				t.Fatalf("roundtrip = %x, want %x", back.Bytes(), wire)
			}
			if _, err := schema.Decode(append(append([]byte(nil), wire...), 0)); err == nil {
				t.Fatal("trailing schema bytes accepted")
			}
			if _, err := schema.Parse(append(append([]byte(nil), wire...), 0)); err == nil {
				t.Fatal("trailing raw bytes accepted")
			}
		})
	}
}

func TestSchemaValueTypes(t *testing.T) {
	for _, typ := range []string{" int64 ", "[] int64", "map[string]\tint64", "dynamic.\u00a0Type"} {
		if _, err := NewSchema([]string{typ}, Limits{}); err == nil {
			t.Fatalf("bound type %q accepted", typ)
		}
		if _, err := EncodeValues([]Value{{Type: typ}}, Limits{}); err == nil {
			t.Fatalf("inline type %q accepted", typ)
		}
	}
}
