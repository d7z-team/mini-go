package semantic

import (
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (a *analyzer) trackLocal(id ObjectID, name ast.Identifier) {
	if name.ID == 0 || name.Text == "_" {
		return
	}
	a.localIndex[id] = len(a.localNames)
	a.localNames = append(a.localNames, name)
}

// A plain assignment writes the identifier but reads the operands of an
// index or selector. Compound assignments also read the destination.
func (a *analyzer) analyzeWriteTarget(expr *ast.Expression, scope ScopeID) {
	if expr == nil {
		return
	}
	a.writeTarget = expr.NodeID
	a.analyzeExpr(expr, scope)
	a.writeTarget = 0
}

func (a *analyzer) analyzeBlock(block *ast.BlockStmt, parent ScopeID, child bool) {
	if block == nil || block.NodeID == 0 {
		return
	}
	scope := parent
	if child {
		scope = a.newScope(ScopeBlock, block.NodeID, parent)
	} else {
		a.info.NodeScopes[block.NodeID] = scope
	}
	for i := range block.Stmts {
		a.analyzeStmt(&block.Stmts[i], scope)
	}
}

func (a *analyzer) analyzeStmt(stmt *ast.Statement, scope ScopeID) {
	if stmt.Kind == ast.StmtRange {
		a.analyzeRangeStmt(stmt, scope)
		return
	}
	if stmt.Init != nil {
		scope = a.newScope(ScopeBlock, stmt.NodeID, scope)
		a.analyzeStmt(stmt.Init, scope)
	}
	a.info.NodeScopes[stmt.NodeID] = scope
	for i := range stmt.Decls {
		a.analyzeDecl(&stmt.Decls[i], scope, true)
	}
	if stmt.Expr != nil {
		a.analyzeExpr(stmt.Expr, scope)
		if stmt.Kind == ast.StmtExpr || stmt.Kind == ast.StmtDefer || stmt.Kind == ast.StmtGo {
			a.validateExpressionStatement(*stmt.Expr)
		}
	}
	for i := range stmt.Left {
		if stmt.Kind == ast.StmtAssign && stmt.Op == ":=" && stmt.Left[i].Kind == ast.ExprIdent {
			continue
		}
		if stmt.Kind == ast.StmtAssign && stmt.Op == "=" {
			a.analyzeWriteTarget(&stmt.Left[i], scope)
		} else {
			a.analyzeExpr(&stmt.Left[i], scope)
		}
	}
	for i := range stmt.Right {
		a.analyzeExpr(&stmt.Right[i], scope)
		if stmt.Kind == ast.StmtAssign && a.info.Exprs[stmt.Right[i].NodeID].Mode == ExprNoValue {
			a.addDiagnostic("semantic.assignment.no_value", "assignment expression produces no value", stmt.Right[i].Span)
		}
	}
	if stmt.Kind == ast.StmtAssign && stmt.Op != ":=" {
		for _, target := range stmt.Left {
			info, ok := a.info.Exprs[target.NodeID]
			if ok && info.Type.Valid() && !info.Category.Assignable() {
				a.addDiagnostic("semantic.assign.target", "assignment target is not assignable", target.Span)
			}
		}
	}
	if operator, ok := compoundAssignmentOperator(stmt.Op); ok && len(stmt.Left) == 1 && len(stmt.Right) == 1 {
		left := a.info.Exprs[stmt.Left[0].NodeID]
		right := a.info.Exprs[stmt.Right[0].NodeID]
		expression := ast.Expression{NodeID: stmt.NodeID, Kind: ast.ExprBinary, Operator: operator, Left: &stmt.Left[0], Right: &stmt.Right[0], Span: stmt.Span}
		if left.Type.Valid() && right.Type.Valid() && !a.nativeBinaryAllowed(&expression, left, right, operator) {
			if result, found := a.resolveOperator(stmt.NodeID, operator, left, right, stmt.Span); found && result.Type.Valid() &&
				!a.info.Relations.Assignable(result.Type, left.Type).OK {
				a.addDiagnostic("semantic.operator.assignment", "operator result is not assignable to the compound assignment target", stmt.Span)
			}
		}
	}
	if stmt.Kind == ast.StmtSend {
		a.validateSend(stmt)
	}
	if stmt.Kind == ast.StmtAssign && stmt.Op == ":=" {
		a.validateShortDeclaration(stmt.Left, scope)
		inferredTypes := a.assignmentExpressionTypes(stmt.Right, len(stmt.Left))
		for i := range stmt.Left {
			expr := &stmt.Left[i]
			if expr.Kind == ast.ExprIdent {
				if id, exists := a.info.Scopes[scope].Objects[expr.Name]; exists {
					a.info.Uses[expr.NodeID] = id
					object := a.info.Objects[id]
					a.info.Exprs[expr.NodeID] = ExprInfo{Type: object.Type, Mode: ExprValue, Object: id, Category: ValueAddressable}
				} else {
					typ := types.TypeRef{}
					if i < len(inferredTypes) {
						typ = inferredTypes[i]
					}
					a.declare(scope, ObjectVar, expr.Name, expr.NodeID, typ, true, false)
					if object, ok := a.info.Lookup(scope, expr.Name); ok {
						a.trackLocal(object.ID, expr.NameID)
						a.info.Exprs[expr.NodeID] = ExprInfo{Type: typ, Mode: ExprValue, Object: object.ID, Category: ValueAddressable}
					}
				}
			}
		}
	}
	if stmt.Kind == ast.StmtAssign && (stmt.Op == "=" || stmt.Op == ":=") {
		targets := make([]types.TypeRef, len(stmt.Left))
		for i, expr := range stmt.Left {
			if expr.Name != "_" {
				targets[i] = a.info.Exprs[expr.NodeID].Type
			}
		}
		a.validateAssignments(stmt.Right, targets)
	}
	if stmt.Kind == ast.StmtLabel {
		if stmt.Body.NodeID != 0 {
			a.info.NodeScopes[stmt.Body.NodeID] = scope
		}
		for i := range stmt.Body.Stmts {
			a.analyzeStmt(&stmt.Body.Stmts[i], scope)
		}
	} else {
		a.analyzeBlock(&stmt.Body, scope, true)
	}
	if stmt.Cond != nil {
		a.analyzeExpr(stmt.Cond, scope)
		condition := a.info.Exprs[stmt.Cond.NodeID]
		switch {
		case condition.Mode == ExprNoValue:
			a.addDiagnostic("semantic.condition.no_value", "condition expression produces no value", stmt.Cond.Span)
		case len(condition.Results) > 1:
			a.addDiagnostic("semantic.condition.arity", "condition requires a single value", stmt.Cond.Span)
		case condition.Mode == ExprType || a.info.TypeExact(condition.Type) && !primitiveIs(a.info.Relations.View(condition.Type), types.PrimitiveBool):
			a.addDiagnostic("semantic.condition.type", "condition must be boolean", stmt.Cond.Span)
		case condition.Type.Kind == types.TypeParameter && a.typeParameterInScope(condition.Type, stmt.Cond.NodeID) &&
			!a.deferTypeParameterCheck(condition.Type) && !a.typeParameterUnaryAllowed(condition.Type, "!"):
			a.addDiagnostic("semantic.condition.type", "condition must be boolean", stmt.Cond.Span)
		}
	}
	if stmt.Post != nil {
		a.analyzeStmt(stmt.Post, scope)
	}
	if stmt.Else != nil {
		a.analyzeStmt(stmt.Else, scope)
	}
	if stmt.Key != nil {
		a.analyzeExpr(stmt.Key, scope)
	}
	if stmt.Value != nil {
		a.analyzeExpr(stmt.Value, scope)
	}
	if stmt.Range != nil {
		a.analyzeExpr(stmt.Range, scope)
	}
	a.analyzeCaseClauses(stmt, scope)
	for i := range stmt.Results {
		a.analyzeExpr(&stmt.Results[i], scope)
	}
	if stmt.Kind == ast.StmtReturn {
		a.validateReturn(stmt, scope)
	}
}

func (a *analyzer) validateReturn(stmt *ast.Statement, scope ScopeID) {
	if len(stmt.Results) == 0 {
		for _, field := range a.resultFields {
			if field.Name == "" {
				a.addDiagnostic("hirgen.return.bare", "bare return requires named results", stmt.Span)
				return
			}
			if object, ok := a.info.Lookup(scope, field.Name); ok && object.Node != field.NodeID {
				a.addDiagnostic("hirgen.return.named_shadow", "named result "+field.Name+" is shadowed at bare return", stmt.Span)
			}
		}
		return
	}
	count := len(stmt.Results)
	for i := range stmt.Results {
		expr := &stmt.Results[i]
		info := a.info.Exprs[expr.NodeID]
		switch info.Mode {
		case ExprNoValue:
			a.addDiagnostic("semantic.return.no_value", "return expression produces no value", expr.Span)
		case ExprMultiValue:
			count += len(info.Results) - 1
			if len(stmt.Results) != 1 {
				a.addDiagnostic("hirgen.return.results", "multi-valued call must be the only return expression", expr.Span)
			}
		default:
			// A generic call may only acquire its signature during specialization.
			if expr.Kind == ast.ExprCall && !info.Type.Valid() && len(stmt.Results) == 1 {
				return
			}
		}
	}
	if count != len(a.resultTypes) {
		a.addDiagnostic("hirgen.return.results", "return result count does not match function results", stmt.Span)
		return
	}
	a.validateAssignments(stmt.Results, a.resultTypes)
}

func compoundAssignmentOperator(operator string) (string, bool) {
	switch operator {
	case "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", "&^=":
		return operator[:len(operator)-1], true
	default:
		return "", false
	}
}

func (a *analyzer) analyzeRangeStmt(stmt *ast.Statement, parent ScopeID) {
	scope := a.newScope(ScopeBlock, stmt.NodeID, parent)
	a.info.NodeScopes[stmt.NodeID] = scope
	if stmt.Range == nil {
		a.analyzeBlock(&stmt.Body, scope, true)
		return
	}
	a.analyzeExpr(stmt.Range, scope)
	operand := a.info.Exprs[stmt.Range.NodeID]
	rangeType := operand.Type
	if stmt.Op == "=" {
		a.analyzeWriteTarget(stmt.Key, scope)
		a.analyzeWriteTarget(stmt.Value, scope)
	}
	keyType, valueType := a.rangeTypes(stmt, rangeType)
	if types.IsIntegerType(a.info.TypeTable, rangeType) && operand.Untyped {
		if stmt.Op == "=" && stmt.Key != nil && stmt.Key.Name != "_" {
			keyType = a.info.Exprs[stmt.Key.NodeID].Type
			if keyType.Valid() && !types.IsIntegerType(a.info.TypeTable, keyType) {
				a.addDiagnostic("semantic.range.integer.target", "untyped integer range requires an integer target", stmt.Key.Span)
			}
		}
		a.validateConstantTarget(*stmt.Range, keyType, false)
	}
	switch stmt.Op {
	case ":=":
		var left []ast.Expression
		if stmt.Key != nil {
			left = append(left, *stmt.Key)
		}
		if stmt.Value != nil {
			left = append(left, *stmt.Value)
		}
		a.validateShortDeclaration(left, scope)
		a.declareRangeTarget(stmt.Key, keyType, scope)
		a.declareRangeTarget(stmt.Value, valueType, scope)
	case "=":
		iterationTypes := [2]types.TypeRef{keyType, valueType}
		for i, target := range []*ast.Expression{stmt.Key, stmt.Value} {
			if target != nil && target.Name != "_" {
				info := a.info.Exprs[target.NodeID]
				if info.Type.Valid() && !info.Category.Assignable() {
					a.addDiagnostic("semantic.assign.target", "range target is not assignable", target.Span)
				} else if !a.assignmentAllowed(iterationTypes[i], info.Type, target.NodeID) {
					a.addDiagnostic("semantic.range.assign", "iteration value is not assignable to range target", target.Span)
				}
			}
		}
	}
	a.analyzeBlock(&stmt.Body, scope, true)
}

func (a *analyzer) declareRangeTarget(expr *ast.Expression, typ types.TypeRef, scope ScopeID) {
	if expr == nil || expr.Kind != ast.ExprIdent {
		return
	}
	a.info.NodeScopes[expr.NodeID] = scope
	a.declare(scope, ObjectVar, expr.Name, expr.NodeID, typ, true, false)
	if object, ok := a.info.Lookup(scope, expr.Name); ok && object.Scope == scope {
		a.trackLocal(object.ID, expr.NameID)
		a.info.Exprs[expr.NodeID] = ExprInfo{
			Type: typ, Mode: ExprValue, Object: object.ID,
			Category: ValueAddressable,
		}
	}
}

func (a *analyzer) rangeTypes(stmt *ast.Statement, ref types.TypeRef) (types.TypeRef, types.TypeRef) {
	core := ref
	if ref.Kind == types.TypeParameter {
		terms, ok := a.typeParameterTerms(ref)
		if !ok || len(terms) == 0 {
			if a.typeParameterInScope(ref, stmt.Range.NodeID) && !a.deferTypeParameterCheck(ref) {
				a.addDiagnostic("semantic.generic.range_constraint", "type parameter constraint has no common range type", stmt.Range.Span)
			}
			return types.TypeRef{}, types.TypeRef{}
		}
		core = terms[0]
		first := a.info.Relations.View(core)
		for _, term := range terms[1:] {
			current := a.info.Relations.View(term)
			if firstDir, firstElem, channel := first.Waitable(); channel {
				direction, elem, ok := current.Waitable()
				if ok && firstDir != types.ChannelSend && direction != types.ChannelSend && a.info.Relations.Identical(firstElem, elem).OK {
					continue
				}
			} else if a.info.Relations.UnderlyingIdentical(core, term).OK {
				continue
			}
			a.addDiagnostic("semantic.generic.range_constraint", "type parameter constraint has no common range type", stmt.Range.Span)
			return types.TypeRef{}, types.TypeRef{}
		}
	}
	view := a.info.Relations.View(core)
	if direction, elem, ok := view.Waitable(); ok {
		if direction == types.ChannelSend {
			a.addDiagnostic("semantic.range.channel.direction", "cannot range over a send-only channel", stmt.Range.Span)
		}
		if stmt.Value != nil {
			a.addDiagnostic("hirgen.range.chan.targets", "channel range accepts at most one iteration variable", stmt.Value.Span)
		}
		return elem, types.TypeRef{}
	}
	if types.IsIntegerType(a.info.TypeTable, core) {
		if stmt.Value != nil {
			a.addDiagnostic("hirgen.range.integer.targets", "integer range accepts at most one iteration variable", stmt.Value.Span)
		}
		return ref, types.TypeRef{}
	}
	if primitive, ok := view.Primitive(); ok && primitive == types.PrimitiveString {
		return types.Builtin(types.PrimitiveInt), types.Builtin(types.PrimitiveInt32)
	}
	if key, elem, ok := a.indexTypes(core); ok {
		return key, elem
	}
	if signature, ok := view.Function(); ok {
		if signature.Variadic || len(signature.Params) != 1 || len(signature.Results) != 0 {
			a.addDiagnostic("hirgen.range.func.signature", "invalid range iterator signature", stmt.Range.Span)
			return types.TypeRef{}, types.TypeRef{}
		}
		yield, ok := a.info.Relations.View(signature.Params[0].Type).Function()
		if !ok || yield.Variadic || len(yield.Params) > 2 || len(yield.Results) != 1 ||
			!a.info.Relations.Identical(yield.Results[0], types.Builtin(types.PrimitiveBool)).OK {
			a.addDiagnostic("hirgen.range.func.signature", "invalid range yield signature", stmt.Range.Span)
			return types.TypeRef{}, types.TypeRef{}
		}
		if len(yield.Params) == 0 && stmt.Key != nil || len(yield.Params) < 2 && stmt.Value != nil {
			a.addDiagnostic("hirgen.range.func.targets", "range function target count exceeds yielded value count", stmt.Span)
		}
		var values [2]types.TypeRef
		for i, param := range yield.Params {
			values[i] = param.Type
		}
		return values[0], values[1]
	}
	if a.info.TypeExact(core) {
		a.addDiagnostic("hirgen.range.type", "cannot range over this value", stmt.Range.Span)
	}
	return types.TypeRef{}, types.TypeRef{}
}

func (a *analyzer) validateExpressionStatement(expr ast.Expression) {
	if expr.Kind == ast.ExprConvert {
		a.addDiagnostic("semantic.statement.conversion", "conversion cannot be used as an expression statement", expr.Span)
		return
	}
	if expr.Kind == ast.ExprReceive || expr.Kind == ast.ExprAssembly || expr.Kind == ast.ExprInstruction {
		return
	}
	if expr.Kind != ast.ExprCall || expr.Callee == nil {
		a.addDiagnostic("semantic.statement.expression", "expression statement must be a function call or receive operation", expr.Span)
		return
	}
	call := a.info.Calls[expr.NodeID]
	if call.Kind == CallLayout {
		a.addDiagnostic("semantic.statement.builtin_value", "result of layout query must be used", expr.Span)
		return
	}
	if call.Kind == CallConversion {
		a.addDiagnostic("semantic.statement.conversion", "conversion cannot be used as an expression statement", expr.Span)
		return
	}
	if call.Kind != CallBuiltin {
		return
	}
	object, ok := a.info.Object(call.Callee)
	if !ok {
		return
	}
	switch object.Name {
	case "append", "cap", "complex", "imag", "len", "make", "max", "min", "new", "real":
		a.addDiagnostic("semantic.statement.builtin_value", "result of "+object.Name+" must be used", expr.Span)
	}
}
