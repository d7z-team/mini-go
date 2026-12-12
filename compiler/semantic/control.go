package semantic

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/types"
)

// Termination depends on lexical binding: only a call of the predeclared
// panic terminates a statement list.
func (a *analyzer) blockTerminates(block ast.BlockStmt) bool {
	for i := len(block.Stmts) - 1; i >= 0; i-- {
		if stmt := &block.Stmts[i]; stmt.Kind != ast.StmtEmpty {
			return a.statementTerminates(stmt, "")
		}
	}
	return false
}

func (a *analyzer) statementTerminates(stmt *ast.Statement, label string) bool {
	switch stmt.Kind {
	case ast.StmtReturn, ast.StmtPanic:
		return true
	case ast.StmtExpr:
		return a.info.IsBuiltinCall(stmt.Expr, "panic")
	case ast.StmtBranch:
		return stmt.Op == "goto" || stmt.Op == "fallthrough"
	case ast.StmtBlock:
		return a.blockTerminates(stmt.Body)
	case ast.StmtLabel:
		return len(stmt.Body.Stmts) == 1 && a.statementTerminates(&stmt.Body.Stmts[0], stmt.Label)
	case ast.StmtIf:
		return stmt.Else != nil && a.blockTerminates(stmt.Body) && a.statementTerminates(stmt.Else, "")
	case ast.StmtFor:
		return stmt.Cond == nil && !hasBreak(stmt.Body, label, true)
	case ast.StmtSwitch, ast.StmtSelect:
		exhaustive := stmt.Kind == ast.StmtSelect
		for i := range stmt.Cases {
			clause := &stmt.Cases[i]
			if !a.blockTerminates(clause.Body) || hasBreak(clause.Body, label, true) {
				return false
			}
			exhaustive = exhaustive || clause.Default
		}
		return exhaustive
	}
	return false
}

// Nested loops and switches consume unlabeled breaks. A labeled break
// may still exit the outer statement.
func hasBreak(block ast.BlockStmt, label string, unlabeled bool) bool {
	for i := range block.Stmts {
		for stmt := &block.Stmts[i]; stmt != nil; stmt = stmt.Else {
			switch stmt.Kind {
			case ast.StmtBranch:
				if stmt.Op == "break" && (unlabeled && stmt.Label == "" || label != "" && stmt.Label == label) {
					return true
				}
			case ast.StmtBlock, ast.StmtLabel, ast.StmtIf:
				if hasBreak(stmt.Body, label, unlabeled) {
					return true
				}
			case ast.StmtFor, ast.StmtRange:
				if label != "" && hasBreak(stmt.Body, label, false) {
					return true
				}
			case ast.StmtSwitch, ast.StmtSelect:
				if label != "" {
					for _, clause := range stmt.Cases {
						if hasBreak(clause.Body, label, false) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (a *analyzer) analyzeCaseClauses(stmt *ast.Statement, scope ScopeID) {
	if stmt.Kind != ast.StmtSwitch && stmt.Kind != ast.StmtSelect {
		return
	}
	var control SwitchInfo
	var seenTypes map[[32]byte][]types.TypeRef
	var seenValues map[switchConstant]bool
	var seenNil, seenDefault bool
	if stmt.Kind == ast.StmtSwitch {
		control.Kind = SwitchExpression
		control.Tag = types.Builtin(types.PrimitiveBool)
		if stmt.Expr != nil {
			control.Tag = a.info.Exprs[stmt.Expr.NodeID].Type
		}
		view := a.info.Relations.View(control.Tag)
		control.Comparable = view.Comparable()
		if stmt.TypeSwitch && stmt.Expr != nil {
			control.Kind = SwitchType
			control.Subject = control.Tag
			_, _, typeSet, isInterface := view.Interface()
			control.Interface = isInterface || control.Subject.Kind == types.Any
			control.TypeSet = typeSet
			if !control.Interface && (a.info.TypeExact(control.Subject) || control.Subject.Kind == types.TypeParameter) {
				a.addDiagnostic("hirgen.typeswitch.subject.interface", "type switch subject must have interface type", stmt.Expr.Span)
			} else if typeSet {
				a.addDiagnostic("hirgen.typeswitch.subject.constraint", "type switch subject cannot use a type-set interface", stmt.Expr.Span)
			}
		} else if stmt.Expr != nil {
			if a.info.IsNil(*stmt.Expr) {
				a.addDiagnostic("semantic.switch.nil", "cannot switch on untyped nil", stmt.Expr.Span)
			} else if a.info.TypeExact(control.Tag) && !control.Comparable && !view.Nilable() {
				a.addDiagnostic("hirgen.switch.tag.comparable", "switch tag cannot be compared", stmt.Expr.Span)
			}
		}
	}

	// A type guard declares a separate object per clause, but a read
	// in any clause uses the single source declaration.
	guardIndex := len(a.localNames)
	if stmt.TypeSwitch && stmt.TypeSwitchID.ID != 0 {
		a.localNames = append(a.localNames, stmt.TypeSwitchID)
	}
	for i := range stmt.Cases {
		clause := &stmt.Cases[i]
		clauseScope := a.newScope(ScopeClause, clause.NodeID, scope)
		caseInfo := SwitchCaseInfo{Node: clause.NodeID, Nil: clause.Nil, Default: clause.Default}
		if clause.Default {
			if seenDefault {
				code := "hirgen.switch.default.duplicate"
				if stmt.Kind == ast.StmtSelect {
					code = "hirgen.select.default.duplicate"
				} else if stmt.TypeSwitch {
					code = "hirgen.typeswitch.default.duplicate"
				}
				a.addDiagnostic(code, "multiple default clauses", clause.Span)
			}
			seenDefault = true
		}
		for j := range clause.Values {
			value := &clause.Values[j]
			a.analyzeExpr(value, clauseScope)
			if key, ok := a.checkSwitchValue(*value, control, clauseScope); ok {
				if seenValues == nil {
					seenValues = make(map[switchConstant]bool)
				}
				if seenValues[key] {
					a.addDiagnostic("hirgen.switch.case.duplicate", "switch contains duplicate constant case", value.Span)
				}
				seenValues[key] = true
			}
		}
		for j := range clause.Types {
			syntax := &clause.Types[j]
			if syntax.Kind == ast.TypeName && syntax.Name == "nil" {
				if object, ok := a.info.Lookup(clauseScope, syntax.Name); ok && object.Scope == a.info.Universe {
					if seenNil || caseInfo.Nil {
						a.addDiagnostic("hirgen.typeswitch.nil.duplicate", "type switch cannot contain duplicate nil cases", syntax.Span)
					}
					a.info.Uses[syntax.NodeID] = object.ID
					caseInfo.Nil = true
					continue
				}
			}
			a.analyzeType(syntax, clauseScope)
			typ := a.resolvedType(*syntax)
			if typ.Valid() && !stmt.TypeSwitchInstantiated {
				if seenTypes == nil {
					seenTypes = make(map[[32]byte][]types.TypeRef)
				}
				key := a.info.Relations.IdentityDigest(typ)
				for _, previous := range seenTypes[key] {
					if a.info.Relations.Identical(previous, typ).OK {
						a.addDiagnostic("hirgen.typeswitch.case.duplicate", "type switch contains duplicate case type", syntax.Span)
						break
					}
				}
				seenTypes[key] = append(seenTypes[key], typ)
			}
			caseInfo.Types = append(caseInfo.Types, typ)
			_, _, typeSet, isInterface := a.info.Relations.View(typ).Interface()
			allowed := typ.Valid() && control.Subject.Valid() &&
				(isInterface || typ.Kind == types.Any || a.info.Relations.Implements(typ, control.Subject).OK)
			caseInfo.Allowed = append(caseInfo.Allowed, allowed)
			caseInfo.TypeSets = append(caseInfo.TypeSets, typeSet)
			if typeSet {
				a.addDiagnostic("hirgen.typeswitch.case.constraint", "type switch case cannot use a type-set interface", syntax.Span)
			} else if !allowed && control.Interface && a.info.TypeExact(typ) && a.info.TypeExact(control.Subject) {
				a.addDiagnostic("hirgen.typeswitch.case.implements", fmt.Sprintf("type switch case %s does not implement %s",
					types.FormatWithTable(a.info.TypeTable, typ), types.FormatWithTable(a.info.TypeTable, control.Subject)), syntax.Span)
			}
		}
		seenNil = seenNil || caseInfo.Nil
		if stmt.TypeSwitch && strings.TrimSpace(stmt.TypeSwitchName) != "" {
			caseInfo.Binding = control.Subject
			if !caseInfo.Nil && !clause.Default && len(caseInfo.Types) == 1 {
				caseInfo.Binding = caseInfo.Types[0]
			}
			a.declare(clauseScope, ObjectVar, stmt.TypeSwitchName, clause.NodeID, caseInfo.Binding, true, false)
			if stmt.TypeSwitchID.ID != 0 {
				id := a.info.Scopes[clauseScope].Objects[stmt.TypeSwitchName]
				a.localIndex[id] = guardIndex
			}
		}
		if clause.Comm != nil {
			a.analyzeStmt(clause.Comm, clauseScope)
		}
		a.analyzeBlock(&clause.Body, clauseScope, false)
		control.Cases = append(control.Cases, caseInfo)
	}
	if control.Kind != SwitchInvalid {
		a.info.Switches[stmt.NodeID] = control
	}
}

type switchConstant struct {
	typ   [32]byte
	value string
}

// Expression switches compare each case against the tag. A nilable tag
// such as a slice is legal, but may only be compared with nil.
func (a *analyzer) checkSwitchValue(value ast.Expression, control SwitchInfo, scope ScopeID) (switchConstant, bool) {
	info := a.info.Exprs[value.NodeID]
	tag := control.Tag
	if _, _, typeSet, ok := a.info.Relations.View(info.Type).Interface(); !ok || typeSet ||
		a.info.IsNil(value) || !a.info.Relations.Assignable(tag, info.Type).OK {
		a.validateAssignments([]ast.Expression{value}, []types.TypeRef{tag})
	}
	if a.info.IsNil(value) {
		return switchConstant{}, false
	}
	if a.info.TypeExact(tag) && !control.Comparable || a.info.TypeExact(info.Type) && !a.info.Relations.Comparable(info.Type).OK {
		a.addDiagnostic("hirgen.switch.case.comparable", "case cannot be compared with switch tag", value.Span)
		return switchConstant{}, false
	}
	if info.Mode != ExprConstant {
		return switchConstant{}, false
	}
	// Go checks duplicates for numeric (except complex) and string
	// constants after conversion. Interface cases keep their dynamic type.
	raw, ok := a.evaluateConstantExpression(value, scope)
	if !ok {
		return switchConstant{}, false
	}
	typ := info.Type
	if info.Untyped {
		if _, primitive := a.info.Relations.View(tag).Primitive(); primitive {
			typ = tag
			raw, ok = a.convertConstant(raw, tag)
			if !ok {
				return switchConstant{}, false
			}
		}
	}
	if raw.Kind() != constant.Number && raw.Kind() != constant.StringValue {
		return switchConstant{}, false
	}
	raw = a.roundTypedConstant(raw, typ)
	return switchConstant{typ: a.info.Relations.IdentityDigest(typ), value: raw.Text}, true
}
