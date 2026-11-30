package types

import (
	"strings"
	"testing"
)

func TestFieldRecordsPreserveByteOffsetsAndTags(t *testing.T) {
	bytes := TypeNode{ID: "before", Kind: Array, Length: 65, Elem: Builtin(PrimitiveUint8)}
	tag := strings.Repeat("界", 64)
	fields := []Field{
		{Name: "First", Type: Ref(bytes), Tag: tag},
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
	if records != want {
		t.Fatalf("field records %x; want %x", records, want)
	}
	table.Nodes[1].FieldRecords = records
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, pos := range []int{0, 3, len(records) - 1} {
		corrupt := []byte(records)
		corrupt[pos] ^= 1
		table.Nodes[1].FieldRecords = string(corrupt)
		if err := table.Validate(); err == nil {
			t.Fatalf("accepted corrupt field record at byte %d", pos)
		}
	}
}
