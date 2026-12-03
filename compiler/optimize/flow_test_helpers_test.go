package optimize

import (
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func propagateLocalValues(body []hir.Statement, table *types.TypeTable) []hir.Statement {
	function := hir.Function{Body: body}
	facts := functionFacts{function: &function}
	facts.propagateLocalValues(table)
	return function.Body
}
