package semantic

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/parser"
)

func TestMethodExpressionReceiverSets(t *testing.T) {
	for _, test := range []struct {
		expression string
		valid      bool
	}{
		{"T.Value", true},
		{"(*T).Value", true},
		{"(*T).Change", true},
		{"T.Change", false},
		{"(*Box).Change", true},
		{"Box.Change", false},
		{"Box.Value", true},
		{"Hides.Value", false},
		{"Outer.Value", false},
		{"(*Outer).Value", true},
		{"Indirect.Value", true},
	} {
		t.Run(test.expression, func(t *testing.T) {
			parsed := parser.ParseSource("example", "method.mgo", `package example
type T struct { N int }
func (t T) Value() int { return t.N }
func (t *T) Change() {}
type Box struct { T }
type Hides struct { T; Value int }
type Near struct {}
func (*Near) Value() int { return 2 }
type Outer struct { Box; Near }
type Indirect struct { *Near }
var F = `+test.expression)
			checked := WithOptions(parsed.Program, AnalyzeOptions{})
			if test.valid {
				decls := parsed.Program.Files[0].Decls
				selected := checked.Info.Selections[decls[len(decls)-1].Var.Values[0].NodeID]
				if len(checked.Info.Diagnostics) != 0 || selected.Kind != SelectionMethodExpression || len(selected.Signature.Params) == 0 ||
					!checked.Info.Relations.Identical(selected.Signature.Params[0].Type, selected.Receiver).OK {
					t.Fatalf("method expression: %+v, diagnostics: %v", selected, checked.Info.Diagnostics)
				}
			} else {
				for _, diag := range checked.Info.Diagnostics {
					if diag.Code == "semantic.method_expression.method" {
						return
					}
				}
				t.Fatalf("expected method set diagnostic: %v", checked.Info.Diagnostics)
			}
		})
	}
}
