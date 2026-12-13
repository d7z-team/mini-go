package types

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestLogicalLayoutTrailingZeroAndOverflow(t *testing.T) {
	var layout LogicalLayout
	if !layout.AppendField(0, 8, true) || layout.Size != 0 || layout.Align != 8 {
		t.Fatalf("all zero-sized fields: %+v", layout)
	}
	layout = LogicalLayout{}
	if !layout.AppendField(1, 1, false) || !layout.AppendField(0, 8, true) ||
		layout.Size != 16 || layout.Align != 8 || !slices.Equal(layout.FieldOffsets, []uint64{0, 8}) {
		t.Fatalf("trailing zero-sized field: %+v", layout)
	}
	for _, size := range []uint64{math.MaxUint64, math.MaxUint64 - 7} {
		layout = LogicalLayout{Size: size, Align: 8}
		if layout.AppendField(0, 8, true) || layout.Size != size || len(layout.FieldOffsets) != 0 {
			t.Fatalf("overflow at %d changed layout: %+v", size, layout)
		}
	}
}

func TestFieldRecordsPreserveByteOffsetsAndTags(t *testing.T) {
	bytes := TypeNode{ID: "before", Kind: Array, Length: 65, Elem: Builtin(PrimitiveUint8)}
	tag := strings.Repeat("界", 64)
	fields := []Field{
		{Name: "First", Type: Ref(bytes), Tag: ByteString(tag)},
		{Name: "ä", Type: Builtin(PrimitiveUint64), Embedded: true},
	}
	node := TypeNode{ID: "record", Kind: Struct, Fields: fields}
	table := NewTable(bytes, node)
	layouts := ReflectionLayouts{Table: table}
	layout, ok := layouts.Layout(Ref(node))
	if !ok || layout.Size != 80 || layout.Align != 8 || layout.FieldOffsets[1] != 72 {
		t.Fatalf("unexpected logical layout %+v", layout)
	}
	records := FieldRecords(fields, layout.FieldOffsets)
	// Relative byte boundaries 0, 200, 206. The second record starts at
	// logical offset 72 and carries both embedded and unexported flags.
	want := "\x02\x00\x00\x48\x01\x4e\x01" + "\x00\x00First\x00" + tag + "\x48\x01\x03ä\x00"
	if string(records) != want {
		t.Fatalf("field records %x; want %x", records, want)
	}
	table.Nodes[1].FieldRecords = records
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, pos := range []int{0, 3, len(records) - 1} {
		corrupt := []byte(records)
		corrupt[pos] ^= 1
		table.Nodes[1].FieldRecords = ByteString(corrupt)
		if err := table.Validate(); err == nil {
			t.Fatalf("accepted corrupt field record at byte %d", pos)
		}
	}
}

func TestTagBytesRoundTrip(t *testing.T) {
	random := rand.New(rand.NewPCG(0xda7a, 0x71))
	for size := 0; size <= 256; size += 7 {
		raw := make([]byte, size)
		for i := range raw {
			raw[i] = byte(random.Uint32())
		}
		field := Field{Name: "X", Type: Builtin(PrimitiveInt), Tag: ByteString(raw)}
		encoded, err := json.Marshal(field)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Field
		if err = json.Unmarshal(encoded, &decoded); err != nil || decoded.Tag != field.Tag {
			t.Fatalf("tag size %d: %x %v", size, decoded.Tag, err)
		}
		table := NewTable()
		text := "struct{" + FormatStructField(field, "Int") + "}"
		ref, err := NewParser("", table).ParseCanonical(text)
		if err != nil {
			t.Fatal(err)
		}
		node, ok := table.Node(ref)
		if !ok || node.Fields[0].Tag != field.Tag || FormatWithTable(table, ref) != text {
			t.Fatalf("bad type %s", text)
		}
		records := FieldRecords(node.Fields, []uint64{0})
		node.FieldRecords = records[:len(records)-1]
		if err := NewTable(node).Validate(); err == nil {
			t.Fatalf("accepted truncated field record at size %d", size)
		}
		node.FieldRecords = records
		if err := NewTable(node).Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "/w", "/x==", "/w==\n", "!!!!"} {
		tag := ByteString("intact")
		data, _ := json.Marshal(bad)
		if err := json.Unmarshal(data, &tag); err == nil || tag != "intact" {
			t.Fatalf("invalid tag %q changed state", bad)
		}
	}
}
