package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) lowerSwitchWithLabel(stmt ast.Statement, scope *funcScope, userLabel string) ([]ir.Statement, bool) {
	if stmt.TypeSwitch || strings.TrimSpace(stmt.TypeSwitchName) != "" {
		return l.lowerTypeSwitchWithLabel(stmt, scope, userLabel)
	}
	switchScope := l.childScope(scope)
	endLabel := l.newLabel("switch.end")
	defaultLabel := endLabel
	caseLabels := make([]string, len(stmt.Cases))
	for i, clause := range stmt.Cases {
		caseLabels[i] = l.newLabel("switch.case")
		if clause.Default {
			defaultLabel = caseLabels[i]
		}
	}
	var out []ir.Statement
	if stmt.Init != nil {
		init, ok := l.lowerStatement(*stmt.Init, switchScope)
		if !ok {
			return nil, false
		}
		out = append(out, init...)
	}
	var tagRef *ir.Expression
	tagType := ""
	switchFact, hasSwitchFact := l.semanticSwitchFact(stmt)
	if stmt.Expr != nil {
		tagExpr, ok := l.lowerExpression(*stmt.Expr, switchScope)
		if !ok {
			return nil, false
		}
		if hirResultCount(tagExpr) != 1 {
			l.add("hirgen.switch.tag.result", "switch tag expression must produce exactly one result", stmt.Expr.Span)
			return nil, false
		}
		if hasSwitchFact && switchFact.Tag.Valid() {
			tagType = l.formatSemanticType(switchFact.Tag)
		} else {
			tagType = l.expressionType(*stmt.Expr, switchScope)
		}
		tagLocal := l.newSyntheticLocal(switchScope, "switch.tag", tagType)
		out = append(out, ir.Statement{Kind: ir.StmtStoreLocal, Local: tagLocal, Expr: tagExpr})
		tagRefExpr := ir.Expression{Kind: ir.ExprLocal, Local: tagLocal, Type: l.hirType(tagType)}
		tagRef = &tagRefExpr
	}
	if tagRef != nil {
		if strings.TrimSpace(tagType) == "" {
			l.add("hirgen.switch.tag.type", "switch tag expression has no type", stmt.Expr.Span)
			return nil, false
		}
	}
	var valueCases []ir.ValueCase
	constantDispatch := tagRef != nil
	if constantDispatch {
		primitive, ok := types.View(l.typeTable, l.hirType(tagType)).Primitive()
		constantDispatch = ok && (primitive >= types.PrimitiveInt && primitive <= types.PrimitiveUintptr || primitive == types.PrimitiveString)
	}
	if constantDispatch {
		for i, clause := range stmt.Cases {
			for _, value := range clause.Values {
				raw, sourceType, ok := l.constValue(value, switchScope)
				if !ok {
					constantDispatch = false
					break
				}
				converted, _, ok := l.convertConstValue(raw, sourceType, tagType)
				if !ok {
					constantDispatch = false
					break
				}
				valueCases = append(valueCases, ir.ValueCase{Label: caseLabels[i], Value: ir.Expression{Kind: ir.ExprLiteral, Type: l.hirType(tagType), Value: converted}})
			}
			if !constantDispatch {
				break
			}
		}
	}
	if constantDispatch {
		out = append(out, ir.Statement{Kind: ir.StmtSwitchValue, Expr: *tagRef, Label: defaultLabel, ValueCases: valueCases})
	} else {
		for i, clause := range stmt.Cases {
			if clause.Default {
				continue
			}
			for _, value := range clause.Values {
				cond, ok := l.lowerSwitchCaseCondition(tagRef, tagType, value, switchScope)
				if !ok {
					return nil, false
				}
				out = append(out, ir.Statement{Kind: ir.StmtJumpIf, Expr: cond, Label: caseLabels[i]})
			}
		}
		out = append(out, ir.Statement{Kind: ir.StmtJump, Label: defaultLabel})
	}
	for i, clause := range stmt.Cases {
		afterCase := l.newLabel("switch.after_case")
		out = append(out, ir.Statement{Kind: ir.StmtLabel, Label: caseLabels[i]})
		fallthroughLabel := ""
		if i+1 < len(caseLabels) {
			fallthroughLabel = caseLabels[i+1]
		}
		body, ok := l.lowerBranchBody(clause.Body, switchScope, branchTarget{userLabel: userLabel, breakLabel: endLabel, fallthroughLabel: fallthroughLabel})
		if !ok {
			return nil, false
		}
		out = append(out, body...)
		out = append(out,
			ir.Statement{Kind: ir.StmtLabel, Label: afterCase},
			ir.Statement{Kind: ir.StmtJump, Label: endLabel},
		)
	}
	out = append(out, ir.Statement{Kind: ir.StmtLabel, Label: endLabel})
	return out, true
}

func (l *lowerer) lowerSwitchCaseCondition(tag *ir.Expression, tagType string, value ast.Expression, scope *funcScope) (ir.Expression, bool) {
	valueType := l.expressionType(value, scope)
	interfaceCase := !l.semantic.IsNil(value) && l.isInterfaceValueType(valueType)
	if tag == nil && !interfaceCase {
		return l.lowerBoolOperand(value, scope)
	}
	if tag == nil {
		implicit := ir.Expression{Kind: ir.ExprLiteral, Type: l.hirType("Bool"), Value: constant.Scalar("true")}
		tag = &implicit
	}
	var right ir.Expression
	var ok bool
	if !interfaceCase && strings.TrimSpace(tagType) != "" {
		right, ok = l.lowerExpressionInType(value, tagType, scope)
	} else {
		right, ok = l.lowerExpression(value, scope)
	}
	if !ok {
		return ir.Expression{}, false
	}
	return ir.Expression{
		Kind:     ir.ExprBinary,
		Operator: "==",
		Left:     tag,
		Right:    &right,
	}, true
}

func (l *lowerer) lowerTypeSwitchWithLabel(stmt ast.Statement, scope *funcScope, userLabel string) ([]ir.Statement, bool) {
	if stmt.Expr == nil {
		l.add("hirgen.typeswitch.expr.missing", "type switch requires a subject expression", stmt.Span)
		return nil, false
	}
	switchFact, hasSwitchFact := l.semanticSwitchFact(stmt)
	if !hasSwitchFact || len(switchFact.Cases) != len(stmt.Cases) {
		l.add("hirgen.typeswitch.subject.type", "missing checked type switch", stmt.Span)
		return nil, false
	}
	subjectType := l.formatSemanticType(switchFact.Subject)
	if subjectType == "" {
		l.add("hirgen.typeswitch.subject.type", "type switch subject has no type", stmt.Expr.Span)
		return nil, false
	}
	switchScope := l.childScope(scope)
	endLabel := l.newLabel("typeswitch.end")
	defaultLabel := endLabel
	caseLabels := make([]string, len(stmt.Cases))
	caseScopes := make([]*funcScope, len(stmt.Cases))
	caseVars := make([]string, len(stmt.Cases))
	for i, clause := range stmt.Cases {
		caseLabels[i] = l.newLabel("typeswitch.case")
		caseScopes[i] = l.childScope(switchScope)
		if clause.Default {
			defaultLabel = caseLabels[i]
		}
		if name := strings.TrimSpace(stmt.TypeSwitchName); name != "" {
			varType := l.formatSemanticType(switchFact.Cases[i].Binding)
			local := l.newSyntheticLocal(caseScopes[i], "typeswitch."+name, varType)
			caseScopes[i].locals[name] = local
			caseScopes[i].localTypes[name] = l.hirType(varType)
			caseVars[i] = local
		}
	}
	var out []ir.Statement
	if stmt.Init != nil {
		init, ok := l.lowerStatement(*stmt.Init, switchScope)
		if !ok {
			return nil, false
		}
		out = append(out, init...)
	}
	subject, ok := l.lowerExpression(*stmt.Expr, switchScope)
	if !ok {
		return nil, false
	}
	if hirResultCount(subject) != 1 {
		l.add("hirgen.typeswitch.subject.result", "type switch subject must produce exactly one result", stmt.Expr.Span)
		return nil, false
	}
	subjectLocal := l.newSyntheticLocal(switchScope, "typeswitch.subject", subjectType)
	out = append(out, ir.Statement{Kind: ir.StmtStoreLocal, Local: subjectLocal, Expr: subject})
	dispatch := ir.Statement{Kind: ir.StmtTypeDispatch, Local: subjectLocal, Label: defaultLabel}
	for i, clause := range stmt.Cases {
		if clause.Default {
			dispatch.DefaultLocal = caseVars[i]
			continue
		}
		resolved := switchFact.Cases[i]
		if resolved.Nil {
			dispatch.TypeCases = append(dispatch.TypeCases, ir.TypeCase{Label: caseLabels[i], Binding: caseVars[i], Original: true})
		}
		for _, typ := range resolved.Types {
			targetType := l.formatSemanticType(typ)
			if strings.TrimSpace(targetType) == "" {
				l.add("hirgen.typeswitch.case.type", "type switch case requires a concrete type", clause.Span)
				return nil, false
			}
			dispatch.TypeCases = append(dispatch.TypeCases, ir.TypeCase{
				Type: l.hirType(targetType), Label: caseLabels[i], Binding: caseVars[i],
				Original: resolved.Nil || len(resolved.Types) != 1,
			})
		}
	}
	out = append(out, dispatch)
	for i, clause := range stmt.Cases {
		out = append(out, ir.Statement{Kind: ir.StmtLabel, Label: caseLabels[i]})
		body, ok := l.lowerBranchBody(clause.Body, caseScopes[i], branchTarget{userLabel: userLabel, breakLabel: endLabel})
		if !ok {
			return nil, false
		}
		out = append(out, body...)
		out = append(out, ir.Statement{Kind: ir.StmtJump, Label: endLabel})
	}
	out = append(out, ir.Statement{Kind: ir.StmtLabel, Label: endLabel})
	return out, true
}
