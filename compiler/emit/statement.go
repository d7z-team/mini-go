package emit

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func (e *packageEmitter) lowerFunction(function *hir.Function, symbols *ir.FunctionSymbols) (ir.MicroCode, error) {
	l := slotLowerer{packageEmitter: e, symbols: symbols, locals: make(map[string]types.TypeRef, len(function.Locals)), upvalues: make(map[string]types.TypeRef, len(function.Upvalues))}
	for _, local := range function.Locals {
		l.locals[local.ID] = local.Type
	}
	for _, upvalue := range function.Upvalues {
		l.upvalues[upvalue.ID] = upvalue.Type
	}
	for _, statement := range closeExitedMapIterators(function.Body) {
		if err := l.sourceStatement(statement, nil); err != nil {
			return ir.MicroCode{}, fmt.Errorf("%s: %w", function.ID, err)
		}
	}
	for _, branch := range l.branches {
		target, ok := l.labelPCs[branch.label]
		if !ok {
			return ir.MicroCode{}, fmt.Errorf("branch target %q not found", branch.label)
		}
		switch branch.op {
		case ir.OpJump, ir.OpJumpIf:
			l.code.Descriptors.Jump[branch.descriptor].Target = target
		case ir.OpTypeDispatch:
			p := &l.code.Descriptors.TypeDispatch[branch.descriptor]
			if branch.caseIndex < 0 {
				p.DefaultTarget = target
			} else {
				p.Cases[branch.caseIndex].Target = target
			}
		case ir.OpSwitchValue:
			p := &l.code.Descriptors.SwitchValue[branch.descriptor]
			if branch.caseIndex < 0 {
				p.Default = target
			} else {
				p.Cases[branch.caseIndex].Target = target
			}
		}
	}
	return l.code, l.err
}

func (l *slotLowerer) sourceStatement(stmt hir.Statement, yielded *[]ir.Operand) error {
	lower := func() error {
		if stmt.Kind == hir.StmtYield && yielded != nil {
			values, err := l.expressions(stmt.Results)
			*yielded = values
			return err
		}
		return l.statement(stmt)
	}
	if l.symbols == nil {
		return lower()
	}
	start := len(l.code.Instructions)
	oldID, oldPoints := l.inlineID, l.inlinePoints
	defer func() { l.inlineID, l.inlinePoints = oldID, oldPoints }()
	owner := l.artifact.Module.Path
	id := 0
	for _, site := range stmt.Inline {
		// Even a generated call with no source position enters the callee's module.
		caller := owner
		owner = site.Module
		if site.Call.Line <= 0 {
			continue
		}
		call := lowerLocation(site.Call)
		if caller != l.artifact.Module.Path {
			call.Module = caller
		}
		key := ir.InlineSite{LocalPrefix: site.LocalPrefix, Parent: id, Function: site.Function, Module: site.Module, Call: call}
		if l.siteIDs == nil {
			l.siteIDs = make(map[ir.InlineSite]int)
		}
		id = l.siteIDs[key]
		if id == 0 {
			l.symbols.InlineSites = append(l.symbols.InlineSites, key)
			id = len(l.symbols.InlineSites)
			l.siteIDs[key] = id
		}
	}
	points := make([]ir.Location, len(stmt.SourcePoints))
	for i, p := range stmt.SourcePoints {
		points[i] = lowerLocation(p)
		if owner != l.artifact.Module.Path {
			points[i].Module = owner
		}
	}
	if len(stmt.Inline) > 0 {
		l.inlineID, l.inlinePoints = id, points
		if id != 0 && len(points) == 0 && oldID == id {
			l.inlinePoints = oldPoints
		}
	}
	if err := lower(); err != nil {
		return err
	}
	if start == len(l.code.Instructions) {
		if stmt.Kind == hir.StmtLabel && len(points) > 0 {
			l.symbols.Locations = append(l.symbols.Locations, ir.InstructionSymbol{PC: start, Points: points, Inline: id})
		}
		return nil
	}
	if len(stmt.Inline) == 0 && len(points) > 0 {
		l.symbols.Locations = append(l.symbols.Locations, ir.InstructionSymbol{PC: start, Points: points})
	}
	if stmt.Scope != 0 {
		addScopeRange(l.symbols, stmt.Scope, start, len(l.code.Instructions))
	}
	return nil
}

// branch consumes a predicate directly. Logical subexpressions retain source
// order and short circuit without materializing join values or boolean copies.
func (l *slotLowerer) branch(condition hir.Expression, target string, when bool) error {
	for condition.Kind == hir.ExprUnary && condition.Operator == "!" && condition.Operand != nil {
		condition, when = *condition.Operand, !when
	}
	if condition.Kind == hir.ExprBinary && condition.Left != nil && condition.Right != nil {
		switch condition.Operator {
		case "&&", "||":
			if (condition.Operator == "||") == when {
				if err := l.branch(*condition.Left, target, when); err != nil {
					return err
				}
				return l.branch(*condition.Right, target, when)
			}
			l.labels++
			end := "slot.branch.end." + strconv.Itoa(l.labels)
			if err := l.branch(*condition.Left, end, !when); err != nil {
				return err
			}
			if err := l.branch(*condition.Right, target, when); err != nil {
				return err
			}
			l.markLabel(end)
			return nil
		}
	}
	inputs, err := l.expression(condition)
	if err != nil {
		return err
	}
	l.jump(ir.OpJumpIf, target, !when, inputs)
	return nil
}

func (l *slotLowerer) statement(stmt hir.Statement) error {
	var op ir.Opcode
	var payload ir.Payload
	var children []hir.Expression
	switch stmt.Kind {
	case hir.StmtExpr:
		_, err := l.expression(stmt.Expr)
		return err
	case hir.StmtReturn:
		if len(stmt.Results) == 1 {
			condition := stmt.Results[0]
			if condition.Kind == hir.ExprBinary && (condition.Operator == "&&" || condition.Operator == "||") &&
				condition.Left != nil && condition.Right != nil && condition.Type.Kind != types.Named {
				l.labels++
				short := "slot.return.short." + strconv.Itoa(l.labels)
				when := condition.Operator == "||"
				if err := l.branch(*condition.Left, short, when); err != nil {
					return err
				}
				if err := l.statement(hir.Statement{Kind: hir.StmtReturn, Results: []hir.Expression{*condition.Right}}); err != nil {
					return err
				}
				l.markLabel(short)
				value := []byte("false")
				if when {
					value = []byte("true")
				}
				return l.statement(hir.Statement{Kind: hir.StmtReturn, Results: []hir.Expression{{Kind: hir.ExprLiteral, Type: types.Builtin(types.PrimitiveBool), Value: constant.Scalar(string(value))}}})
			}
		}
		op, payload, children = ir.OpReturn, ir.ReturnPayload{ResultCount: totalExpressionResults(stmt.Results)}, stmt.Results
	case hir.StmtTailCallDirect:
		if stmt.Expr.Kind != hir.ExprCallDirect {
			return errors.New("tail call requires direct call")
		}
		op, children = ir.OpTailCallDirect, stmt.Expr.Args
		payload = ir.CallPayload{ModulePath: stmt.Expr.ModulePath, Function: stmt.Expr.Function, ArgCount: totalExpressionResults(children), ResultCount: stmt.Expr.ResultCount}
	case hir.StmtStoreLocal:
		op, payload, children = ir.OpStoreLocal, ir.LocalPayload{Local: stmt.Local, Rebind: stmt.Rebind}, []hir.Expression{stmt.Expr}
	case hir.StmtStoreUpvalue:
		op, payload, children = ir.OpStoreUpvalue, ir.UpvaluePayload{Upvalue: stmt.Upvalue}, []hir.Expression{stmt.Expr}
	case hir.StmtStoreGlobal:
		op, payload, children = ir.OpStoreGlobal, ir.GlobalPayload{Global: stmt.Global}, []hir.Expression{stmt.Expr}
	case hir.StmtStoreResults, hir.StmtStoreValues:
		children = stmt.Values
		if stmt.Kind == hir.StmtStoreResults {
			children = []hir.Expression{stmt.Expr}
		}
		inputs, err := l.expressions(children)
		if err != nil {
			return err
		}
		if len(inputs) != len(stmt.Targets) {
			return errors.New("assignment arity mismatch")
		}
		// Inputs already capture all right-hand values. Commit destinations in
		// source order, including repeated names in a parallel assignment.
		for i, target := range stmt.Targets {
			switch target.Kind {
			case "local":
				l.emit(ir.OpStoreLocal, ir.LocalPayload{Local: target.Local, Rebind: target.Rebind}, inputs[i:i+1])
			case "upvalue":
				l.emit(ir.OpStoreUpvalue, ir.UpvaluePayload{Upvalue: target.Upvalue}, inputs[i:i+1])
			case "global":
				l.emit(ir.OpStoreGlobal, ir.GlobalPayload{Global: target.Global}, inputs[i:i+1])
			case "discard":
			default:
				return fmt.Errorf("unknown assignment target %q", target.Kind)
			}
		}
		return nil
	case hir.StmtStoreIndex:
		op, children = ir.OpStoreIndex, []hir.Expression{stmt.Object, stmt.Index, stmt.Expr}
	case hir.StmtStoreField:
		op, payload, children = ir.OpStoreField, ir.FieldPayload{Field: stmt.Field}, []hir.Expression{stmt.Object, stmt.Expr}
	case hir.StmtStoreIndirect:
		op, children = ir.OpStoreIndirect, []hir.Expression{stmt.Object, stmt.Expr}
	case hir.StmtChanSend:
		op, children = ir.OpWaitableSend, []hir.Expression{stmt.Object, stmt.Expr}
	case hir.StmtSpawn:
		op, payload = ir.OpSpawn, ir.CallPayload{ArgCount: totalExpressionResults(stmt.Args)}
		children = append([]hir.Expression{stmt.Expr}, stmt.Args...)
	case hir.StmtPanic:
		op, children = ir.OpPanic, []hir.Expression{stmt.Expr}
	case hir.StmtDefer:
		op, children = ir.OpDeferPush, []hir.Expression{stmt.Expr}
		if stmt.Object.Kind != "" {
			op, children = ir.OpDeferPushTo, []hir.Expression{stmt.Object, stmt.Expr}
		}
	case hir.StmtDeferGroup:
		op, children = ir.OpDeferGroup, []hir.Expression{stmt.Expr}
	case hir.StmtJumpIf:
		return l.branch(stmt.Expr, stmt.Label, !stmt.BranchNegated)
	case hir.StmtJump:
		l.jump(ir.OpJump, stmt.Label, false, nil)
		return l.err
	case hir.StmtLabel:
		l.markLabel(stmt.Label)
		return l.err
	case hir.StmtInitModule:
		op, payload = ir.OpInitModule, ir.InitModulePayload{ModulePath: stmt.Module}
	case hir.StmtMapIterInit, hir.StmtMapIterClose:
		op, payload = ir.OpMapIterClose, ir.LocalPayload{Local: stmt.Local}
		if stmt.Kind == hir.StmtMapIterInit {
			op, children = ir.OpMapIterInit, []hir.Expression{stmt.Expr}
		}
	case hir.StmtSelect:
		cases := make([]ir.SelectCase, len(stmt.SelectCases))
		for i, selected := range stmt.SelectCases {
			cases[i] = ir.SelectCase{Channel: selected.Channel, Send: selected.Send, Value: selected.Value, OK: selected.OK}
		}
		op, payload = ir.OpSelect, ir.SelectPayload{Index: stmt.Local, Default: stmt.SelectDefault, Cases: cases}
	case hir.StmtTypeDispatch:
		cases := make([]ir.TypeCase, len(stmt.TypeCases))
		for i, match := range stmt.TypeCases {
			cases[i] = ir.TypeCase{Type: match.Type, Binding: match.Binding, Original: match.Original}
		}
		descriptor := uint32(len(l.code.Descriptors.TypeDispatch))
		l.branches = append(l.branches, branchTarget{op: ir.OpTypeDispatch, descriptor: descriptor, caseIndex: -1, label: stmt.Label})
		for i, match := range stmt.TypeCases {
			l.branches = append(l.branches, branchTarget{op: ir.OpTypeDispatch, descriptor: descriptor, caseIndex: i, label: match.Label})
		}
		op, payload = ir.OpTypeDispatch, ir.TypeDispatchPayload{Subject: stmt.Local, DefaultLocal: stmt.DefaultLocal, Cases: cases}
	case hir.StmtSwitchValue:
		inputs, err := l.expression(stmt.Expr)
		if err != nil {
			return err
		}
		descriptor := uint32(len(l.code.Descriptors.SwitchValue))
		p := ir.SwitchValuePayload{Type: stmt.Expr.Type, Cases: make([]ir.ValueCase, len(stmt.ValueCases))}
		l.branches = append(l.branches, branchTarget{op: ir.OpSwitchValue, descriptor: descriptor, caseIndex: -1, label: stmt.Label})
		for i, match := range stmt.ValueCases {
			value, err := l.expression(match.Value)
			if err != nil {
				return err
			}
			if len(value) != 1 || value[0].Kind != ir.OperandConstant {
				return errors.New("switch case must be constant")
			}
			p.Cases[i].Constant = l.artifact.Constants[value[0].Index].ID
			l.branches = append(l.branches, branchTarget{op: ir.OpSwitchValue, descriptor: descriptor, caseIndex: i, label: match.Label})
		}
		l.emit(ir.OpSwitchValue, p, inputs)
		return l.err
	default:
		return fmt.Errorf("unsupported statement %q", stmt.Kind)
	}
	inputs, err := l.expressions(children)
	if err != nil {
		return err
	}
	l.emit(op, payload, inputs)
	return nil
}

func addScopeRange(symbols *ir.FunctionSymbols, scopeID, start, end int) {
	for scopeID != 0 {
		index := -1
		for i := range symbols.Scopes {
			if symbols.Scopes[i].ID == scopeID {
				index = i
				break
			}
		}
		if index < 0 {
			return
		}
		ranges := symbols.Scopes[index].Ranges
		if len(ranges) != 0 && ranges[len(ranges)-1].End == start {
			ranges[len(ranges)-1].End = end
			symbols.Scopes[index].Ranges = ranges
		} else {
			symbols.Scopes[index].Ranges = append(symbols.Scopes[index].Ranges, ir.PCRange{Start: start, End: end})
		}
		scopeID = symbols.Scopes[index].Parent
	}
}

func lowerLocation(loc hir.Location) ir.Location {
	return ir.Location{File: loc.File, Line: loc.Line, Column: loc.Column}
}
