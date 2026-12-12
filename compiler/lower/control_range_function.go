package lower

import (
	"fmt"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	ir "github.com/d7z-team/mini-go/compiler/hir"
)

const (
	rangeYieldReady = iota
	rangeYieldRunning
	rangeYieldStopped
	rangeYieldExhausted
)

const rangeReturnTransfer = 1

func (l *lowerer) lowerFunctionRange(stmt ast.Statement, scope *funcScope, iterator ir.Expression, userLabel string) ([]ir.Statement, bool) {
	iteratorType := l.expressionType(*stmt.Range, scope)
	signature, ok := l.semantic.Relations.View(l.semantic.Exprs[stmt.Range.NodeID].Type).Function()
	if !ok || len(signature.Params) != 1 {
		l.add("hirgen.range.func.signature", "missing checked iterator signature", stmt.Range.Span)
		return nil, false
	}
	yieldType := l.formatSemanticType(signature.Params[0].Type)
	yieldSignature, ok := l.semantic.Relations.View(signature.Params[0].Type).Function()
	if !ok {
		l.add("hirgen.range.func.signature", "missing checked yield signature", stmt.Range.Span)
		return nil, false
	}
	values := l.signatureParamTypes(yieldSignature)
	rangeScope := l.childScope(scope)
	integer := func(value int) ir.Expression {
		return ir.Expression{Kind: ir.ExprLiteral, Type: l.hirType("Int"), Value: constant.Scalar(strconv.Itoa(value))}
	}
	iteratorRef := ir.Expression{Kind: ir.ExprLocal, Type: l.hirType(iteratorType), Local: l.newSyntheticLocal(rangeScope, "range.iterator", iteratorType)}
	state := ir.Expression{Kind: ir.ExprLocal, Type: l.hirType("Int"), Local: l.newSyntheticLocal(rangeScope, "range.state", "Int")}
	transfer := ir.Expression{Kind: ir.ExprLocal, Type: l.hirType("Int"), Local: l.newSyntheticLocal(rangeScope, "range.transfer", "Int")}
	context := &rangeFunctionReturnContext{
		expectedReturns: rangeScope.expectedReturns,
		resultTypes:     rangeScope.resultTypes,
		stopLabel:       l.newLabel("range.yield.stop"),
	}
	parent := scope.rangeReturn
	if parent != nil {
		context.expectedReturns = parent.expectedReturns
		context.resultTypes = parent.resultTypes
		context.deferGroup = parent.deferGroup
	}
	var returnValues []ir.Expression
	for i, typ := range context.resultTypes {
		var ref ir.Expression
		switch {
		case parent != nil:
			ref = ir.Expression{Kind: ir.ExprUpvalue, Upvalue: parent.resultTargets[i].Upvalue, Type: typ}
		case len(rangeScope.namedResults) != 0:
			ref = rangeScope.namedResults[i]
			ref.Type = typ
		default:
			ref = ir.Expression{Kind: ir.ExprLocal, Local: l.newSyntheticLocal(rangeScope, "range.result", l.typeRefString(typ)), Type: typ}
		}
		returnValues = append(returnValues, ref)
	}

	out := []ir.Statement{
		{Kind: ir.StmtStoreLocal, Local: iteratorRef.Local, Expr: iterator},
		{Kind: ir.StmtStoreLocal, Local: state.Local, Rebind: true, Expr: integer(rangeYieldReady)},
		{Kind: ir.StmtStoreLocal, Local: transfer.Local, Rebind: true, Expr: integer(0)},
	}
	if context.deferGroup == "" && blockHasDefer(stmt.Body) {
		local := l.newSyntheticLocal(rangeScope, "range.defer.key", "Int")
		group := l.newSyntheticLocal(rangeScope, "range.defer", "Ptr<Int>")
		rangeScope.locals[group] = group
		rangeScope.localTypes[group] = l.hirType("Ptr<Int>")
		context.deferGroup = group
		out = append(out,
			ir.Statement{Kind: ir.StmtStoreLocal, Local: local, Rebind: true, Expr: integer(0)},
			ir.Statement{Kind: ir.StmtStoreLocal, Local: group, Expr: ir.Expression{Kind: ir.ExprAddressOf, Local: local, Type: l.hirType("Ptr<Int>")}},
			ir.Statement{Kind: ir.StmtDeferGroup, Expr: ir.Expression{Kind: ir.ExprLocal, Local: group, Type: l.hirType("Ptr<Int>")}},
		)
	}

	l.nextAnonFunc++
	fn := ir.Function{
		ID:        fmt.Sprintf("fn.range.yield.%d", l.nextAnonFunc),
		Name:      fmt.Sprintf("range.yield.%d", l.nextAnonFunc),
		Generated: true,
		Signature: l.hirSignature(signatureFromTypes(values, []string{"Bool"}), false),
	}
	yieldScope := newFuncScope(&fn, rangeScope)
	yieldScope.labelPrefix = rangeScope.labelPrefix
	yieldScope.rangeReturn = context
	capture := func(name string, ref ir.Expression) string {
		id := "up." + name
		target := ir.CaptureTarget{Kind: "local", Local: ref.Local}
		if ref.Kind == ir.ExprUpvalue {
			target = ir.CaptureTarget{Kind: "upvalue", Upvalue: ref.Upvalue}
		}
		fn.Upvalues = append(fn.Upvalues, ir.Upvalue{ID: id, Name: name, Type: ref.Type})
		yieldScope.captures[name] = target
		return id
	}
	stateUpvalue := capture("range.state", state)
	context.transferUpvalue = capture("range.transfer", transfer)
	for i, ref := range returnValues {
		upvalue := capture("range.result."+strconv.Itoa(i), ref)
		context.resultTargets = append(context.resultTargets, ir.StoreTarget{Kind: "upvalue", Upvalue: upvalue})
	}
	paramRefs := make([]ir.Expression, len(values))
	for i, typ := range values {
		local := l.newSyntheticLocal(&yieldScope, "yield.arg", typ)
		paramRefs[i] = ir.Expression{Kind: ir.ExprLocal, Local: local, Type: l.hirType(typ)}
	}
	var iterationTypes [2]string
	copy(iterationTypes[:], values)
	if !l.declareRangeShortTargets(stmt, iterationTypes[0], iterationTypes[1], &yieldScope) {
		return nil, false
	}
	stores, ok := l.lowerRangeTargets(stmt, paramRefs, &yieldScope)
	if !ok {
		return nil, false
	}
	continueLabel := l.newLabel("range.yield.continue")
	body, ok := l.lowerBranchBody(stmt.Body, &yieldScope, branchTarget{userLabel: userLabel, breakLabel: context.stopLabel, continueLabel: continueLabel})
	if !ok {
		return nil, false
	}

	// A nested yield's dispatcher can itself jump out of this callback. All
	// local targets are already known, including forward labels.
	localLabels := map[string]bool{continueLabel: true, context.stopLabel: true}
	for _, step := range body {
		if step.Kind == ir.StmtLabel {
			localLabels[step.Label] = true
		}
	}
	transfers := make(map[string]int)
	var outgoing []string
	var rewritten []ir.Statement
	for _, step := range body {
		if step.Kind != ir.StmtJump || localLabels[step.Label] {
			rewritten = append(rewritten, step)
			continue
		}
		code := transfers[step.Label]
		if code == 0 {
			outgoing = append(outgoing, step.Label)
			code = rangeReturnTransfer + len(outgoing)
			transfers[step.Label] = code
		}
		rewritten = append(rewritten, ir.Statement{Kind: ir.StmtStoreUpvalue, Upvalue: context.transferUpvalue, Expr: integer(code), SourcePoints: step.SourcePoints, Scope: step.Scope})
		step.Label = context.stopLabel
		step.SourcePoints = nil
		rewritten = append(rewritten, step)
	}

	activeLabel := l.newLabel("range.yield.active")
	stateRef := ir.Expression{Kind: ir.ExprUpvalue, Type: state.Type, Upvalue: stateUpvalue}
	yieldPanic := l.newLabel("range.yield.invalid")
	stoppedPanic := l.newLabel("range.yield.stopped")
	exhaustedPanic := l.newLabel("range.yield.exhausted")
	panicStatement := func(message string) ir.Statement {
		return ir.Statement{Kind: ir.StmtPanic, Expr: ir.Expression{Kind: ir.ExprLiteral, Type: l.hirType("String"), Value: constant.Scalar(strconv.Quote(message))}}
	}
	fn.Body = []ir.Statement{
		{Kind: ir.StmtSwitchValue, Expr: stateRef, Label: yieldPanic, ValueCases: []ir.ValueCase{
			{Value: integer(rangeYieldReady), Label: activeLabel},
			{Value: integer(rangeYieldStopped), Label: stoppedPanic},
			{Value: integer(rangeYieldExhausted), Label: exhaustedPanic},
		}},
		{Kind: ir.StmtLabel, Label: yieldPanic},
		panicStatement("range function continued iteration after loop body panic"),
		{Kind: ir.StmtLabel, Label: stoppedPanic},
		panicStatement("range function continued iteration after function for loop body returned false"),
		{Kind: ir.StmtLabel, Label: exhaustedPanic},
		panicStatement("range function continued iteration after whole loop exit"),
		{Kind: ir.StmtLabel, Label: activeLabel},
		{Kind: ir.StmtStoreUpvalue, Upvalue: stateUpvalue, Expr: integer(rangeYieldRunning)},
	}
	fn.Body = append(fn.Body, stores...)
	fn.Body = append(fn.Body, rewritten...)
	fn.Body = append(fn.Body,
		ir.Statement{Kind: ir.StmtLabel, Label: continueLabel},
		ir.Statement{Kind: ir.StmtStoreUpvalue, Upvalue: stateUpvalue, Expr: integer(rangeYieldReady)},
		ir.Statement{Kind: ir.StmtReturn, Results: []ir.Expression{{Kind: ir.ExprLiteral, Type: l.hirType("Bool"), Value: constant.Scalar("true")}}},
		ir.Statement{Kind: ir.StmtLabel, Label: context.stopLabel},
		ir.Statement{Kind: ir.StmtStoreUpvalue, Upvalue: stateUpvalue, Expr: integer(rangeYieldStopped)},
		ir.Statement{Kind: ir.StmtReturn, Results: []ir.Expression{{Kind: ir.ExprLiteral, Type: l.hirType("Bool"), Value: constant.Scalar("false")}}},
	)
	captures := make([]ir.CaptureTarget, 0, len(fn.Upvalues))
	for _, upvalue := range fn.Upvalues {
		captures = append(captures, yieldScope.captures[upvalue.Name])
	}
	l.extraFunctions = append(l.extraFunctions, fn)
	yield := ir.Expression{Kind: ir.ExprFunction, Function: fn.ID, Type: l.hirType(yieldType), Captures: captures}
	missingPanic := l.newLabel("range.missing.panic")
	dispatch := l.newLabel("range.dispatch")
	end := l.newLabel("range.end")
	running := integer(rangeYieldRunning)
	out = append(out,
		ir.Statement{Kind: ir.StmtExpr, Expr: ir.Expression{Kind: ir.ExprCallValue, Operand: &iteratorRef, Args: []ir.Expression{yield}}},
		ir.Statement{Kind: ir.StmtJumpIf, Label: missingPanic, Expr: ir.Expression{Kind: ir.ExprBinary, Operator: "==", Left: &state, Right: &running}},
		ir.Statement{Kind: ir.StmtStoreLocal, Local: state.Local, Expr: integer(rangeYieldExhausted)},
		ir.Statement{Kind: ir.StmtJump, Label: dispatch},
		ir.Statement{Kind: ir.StmtLabel, Label: missingPanic},
		panicStatement("range function recovered a loop body panic and did not resume panicking"),
		ir.Statement{Kind: ir.StmtLabel, Label: dispatch},
	)
	returnLabel := l.newLabel("range.return")
	cases := []ir.ValueCase{{Value: integer(rangeReturnTransfer), Label: returnLabel}}
	for i := range outgoing {
		cases = append(cases, ir.ValueCase{Value: integer(rangeReturnTransfer + i + 1), Label: l.newLabel("range.branch")})
	}
	out = append(out, ir.Statement{Kind: ir.StmtSwitchValue, Expr: transfer, Label: end, ValueCases: cases},
		ir.Statement{Kind: ir.StmtLabel, Label: returnLabel})
	if parent == nil {
		out = append(out, ir.Statement{Kind: ir.StmtReturn, Results: returnValues})
	} else {
		out = append(out, ir.Statement{Kind: ir.StmtStoreUpvalue, Upvalue: parent.transferUpvalue, Expr: integer(rangeReturnTransfer)},
			ir.Statement{Kind: ir.StmtJump, Label: parent.stopLabel})
	}
	for i, label := range outgoing {
		out = append(out, ir.Statement{Kind: ir.StmtLabel, Label: cases[i+1].Label}, ir.Statement{Kind: ir.StmtJump, Label: label})
	}
	return append(out, ir.Statement{Kind: ir.StmtLabel, Label: end}), true
}

func blockHasDefer(block ast.BlockStmt) bool {
	for _, stmt := range block.Stmts {
		if stmt.Kind == ast.StmtDefer || blockHasDefer(stmt.Body) {
			return true
		}
		if stmt.Else != nil && blockHasDefer(ast.BlockStmt{Stmts: []ast.Statement{*stmt.Else}}) {
			return true
		}
		for _, clause := range stmt.Cases {
			if blockHasDefer(clause.Body) {
				return true
			}
		}
	}
	return false
}
