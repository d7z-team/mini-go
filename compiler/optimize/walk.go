package optimize

import (
	"iter"

	"github.com/d7z-team/mini-go/compiler/hir"
)

func visitPreorder(e *hir.Expression, enter func(*hir.Expression) bool) {
	walkExpression(e, enter, nil)
}

func visitPostorder(e *hir.Expression, leave func(*hir.Expression)) {
	walkExpression(e, nil, leave)
}

// A false enter result skips the subtree, including nested block statements.
func walkExpression(e *hir.Expression, enter func(*hir.Expression) bool, leave func(*hir.Expression)) {
	if enter != nil && !enter(e) {
		return
	}
	for child := range expressionChildren(e) {
		walkExpression(child, enter, leave)
	}
	for i := range e.Statements {
		for child := range statementExpressions(&e.Statements[i]) {
			walkExpression(child, enter, leave)
		}
	}
	if leave != nil {
		leave(e)
	}
}

func expressionChildren(e *hir.Expression) iter.Seq[*hir.Expression] {
	return func(yield func(*hir.Expression) bool) {
		for _, child := range [...]*hir.Expression{e.Left, e.Right, e.Operand, e.Bind, e.Body, e.Size, e.Index, e.Start, e.End, e.Max} {
			if child != nil && !yield(child) {
				return
			}
		}
		for _, list := range [...][]hir.Expression{e.Args, e.Elements} {
			for i := range list {
				if !yield(&list[i]) {
					return
				}
			}
		}
		for i := range e.Entries {
			if !yield(&e.Entries[i].Key) || !yield(&e.Entries[i].Value) {
				return
			}
		}
		for i := range e.Fields {
			if !yield(&e.Fields[i].Value) {
				return
			}
		}
	}
}

func statementExpressions(s *hir.Statement) iter.Seq[*hir.Expression] {
	return func(yield func(*hir.Expression) bool) {
		for i := range s.ValueCases {
			if !yield(&s.ValueCases[i].Value) {
				return
			}
		}
		for _, e := range [...]*hir.Expression{&s.Expr, &s.Object, &s.Index} {
			if e.Kind != "" && !yield(e) {
				return
			}
		}
		for _, list := range [...][]hir.Expression{s.Results, s.Values, s.Args} {
			for i := range list {
				if !yield(&list[i]) {
					return
				}
			}
		}
	}
}
