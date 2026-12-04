package optimize

import (
	"slices"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

type scalarExpressionKey struct {
	kind           hir.ExpressionKind
	typ            types.TypeRef
	name, operator string
	real, imag     string
	left, right    uint32
}

// Number only bounded, nontrapping expressions over private locals. Reusing an
// exact floating expression does not reassociate it or change rounding order.
func scalarExpressionNumber(expression hir.Expression, table *types.TypeTable, protected map[string]struct{}, numbers map[scalarExpressionKey]uint32, reads *[]string, remaining *int) (uint32, bool) {
	*remaining--
	if *remaining < 0 {
		return 0, false
	}
	primitive, scalar := types.View(table, expression.Type).Primitive()
	if !scalar || primitive == types.PrimitiveString || primitive > types.PrimitiveComplex128 {
		return 0, false
	}
	key := scalarExpressionKey{kind: expression.Kind, typ: expression.Type, operator: expression.Operator}
	switch expression.Kind {
	case hir.ExprLiteral:
		if expression.Value == nil {
			return 0, false
		}
		key.name = expression.Value.Text
		key.real, key.imag = expression.Value.Real, expression.Value.Imag
	case hir.ExprConst:
		key.name = expression.ConstantID
	case hir.ExprZero:
	case hir.ExprLocal:
		if _, escaped := protected[expression.Local]; escaped {
			return 0, false
		}
		key.name = expression.Local
		*reads = append(*reads, expression.Local)
	case hir.ExprLen, hir.ExprCap:
		if expression.Operand == nil || expression.Operand.Kind != hir.ExprLocal {
			return 0, false
		}
		operand := *expression.Operand
		if _, escaped := protected[operand.Local]; escaped {
			return 0, false
		}
		view := types.View(table, operand.Type)
		primitive, _ := view.Primitive()
		if view.Shape() != types.Array && view.Shape() != types.Slice && (primitive != types.PrimitiveString || expression.Kind == hir.ExprCap) {
			return 0, false
		}
		key.name = operand.Local
		*reads = append(*reads, operand.Local)
	case hir.ExprUnary:
		if expression.Operator != "+" && expression.Operator != "-" && expression.Operator != "!" && expression.Operator != "^" || expression.Operand == nil {
			return 0, false
		}
		var ok bool
		key.left, ok = scalarExpressionNumber(*expression.Operand, table, protected, numbers, reads, remaining)
		if !ok {
			return 0, false
		}
	case hir.ExprBinary:
		if expression.Left == nil || expression.Right == nil {
			return 0, false
		}
		switch expression.Operator {
		case "+", "-", "*", "&", "|", "^", "&^", "==", "!=", "<", "<=", ">", ">=", "&&", "||":
		case "/", "%":
			divisor, safe := integerExpressionRange(*expression.Right, table, 16)
			if !safe || divisor.minimum <= 0 && divisor.maximum >= 0 {
				return 0, false
			}
		default:
			return 0, false
		}
		var ok bool
		key.left, ok = scalarExpressionNumber(*expression.Left, table, protected, numbers, reads, remaining)
		if !ok {
			return 0, false
		}
		key.right, ok = scalarExpressionNumber(*expression.Right, table, protected, numbers, reads, remaining)
		if !ok {
			return 0, false
		}
	default:
		return 0, false
	}
	if number, found := numbers[key]; found {
		return number, true
	}
	number := uint32(len(numbers) + 1)
	numbers[key] = number
	return number, true
}

func (facts *functionFacts) reuseFunctionValues(table *types.TypeTable) {
	function := facts.function
	if function.Assembly || len(function.Body) == 0 {
		return
	}
	body := function.Body
	cfg := facts.controlFlow()
	changed := false
	protected := cfg.protected
	localNames := make(map[string]struct{}, len(function.Locals))
	for _, local := range function.Locals {
		localNames[local.ID] = struct{}{}
	}
	numbers := make(map[scalarExpressionKey]uint32)
	// Canonical single-entry loops have a fallthrough preheader. Hoist only
	// operations that cannot trap, allocate or observe externally mutable data.
	ends := make(map[int]int)
	for pc, successors := range cfg.successors {
		for _, header := range successors {
			if header > 0 && header <= pc && body[header].Kind == hir.StmtLabel {
				ends[header] = max(ends[header], pc)
			}
		}
	}
	headers := make([]int, 0, len(ends))
	for header := range ends {
		headers = append(headers, header)
	}
	slices.Sort(headers)
	insertions := make(map[int][]hir.Statement)
	serial := 0
	for _, header := range headers {
		preheader := body[header-1]
		if preheader.Kind == hir.StmtJump || preheader.Kind == hir.StmtJumpIf ||
			preheader.Kind == hir.StmtSelect || preheader.Kind == hir.StmtTypeDispatch || preheader.Kind == hir.StmtSwitchValue {
			continue
		}
		end := ends[header]
		written := make(map[string]struct{})
		valid := true
		for pc := header; pc <= end; pc++ {
			for _, predecessor := range cfg.predecessors[pc] {
				if (predecessor < header || predecessor > end) && (pc != header || predecessor != header-1) {
					valid = false
				}
			}
			statement := &body[pc]
			if statement.Kind == hir.StmtSelect || statement.Kind == hir.StmtTypeDispatch {
				valid = false
			}
			if statement.Kind == hir.StmtStoreLocal {
				written[statement.Local] = struct{}{}
			}
			for _, target := range statement.Targets {
				if target.Kind == "local" {
					written[target.Local] = struct{}{}
				}
			}
		}
		if !valid {
			continue
		}
		invariants := make(map[uint32]string)
		var hoist func(*hir.Expression)
		hoist = func(expression *hir.Expression) {
			if len(insertions[header]) >= 16 {
				return
			}
			var reads []string
			budget := 16
			number, safe := scalarExpressionNumber(*expression, table, protected, numbers, &reads, &budget)
			for _, local := range reads {
				if _, changed := written[local]; changed {
					safe = false
				}
			}
			if safe && len(reads) != 0 && expression.Kind != hir.ExprLocal {
				local := invariants[number]
				if local == "" {
					for local == "" {
						serial++
						candidate := ".opt.invariant." + strconv.Itoa(serial)
						if _, exists := localNames[candidate]; !exists {
							local = candidate
						}
					}
					localNames[local], invariants[number] = struct{}{}, local
					function.Locals = append(function.Locals, hir.Local{ID: local, Type: expression.Type, Generated: true})
					insertions[header] = append(insertions[header], hir.Statement{Kind: hir.StmtStoreLocal, Local: local, Expr: cloneExpression(*expression)})
				}
				*expression = hir.Expression{Kind: hir.ExprLocal, Local: local, Type: expression.Type}
				changed = true
				return
			}
			if expression.Kind == hir.ExprUnary || expression.Kind == hir.ExprBinary {
				for child := range expressionChildren(expression) {
					hoist(child)
				}
			}
		}
		for pc := header; pc <= end; pc++ {
			for expression := range statementExpressions(&body[pc]) {
				hoist(expression)
			}
		}
	}
	if len(insertions) != 0 {
		out := make([]hir.Statement, 0, len(body)+serial)
		for pc, statement := range body {
			out = append(out, insertions[pc]...)
			out = append(out, statement)
		}
		body = out
		function.Body = body
		facts.invalidate()
		cfg = facts.controlFlow()
	}
	type availableValue struct {
		local string
		reads []string
	}
	available := make(map[uint32]availableValue)
	var replace func(*hir.Expression)
	replace = func(expression *hir.Expression) {
		var reads []string
		budget := 16
		if number, ok := scalarExpressionNumber(*expression, table, protected, numbers, &reads, &budget); ok {
			if value, found := available[number]; found {
				*expression = hir.Expression{Kind: hir.ExprLocal, Type: expression.Type, Local: value.local}
				changed = true
				return
			}
		}
		if expression.Kind == hir.ExprUnary || expression.Kind == hir.ExprBinary {
			for child := range expressionChildren(expression) {
				replace(child)
			}
		}
	}
	for pc := range body {
		statement := &body[pc]
		if statement.Kind == hir.StmtLabel || statement.Kind == hir.StmtSelect || statement.Kind == hir.StmtTypeDispatch || len(cfg.predecessors[pc]) > 1 {
			clear(available)
		}
		type storedValue struct {
			local      string
			expression hir.Expression
		}
		var stored []storedValue
		switch statement.Kind {
		case hir.StmtStoreLocal:
			stored = append(stored, storedValue{statement.Local, cloneExpression(statement.Expr)})
		case hir.StmtStoreResults:
			if len(statement.Targets) == 1 && statement.Targets[0].Kind == "local" {
				stored = append(stored, storedValue{statement.Targets[0].Local, cloneExpression(statement.Expr)})
			}
		case hir.StmtStoreValues:
			if len(statement.Targets) == len(statement.Values) {
				for index, target := range statement.Targets {
					if target.Kind == "local" {
						stored = append(stored, storedValue{target.Local, cloneExpression(statement.Values[index])})
					}
				}
			}
		}
		for expression := range statementExpressions(statement) {
			replace(expression)
		}
		written := make(map[string]struct{})
		if statement.Kind == hir.StmtStoreLocal {
			written[statement.Local] = struct{}{}
		}
		for _, target := range statement.Targets {
			if target.Kind == "local" {
				written[target.Local] = struct{}{}
			}
		}
		for number, value := range available {
			_, invalid := written[value.local]
			for _, local := range value.reads {
				if _, changed := written[local]; changed {
					invalid = true
				}
			}
			if invalid {
				delete(available, number)
			}
		}
		lastStore := make(map[string]int, len(stored))
		for index, store := range stored {
			lastStore[store.local] = index
		}
		for index, store := range stored {
			if lastStore[store.local] != index {
				continue
			}
			var reads []string
			budget := 16
			number, safe := scalarExpressionNumber(store.expression, table, protected, numbers, &reads, &budget)
			if _, escaped := protected[store.local]; escaped {
				safe = false
			}
			for _, local := range reads {
				if _, changed := written[local]; changed {
					safe = false
				}
			}
			if safe && len(available) < 256 {
				available[number] = availableValue{store.local, reads}
			}
		}
		if len(cfg.successors[pc]) != 1 || cfg.successors[pc][0] != pc+1 {
			clear(available)
		}
	}
	function.Body = body
	if changed {
		facts.invalidate()
	}
}
