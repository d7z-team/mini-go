package semantic

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
)

func TestInstructionConstraints(t *testing.T) {
	for _, tc := range []struct{ declaration, code string }{
		{"const count = 1;asm op count(x int) int {version 1;cost 5}", "semantic.asm.declaration"},
		{"asm op count(x int) (a, a int) {version 1;cost 5}", "semantic.scope.duplicate"},
		{"asm op count(x int) (x int) {version 1;cost 5}", "semantic.scope.duplicate"},
		{"asm op count() (...int) {version 1;cost 5}", "ast.func.result.variadic"},
		{"asm op count(s string){version 1;cost 5}", "semantic.asm.declaration"},
		{"type Item[T any] struct{N T};asm op count(s []Item[int]){version 1;cost 5;write s.N}", "semantic.asm.declaration"},
		{"asm op count(s string){version 1;cost 1;limit s,9;write s}", "semantic.asm.declaration"},
		{"asm op count(s []int){version 1;cost 0;limit s,9}", "semantic.asm.constraint"},
		{"asm op count(s []int){version 1;cost 1;limit s,1<<32}", "semantic.asm.constraint"},
		{"asm op count(s []int){version 1;cost 1;limit s,1;limit s,2}", "semantic.asm.constraint"},
		{"asm op count(s []struct{}){version 1;cost 1;limit s,65537}", "semantic.asm.declaration"},
		{"asm op count(s []*int){version 1;cost 1;limit s,16385}", "semantic.asm.declaration"},
		{"asm op count(x *Row){version 1;cost 1;write x.Pair;read x.Pair.A}", "semantic.asm.declaration"},
		{"asm op count(x *Row){version 1;cost 1;write x.P.A}", "semantic.asm.constraint"},
		{"asm op count(a,b *int){version 1;cost 1;write a;write b;overlap snapshot}", "semantic.asm.declaration"},
		{"asm op count(x int){version 1;cost 1;imm x};asm func F(x int){count x}", "semantic.asm.immediate"},
		{"asm op count(x int){version 1;cost 1};func F(){count(1)}", "semantic.asm.reference"},
	} {
		t.Run(tc.declaration, func(t *testing.T) {
			parsed := parser.ParseSource("example", "ops.mgo", "package ops\ntype Pair struct{A int};type Row struct{Pair Pair;P *Pair}\n"+tc.declaration)
			if source.HasErrors(parsed.Diagnostics) {
				t.Fatal(parsed.Diagnostics)
			}
			diagnostics := Check(parsed.Program).Info.Diagnostics
			for _, d := range diagnostics {
				if string(d.Code) == tc.code {
					return
				}
			}
			t.Fatalf("want %s, got %v", tc.code, diagnostics)
		})
	}
}

func TestInstructionContractIdentity(t *testing.T) {
	const base = "package ops\ntype Node struct { Next *Node; Value int };type Alias = Node\n"
	var fingerprint string
	for i, text := range []string{
		"asm op bump(r []Node){version 1;cost 8;write r.Value;read r.Next;limit r,4}",
		"asm op bump(data []Alias){read data.Next;limit data,2+2;cost 1<<3;write data.Value;version 1}",
		"asm op bump(r []Node){version 1;cost 8;read r.Value;read r.Next;limit r,4}",
	} {
		p := parser.ParseSource("example", "ops.mgo", base+text)
		if source.HasErrors(p.Diagnostics) {
			t.Fatal(p.Diagnostics)
		}
		info := Check(p.Program).Info
		if len(info.Diagnostics) != 0 {
			t.Fatal(info.Diagnostics)
		}
		got := info.Instructions["example#bump"].Fingerprint
		if got == "" || i == 1 && got != fingerprint || i == 2 && got == fingerprint {
			t.Fatalf("contract %d: %s vs %s", i, got, fingerprint)
		}
		fingerprint = got
	}
}
