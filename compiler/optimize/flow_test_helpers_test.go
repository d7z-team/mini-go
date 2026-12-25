package optimize

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/lower"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
)

func lowerTestSource(t *testing.T, source string) hir.Program {
	t.Helper()
	parsed := parser.ParseSource("test", "main.mgo", source)
	if len(parsed.Diagnostics) != 0 {
		t.Fatal(parsed.Diagnostics)
	}
	program, diagnostics := lower.Lower(semantic.Check(parsed.Program), lower.Options{})
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	return program
}

func propagateLocalValues(body []hir.Statement, table *types.TypeTable) []hir.Statement {
	function := hir.Function{Body: body}
	facts := functionFacts{function: &function}
	facts.propagateLocalValues(table)
	return function.Body
}
