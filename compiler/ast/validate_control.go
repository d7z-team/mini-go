package ast

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
)

// A label sees only declarations preceding it in its own block. Jumps
// from nested blocks can leave scopes, but cannot skip those declarations.
type branchScope struct {
	parent     *branchScope
	lastVarPos int
}

type branchLabelInfo struct {
	scope      *branchScope
	lastVarPos int
	targetKind StmtKind
	span       source.Span
	used       bool
}

type branchGotoInfo struct {
	label string
	scope *branchScope
	pos   int
	span  source.Span
}

type branchValidation struct {
	nextPos    int
	labels     map[string]branchLabelInfo
	labelOrder []string
	gotos      []branchGotoInfo
}

type branchControl struct {
	kind  StmtKind
	label string
}

type branchCaseContext struct {
	typeSwitch bool
	final      bool
}

func validateBranchTargets(block BlockStmt, add func(string, string, source.Span)) {
	state := branchValidation{labels: map[string]branchLabelInfo{}}
	state.collectBlock(block, &branchScope{}, add)
	for _, jump := range state.gotos {
		target, ok := state.labels[jump.label]
		if !ok {
			add("ast.branch.goto.label.unknown", "goto statement targets an undefined label", jump.span)
			continue
		}
		target.used = true
		state.labels[jump.label] = target
		scope := jump.scope
		for scope != nil && scope != target.scope {
			scope = scope.parent
		}
		if scope == nil {
			add("ast.branch.goto.scope", "goto statement cannot jump into a deeper block", jump.span)
		} else if jump.pos < target.lastVarPos {
			add("ast.branch.goto.decl", "goto statement jumps over a variable declaration", jump.span)
		}
	}
	state.validateControlFlow(block, nil, nil, add)
	for _, label := range state.labelOrder {
		info := state.labels[label]
		if info.used {
			continue
		}
		add("ast.stmt.label.unused", "label declared and not used: "+label, info.span)
	}
}

func (v *branchValidation) collectBlock(block BlockStmt, scope *branchScope, add func(string, string, source.Span)) {
	for _, stmt := range block.Stmts {
		pos := v.nextPos
		v.nextPos++
		switch stmt.Kind {
		case StmtLabel:
			label := strings.TrimSpace(stmt.Label)
			if label != "" && label != "_" {
				if _, exists := v.labels[label]; exists {
					add("ast.stmt.label.duplicate", "duplicate statement label", stmt.Span)
				} else {
					targetKind := StmtKind("")
					if len(stmt.Body.Stmts) == 1 {
						targetKind = stmt.Body.Stmts[0].Kind
					}
					v.labels[label] = branchLabelInfo{scope: scope, lastVarPos: scope.lastVarPos, targetKind: targetKind, span: stmt.Span}
					v.labelOrder = append(v.labelOrder, label)
				}
			}
			// A label does not introduce a lexical block. The parser wraps
			// its following statement in a block only to keep the AST uniform.
			v.collectBlock(stmt.Body, scope, add)
		case StmtBranch:
			if strings.TrimSpace(stmt.Op) == "goto" {
				label := strings.TrimSpace(stmt.Label)
				if label == "" {
					add("ast.branch.goto.label.missing", "goto statement requires a label", stmt.Span)
				} else {
					v.gotos = append(v.gotos, branchGotoInfo{label: label, scope: scope, pos: pos, span: stmt.Span})
				}
			}
		case StmtDecl:
			for _, decl := range stmt.Decls {
				if decl.Kind == DeclVar {
					scope.lastVarPos = pos
					break
				}
			}
		case StmtAssign:
			if strings.TrimSpace(stmt.Op) == ":=" {
				scope.lastVarPos = pos
			}
		case StmtIf, StmtFor, StmtRange, StmtBlock:
			inner := &branchScope{parent: scope}
			if stmt.Init != nil {
				v.collectBlock(BlockStmt{Stmts: []Statement{*stmt.Init}}, inner, add)
			}
			v.collectBlock(stmt.Body, inner, add)
			if stmt.Post != nil {
				v.collectBlock(BlockStmt{Stmts: []Statement{*stmt.Post}}, inner, add)
			}
			if stmt.Else != nil {
				v.collectBlock(BlockStmt{Stmts: []Statement{*stmt.Else}}, &branchScope{parent: scope}, add)
			}
		case StmtSwitch, StmtSelect:
			for _, clause := range stmt.Cases {
				inner := &branchScope{parent: scope}
				if clause.Comm != nil {
					v.collectBlock(BlockStmt{Stmts: []Statement{*clause.Comm}}, inner, add)
				}
				v.collectBlock(clause.Body, inner, add)
			}
		}
	}
}

func (v *branchValidation) validateControlFlow(block BlockStmt, controls []branchControl, caseContext *branchCaseContext, add func(string, string, source.Span)) {
	for index, stmt := range block.Stmts {
		last := caseContext != nil && index == len(block.Stmts)-1
		v.validateControlStatement(stmt, controls, caseContext, last, add)
	}
}

func (v *branchValidation) validateControlStatement(stmt Statement, controls []branchControl, caseContext *branchCaseContext, last bool, add func(string, string, source.Span)) {
	var label string
	for stmt.Kind == StmtLabel {
		if len(stmt.Body.Stmts) != 1 {
			v.validateControlFlow(stmt.Body, controls, nil, add)
			return
		}
		label = strings.TrimSpace(stmt.Label)
		stmt = stmt.Body.Stmts[0]
	}
	switch stmt.Kind {
	case StmtBranch:
		v.validateBranchStatement(stmt, controls, caseContext, last, add)
	case StmtBlock:
		v.validateControlFlow(stmt.Body, controls, nil, add)
	case StmtIf:
		if stmt.Init != nil {
			v.validateControlStatement(*stmt.Init, controls, nil, false, add)
		}
		v.validateControlFlow(stmt.Body, controls, nil, add)
		if stmt.Else != nil {
			v.validateControlStatement(*stmt.Else, controls, nil, false, add)
		}
	case StmtFor, StmtRange:
		if stmt.Init != nil {
			v.validateControlStatement(*stmt.Init, controls, nil, false, add)
		}
		v.validateControlFlow(stmt.Body, append(controls, branchControl{kind: stmt.Kind, label: label}), nil, add)
		if stmt.Post != nil {
			v.validateControlStatement(*stmt.Post, controls, nil, false, add)
		}
	case StmtSwitch, StmtSelect:
		controls = append(controls, branchControl{kind: stmt.Kind, label: label})
		for index, clause := range stmt.Cases {
			if clause.Comm != nil {
				v.validateControlStatement(*clause.Comm, controls, nil, false, add)
			}
			var context *branchCaseContext
			if stmt.Kind == StmtSwitch {
				context = &branchCaseContext{typeSwitch: stmt.TypeSwitch, final: index == len(stmt.Cases)-1}
			}
			v.validateControlFlow(clause.Body, controls, context, add)
		}
	}
}

func (v *branchValidation) validateBranchStatement(stmt Statement, controls []branchControl, caseContext *branchCaseContext, last bool, add func(string, string, source.Span)) {
	op := strings.TrimSpace(stmt.Op)
	label := strings.TrimSpace(stmt.Label)
	switch op {
	case "break", "continue":
		if label != "" {
			v.validateLabeledBranch(label, controls, op == "break", stmt.Span, add)
			return
		}
		if op == "break" {
			if len(controls) == 0 {
				add("ast.branch.break.outside", "break statement is not inside a loop, switch, or select", stmt.Span)
			}
			return
		}
		for _, control := range controls {
			if control.kind == StmtFor || control.kind == StmtRange {
				return
			}
		}
		add("ast.branch.continue.outside", "continue statement is not inside a loop", stmt.Span)
	case "fallthrough":
		if caseContext == nil {
			add("ast.branch.fallthrough.context", "fallthrough statement is not inside a switch case", stmt.Span)
		} else if caseContext.typeSwitch {
			add("ast.branch.fallthrough.typeswitch", "fallthrough is not allowed in a type switch", stmt.Span)
		} else if caseContext.final {
			add("ast.branch.fallthrough.final", "fallthrough cannot appear in the final switch case", stmt.Span)
		} else if !last {
			add("ast.branch.fallthrough.position", "fallthrough must be the final statement in a switch case", stmt.Span)
		}
	}
}

func (v *branchValidation) validateLabeledBranch(label string, controls []branchControl, breakTarget bool, span source.Span, add func(string, string, source.Span)) {
	info, exists := v.labels[label]
	if !exists {
		if breakTarget {
			add("ast.branch.break.label.unknown", "break statement targets an undefined label", span)
		} else {
			add("ast.branch.continue.label.unknown", "continue statement targets an undefined label", span)
		}
		return
	}
	info.used = true
	v.labels[label] = info
	if breakTarget && !isBreakableStatement(info.targetKind) {
		add("ast.branch.break.label.target", "break label does not target a breakable statement", span)
		return
	}
	if !breakTarget && info.targetKind != StmtFor && info.targetKind != StmtRange {
		add("ast.branch.continue.label.target", "continue label does not target a loop", span)
		return
	}
	for _, control := range controls {
		if control.label == label {
			return
		}
	}
	if breakTarget {
		add("ast.branch.break.label.scope", "break label does not target an enclosing control statement", span)
	} else {
		add("ast.branch.continue.label.scope", "continue label does not target an enclosing control statement", span)
	}
}

func isBreakableStatement(kind StmtKind) bool {
	switch kind {
	case StmtFor, StmtRange, StmtSwitch, StmtSelect:
		return true
	default:
		return false
	}
}
