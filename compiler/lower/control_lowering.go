package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	ir "github.com/d7z-team/mini-go/compiler/hir"
)

func (l *lowerer) lowerBranchBody(block ast.BlockStmt, scope *funcScope, target branchTarget) ([]ir.Statement, bool) {
	l.branches = append(l.branches, target)
	body, ok := l.lowerBlock(block, scope)
	l.branches = l.branches[:len(l.branches)-1]
	return body, ok
}

func (l *lowerer) lowerBranch(stmt ast.Statement, scope *funcScope) ([]ir.Statement, bool) {
	name := strings.TrimSpace(stmt.Label)
	var label string
	switch {
	case stmt.Op == "goto":
		if name == "" {
			l.add("hirgen.branch.goto.label", "goto statement requires a label", stmt.Span)
			return nil, false
		}
		label = scope.labelPrefix + userLabel(name)
	case len(l.branches) == 0:
		l.add("hirgen.branch.outside", "branch statement outside control flow", stmt.Span)
		return nil, false
	case stmt.Op == "fallthrough":
		label = l.branches[len(l.branches)-1].fallthroughLabel
		if label == "" || name != "" {
			l.add("hirgen.branch.fallthrough", "fallthrough statement has no target case", stmt.Span)
			return nil, false
		}
	case stmt.Op == "break" || stmt.Op == "continue":
		// An unlabeled continue skips nested switches and selects. A named
		// branch can only target the specified enclosing statement.
		for i := len(l.branches) - 1; i >= 0; i-- {
			target := &l.branches[i]
			if name != "" && name != target.userLabel {
				continue
			}
			if stmt.Op == "break" {
				label = target.breakLabel
				break
			}
			if target.continueLabel != "" {
				label = target.continueLabel
				break
			}
			if name != "" {
				l.add("hirgen.branch.continue.label", "continue label does not target a loop", stmt.Span)
				return nil, false
			}
		}
		if label == "" {
			if name != "" {
				l.add("hirgen.branch.label.unknown", "branch label does not target an enclosing control statement", stmt.Span)
			} else {
				l.add("hirgen.branch.continue", "continue statement outside loop", stmt.Span)
			}
			return nil, false
		}
	default:
		l.add("hirgen.branch.op", "unsupported branch statement", stmt.Span)
		return nil, false
	}
	return []ir.Statement{
		{Kind: ir.StmtJump, Label: label},
		{Kind: ir.StmtLabel, Label: l.newLabel("branch.after")},
	}, true
}

func (l *lowerer) lowerLabel(stmt ast.Statement, scope *funcScope) ([]ir.Statement, bool) {
	if stmt.Label == "_" {
		return l.lowerBlockInScope(stmt.Body, scope)
	}
	label := scope.labelPrefix + userLabel(stmt.Label)
	if label == "" {
		l.add("hirgen.label.missing", "labeled statement requires a label", stmt.Span)
		return nil, false
	}
	out := []ir.Statement{{Kind: ir.StmtLabel, Label: label}}
	if len(stmt.Body.Stmts) == 1 {
		nested := stmt.Body.Stmts[0]
		switch nested.Kind {
		case ast.StmtFor, ast.StmtRange, ast.StmtSwitch, ast.StmtSelect:
			control, ok := l.lowerControl(nested, scope, strings.TrimSpace(stmt.Label))
			if !ok {
				return nil, false
			}
			return append(out, control...), true
		}
	}
	body, ok := l.lowerBlockInScope(stmt.Body, scope)
	if !ok {
		return nil, false
	}
	return append(out, body...), true
}

func (l *lowerer) lowerControl(stmt ast.Statement, scope *funcScope, label string) ([]ir.Statement, bool) {
	switch stmt.Kind {
	case ast.StmtFor:
		return l.lowerForWithLabel(stmt, scope, label)
	case ast.StmtRange:
		return l.lowerRangeWithLabel(stmt, scope, label)
	case ast.StmtSwitch:
		return l.lowerSwitchWithLabel(stmt, scope, label)
	case ast.StmtSelect:
		return l.lowerSelectWithLabel(stmt, scope, label)
	default:
		l.add("hirgen.label.control", "label does not target a supported control statement", stmt.Span)
		return nil, false
	}
}
