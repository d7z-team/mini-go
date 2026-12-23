package language

import (
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
)

type InlayHint struct {
	Position  Position
	Label     string
	Parameter bool
}

// InlayHints limits type hints to inferred declarations and argument names
// to calls with a known source declaration.
func (e *Engine) InlayHints(uri DocumentURI, r Range) []InlayHint {
	d, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	pkg := e.snapshot.packages[e.snapshot.analysisModule(d)]
	info := pkg.Checked.Info
	if info == nil {
		return nil
	}
	var hints []InlayHint
	add := func(off int, label string, param bool) {
		p, err := d.Index.Position(off)
		if err == nil && !positionLess(p, r.Start) && positionLess(p, r.End) {
			hints = append(hints, InlayHint{Position: p, Label: label, Parameter: param})
		}
	}
	for _, occ := range e.snapshot.occurrences[uri] {
		if occ.Role != ast.NameDefinition || occ.Name.Text == "_" || info.Objects[occ.Object].Kind != check.ObjectVar {
			continue
		}
		end := occ.Name.Span.End.Offset
		if end > len(d.Text) || !strings.HasPrefix(strings.TrimLeft(d.Text[end:], " \t"), ":=") {
			continue
		}
		if t := typeLabel(info, occ.Type); t != "" {
			add(end, ": "+t, false)
		}
	}
	ast.WalkExpressions(&pkg.Checked.Program, func(call *ast.Expression) {
		if call.Kind != ast.ExprCall || call.Callee == nil || call.Span.Start.File != d.Identity.Path || len(call.Args) == 0 {
			return
		}
		occ := e.snapshot.calleeOccurrence(uri, call.Callee)
		decl, _ := e.functionDecl(occ.Key)
		if decl == nil {
			return
		}
		for i, arg := range call.Args {
			if i >= len(decl.Params) {
				break
			}
			name := decl.Params[i].Name
			a, b := arg.Span.Start.Offset, arg.Span.End.Offset
			if name != "" && name != "_" && a >= 0 && b >= a && b <= len(d.Text) && d.Text[a:b] != name {
				add(a, name+": ", true)
			}
		}
	})
	sort.Slice(hints, func(i, j int) bool { return positionLess(hints[i].Position, hints[j].Position) })
	return hints
}
