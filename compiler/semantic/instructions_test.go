package semantic

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
)

func TestInstructionDeclarationDiagnostics(t *testing.T) {
	for _, tc := range []struct{ declaration, code string }{
		{"const count = 1;asm op count(x int) int", "semantic.asm.declaration"},
		{"asm op count(x int) (a, a int)", "semantic.scope.duplicate"},
		{"asm op count(x int) (x int)", "semantic.scope.duplicate"},
		{"asm op count() (...int)", "ast.func.result.variadic"},
		{"asm op count(x int);func F(){count(1)}", "semantic.asm.reference"},
	} {
		t.Run(tc.declaration, func(t *testing.T) {
			parsed := parser.ParseSource("example", "ops.mgo", "package ops\n"+tc.declaration)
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
		"asm op bump(r []Node)",
		"asm op bump(data []Alias)",
		"asm op bump(r []*Node)",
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
