package rpc

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

func TestTypedValuesOwnershipAndLimits(t *testing.T) {
	schema, _ := NewSchema([]string{"Pair", "string", "[]uint8"}, Limits{})
	w := schema.Encoder(1)
	w.Begin("Pair", ValueStruct)
	w.Size(2, 1)
	w.Uint(1)
	w.Begin("string", ValueString)
	w.String("hello")
	w.End()
	w.Uint(2)
	w.Begin("[]uint8", ValueBytes)
	w.Bytes([]byte{})
	w.End()
	w.End()
	encoded, err := w.Finish()
	if err != nil {
		t.Fatal(err)
	}
	w.String("mutated")
	if _, err := w.Finish(); err == nil {
		t.Fatal("finished writer was reusable")
	}
	data := encoded.Bytes()
	data[0] = 0
	d := encoded.Decoder(1)
	if d.Header("Pair") != ValueStruct || d.Count() != 2 || d.Uint() != 1 || d.Header("string") != ValueString || d.String() != "hello" || d.Uint() != 2 || d.Header("[]uint8") != ValueBytes {
		t.Fatal("typed message changed")
	}
	if data := d.Bytes(); data == nil || len(data) != 0 {
		t.Fatal("empty byte presence changed")
	}
	if err := d.Done(); err != nil {
		t.Fatal(err)
	}
	public := encoded.Bytes()
	parsed, err := schema.Parse(public)
	if err != nil {
		t.Fatal(err)
	}
	clear(public)
	if !bytes.Equal(parsed.Bytes(), encoded.Bytes()) {
		t.Fatal("public input retained caller storage")
	}
	small, _ := NewSchema([]string{"Pair", "string", "[]uint8"}, Limits{MaxValueElements: 2})
	if _, err := small.Convert(encoded); err == nil {
		t.Fatal("binding element limit ignored")
	}
	for _, data := range [][]byte{{1, 99, 0}, {1, 0, 10, 1, 0, 1, 6, 0}, {1, 0, 10, 2, 1, 1, 6, 0, 1, 1, 6, 0}} {
		if _, err := schema.Parse(data); err == nil {
			t.Fatalf("invalid payload accepted: %x", data)
		}
	}
}

func TestByteStringVocabularyAndLimits(t *testing.T) {
	schema, err := NewSchema([]string{"string", "bytestring", "[]uint8"}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewSchema([]string{"bytestring", "string"}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	const raw = "\xff\x00\x80a"
	w := schema.Encoder(2)
	for _, s := range []string{"", raw} {
		w.Begin("bytestring", ValueBytes)
		w.ByteString(s)
		w.End()
	}
	encoded, err := w.Finish()
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := other.Convert(encoded)
	if err != nil {
		t.Fatal(err)
	}
	d := mapped.Decoder(2)
	for _, want := range []string{"", raw} {
		if d.Header("bytestring") != ValueBytes || d.ByteString() != want {
			t.Fatal("byte string changed across type slots")
		}
	}
	if err := d.Done(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []Value{{Type: "bytestring"}, {Type: "bytestring", Data: "text"}, {Type: "string", Data: raw}, {Type: "string", Data: []byte(raw)}} {
		if _, err := schema.EncodeValues([]Value{invalid}); err == nil {
			t.Fatalf("accepted %+v", invalid)
		}
	}
	limited, err := NewSchema([]string{"bytestring"}, Limits{MaxMessageBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := limited.EncodeValues([]Value{{Type: "bytestring", Data: make([]byte, 16)}}); err == nil {
		t.Fatal("accepted oversized byte string")
	}
}

func TestEncodedVocabularyLimits(t *testing.T) {
	t.Run("slot byte accounting", func(t *testing.T) {
		schema, _ := NewSchema([]string{"string"}, Limits{MaxMessageBytes: 4096, MaxValueElements: 128})
		values := make([]Value, 100)
		for i := range values {
			values[i] = Value{Type: "string", Data: string(bytes.Repeat([]byte{'x'}, 35))}
		}
		encoded, err := schema.EncodeValues(values)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := encoded.Values()
		if err != nil || !reflect.DeepEqual(decoded, values) {
			t.Fatalf("schema roundtrip: %v", err)
		}
		if len(encoded.Bytes()) != 3801 {
			t.Fatalf("wire bytes = %d", len(encoded.Bytes()))
		}
	})
	generic, _ := NewSchema(nil, Limits{})
	source, err := generic.EncodeValues([]Value{{Type: "string", Data: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	compact, _ := NewSchema([]string{"string"}, Limits{MaxMessageBytes: 5})
	converted, err := compact.Convert(source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(converted.Bytes(), []byte{1, 0, 6, 1, 'x'}) {
		t.Fatalf("compact = %x", converted.Bytes())
	}
	if _, err := compact.Parse(converted.Bytes()); err != nil {
		t.Fatalf("payload at byte limit: %v", err)
	}
	if _, err := compact.Parse(source.Bytes()); !errors.Is(err, errValueLimit) {
		t.Fatalf("payload above byte limit: %v", err)
	}
	small, _ := NewSchema(nil, Limits{MaxMessageBytes: 5})
	if _, err := small.Convert(converted); err == nil {
		t.Fatal("expanded payload exceeded destination limit")
	}
	if values, err := converted.Values(); err != nil || values[0].Data != "x" {
		t.Fatalf("failed conversion changed source: %#v / %v", values, err)
	}
	if _, err := compact.Convert(&EncodedValues{}); err == nil {
		t.Fatal("uninitialized payload accepted")
	}
}

func TestEncodedResourceMapping(t *testing.T) {
	hash := string(bytes.Repeat([]byte{'a'}, 64))
	schema, _ := NewSchema([]string{hash, "string"}, Limits{})
	ref := ResourceRef{Epoch: 1, ObjectID: 128, TypeHash: hash}
	w := schema.Encoder(3)
	w.Begin(hash, ValueResource)
	w.Resource(ref)
	w.End()
	w.Begin("string", ValueString)
	w.String("body")
	w.End()
	w.Begin(hash, ValueResource)
	w.Resource(ref)
	w.End()
	values, err := w.Finish()
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := values.MapResources(func(ref ResourceRef) (ResourceRef, error) { ref.Epoch = 300; ref.ObjectID = 1; return ref, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := values.Resources(); len(got) != 2 || got[0] != ref || got[1] != ref {
		t.Fatalf("source refs = %#v", got)
	}
	decoded, err := mapped.Values()
	if err != nil {
		t.Fatal(err)
	}
	if decoded[1].Data != "body" || decoded[0].Resource.Epoch != 300 || *decoded[0].Resource != *decoded[2].Resource {
		t.Fatalf("mapped = %#v", decoded)
	}
	generic, _ := NewSchema(nil, Limits{})
	converted, err := generic.Convert(mapped)
	if err != nil {
		t.Fatal(err)
	}
	remapped, err := converted.MapResources(func(ref ResourceRef) (ResourceRef, error) { ref.ObjectID = 99999; return ref, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := generic.Parse(remapped.Bytes()); err != nil {
		t.Fatal(err)
	}
}

func FuzzEncodedValues(f *testing.F) {
	schema, err := NewSchema([]string{
		"string", "[]string", "Pair", "int64", "uint64", "map[string]int64", "optional[int64]", "fuzz.Enum", "bytestring",
	}, Limits{MaxMessageBytes: 4096, MaxValueElements: 128, MaxValueDepth: 8})
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte{1, 0, 6, 2, 'o', 'k'})
	f.Add([]byte{0})
	f.Add([]byte{1, 2, 10, 2, 2, 0, 6, 1, 'z', 1, 0, 6, 1, 'a'}) // fields in reverse ID order
	f.Add([]byte{1, 2, 10, 2, 1, 0, 6, 0, 1, 0, 6, 0})           // repeated field ID
	for _, value := range []Value{
		{Type: "map[string]int64", Data: []MapEntry{{Key: Value{Type: "string", Data: "key"}, Value: Value{Type: "int64", Data: int64(-1)}}}},
		{Type: "optional[int64]", Data: Value{Type: "int64", Data: int64(42)}},
		{Type: "fuzz.Enum", Data: int64(1<<31 - 1)},
		{Type: "bytestring", Data: []byte{0xff, 0, 0x80}},
	} {
		data, err := schema.Encode([]Value{value})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	generic, err := NewSchema(nil, Limits{MaxMessageBytes: 16384, MaxValueElements: 128, MaxValueDepth: 8})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		encoded, err := schema.Parse(data)
		values, decodeErr := schema.Decode(data)
		if (err == nil) != (decodeErr == nil) {
			t.Fatalf("parse = %v, decode = %v", err, decodeErr)
		}
		if err != nil {
			return
		}
		converted, err := generic.Convert(encoded)
		if err != nil {
			t.Fatal(err)
		}
		inline, err := generic.Parse(converted.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := inline.Values()
		if err != nil || !reflect.DeepEqual(values, decoded) {
			t.Fatalf("converted values = %#v, want %#v, err: %v", decoded, values, err)
		}
		requireCanonicalRoundTrip(t, schema, values)
	})
}

func BenchmarkTypedTupleEncoding(b *testing.B) {
	schema, _ := NewSchema([]string{"[]int64", "int64"}, Limits{})
	const count = 4096
	for _, typed := range []bool{false, true} {
		name := "dynamic"
		if typed {
			name = "typed"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var encoded []byte
				if typed {
					w := schema.Encoder(1)
					w.Begin("[]int64", ValueSlice)
					w.Size(count, 1)
					for i := 0; i < count; i++ {
						w.Begin("int64", ValueInt)
						w.Int(int64(i))
						w.End()
					}
					w.End()
					values, err := w.Finish()
					if err != nil {
						b.Fatal(err)
					}
					encoded = values.data
				} else {
					items := make([]Value, count)
					for i := range items {
						items[i] = Value{Type: "int64", Data: int64(i)}
					}
					var err error
					encoded, err = schema.Encode([]Value{{Type: "[]int64", Data: items}})
					if err != nil {
						b.Fatal(err)
					}
				}
				if len(encoded) < count*3 {
					b.Fatal("truncated tuple")
				}
			}
		})
	}
}
