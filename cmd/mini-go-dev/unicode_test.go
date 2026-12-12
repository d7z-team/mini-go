package main

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/token"
)

func TestFrozenUnicodeNames(t *testing.T) {
	version, tables, err := unicodeTables()
	if err != nil {
		t.Fatal(err)
	}
	if version != token.UnicodeVersion {
		t.Fatalf("identifier data version = %s, want %s", token.UnicodeVersion, version)
	}
	const maxRune = 0x10ffff
	expected := make([]byte, maxRune+1)
	for i, name := range []string{"_L", "_Nd", "_Lu"} {
		if len(tables[name]) == 0 {
			t.Fatalf("missing %s", name)
		}
		for _, row := range tables[name] {
			for r := row[0]; r <= row[1]; r += row[2] {
				expected[r] |= 1 << i
			}
		}
	}
	for r := rune(0); r <= maxRune; r++ {
		start := r == '_' || expected[r]&1 != 0
		part := start || expected[r]&2 != 0
		exported := expected[r]&4 != 0
		if token.IsIdentifierStart(r) != start || token.IsIdentifierPart(r) != part || token.IsExportedName(string(r)) != exported {
			t.Fatalf("Unicode name classification mismatch at U+%04X", r)
		}
	}
}
