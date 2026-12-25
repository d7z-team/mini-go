package optimize

import (
	"maps"
	"slices"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

// propagateLocalValues performs a forward, intersection data-flow pass over
// the function CFG. A fact survives a merge only when every predecessor agrees
// on the same value or reference. Writes kill the old fact before
// installing a fact for their right-hand side, and multi-assignment evaluates
// all right-hand sides against the incoming state first.
func (facts *functionFacts) propagateLocalValues(table *types.TypeTable) bool {
	body := facts.function.Body
	if len(body) == 0 {
		return false
	}
	cfg := facts.controlFlow()
	out := make([]map[string]*hir.Expression, len(cfg.blocks))
	changed := false

	// Each block owns its map. Predecessors share only immutable facts.
	// Rewrite after convergence so exhausting the work budget leaves HIR intact.
	runBlock := func(index int, rewrite bool) map[string]*hir.Expression {
		block := cfg.blocks[index]
		var state map[string]*hir.Expression
		if index != 0 && len(block.predecessors) != 0 {
			state = maps.Clone(out[block.predecessors[0]])
			for _, pred := range block.predecessors[1:] {
				for local, fact := range state {
					if !equalFact(out[pred][local], fact) {
						delete(state, local)
					}
				}
			}
		}
		if state == nil {
			state = make(map[string]*hir.Expression)
		}
		for pc := block.first; pc < block.end; pc++ {
			stmt := &body[pc]
			protected := cfg.protectionAt(pc)
			if len(protected.all) != 0 {
				for local, fact := range state {
					if protected.contains(local) || fact.Kind == hir.ExprLocal && protected.contains(fact.Local) {
						delete(state, local)
					}
				}
			}
			if rewrite && len(state) != 0 {
				for e := range statementExpressions(stmt) {
					if replaceKnownLocals(e, state, nil) {
						changed = true
					}
				}
			}
			transferFacts(stmt, state, protected, table)
		}
		return state
	}

	queue := []int{0}
	queued := make([]bool, len(cfg.blocks))
	queued[0] = true
	remaining := (len(body)*2 + 8) * max(len(cfg.locals), 1)
	for len(queue) != 0 {
		index := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		queued[index] = false
		block := cfg.blocks[index]
		remaining -= block.end - block.first
		if remaining < 0 {
			return false
		}
		state := runBlock(index, false)
		if out[index] != nil && maps.EqualFunc(out[index], state, equalFact) {
			continue
		}
		out[index] = state
		for _, next := range block.successors {
			if !queued[next] {
				queued[next] = true
				queue = append(queue, next)
			}
		}
	}
	for i, state := range out {
		if state != nil {
			runBlock(i, true)
		}
	}
	if changed {
		facts.invalidate()
	}
	return changed
}

func transferFacts(statement *hir.Statement, state map[string]*hir.Expression, protected localProtection, table *types.TypeTable) {
	if local, expr := singleLocalStore(statement); expr != nil {
		fact := knownValue(expr, state, table)
		written := map[string]bool{local: true}
		killWrittenFacts(state, written)
		if safeCopyFact(fact, local, protected, written) {
			state[local] = fact
		}
		return
	}
	switch statement.Kind {
	case hir.StmtStoreResults, hir.StmtStoreValues:
		written := make(map[string]bool, len(statement.Targets))
		values := make([]*hir.Expression, len(statement.Targets))
		for i, target := range statement.Targets {
			if target.Kind == "local" {
				written[target.Local] = true
				if len(statement.Values) == len(statement.Targets) {
					values[i] = knownValue(&statement.Values[i], state, table)
				}
			}
		}
		killWrittenFacts(state, written)
		for i, target := range statement.Targets {
			if target.Kind != "local" {
				continue
			}
			// A repeated destination takes the last value, even if it is unknown.
			if safeCopyFact(values[i], target.Local, protected, written) {
				state[target.Local] = values[i]
			} else {
				delete(state, target.Local)
			}
		}
	case hir.StmtSelect, hir.StmtTypeDispatch:
		clear(state)
	}
}

func killWrittenFacts(state map[string]*hir.Expression, written map[string]bool) {
	for local, fact := range state {
		if written[local] || fact.Kind == hir.ExprLocal && written[fact.Local] {
			delete(state, local)
		}
	}
}

func safeCopyFact(fact *hir.Expression, target string, protected localProtection, written map[string]bool) bool {
	return fact != nil && !protected.contains(target) &&
		(fact.Kind != hir.ExprLocal || !protected.contains(fact.Local) && !written[fact.Local])
}

func knownValue(e *hir.Expression, state map[string]*hir.Expression, table *types.TypeTable) *hir.Expression {
	switch e.Kind {
	case hir.ExprLiteral, hir.ExprConst:
		return new(*e)
	case hir.ExprLocal:
		if fact := state[e.Local]; fact != nil {
			return fact
		}
		// The copied map or slice still observes mutations to its backing
		// storage. Only rebinding changes the reference itself.
		typ := types.View(table, e.Type).Underlying()
		if typ.Kind == types.Map || typ.Kind == types.Slice || directScalarType(typ) {
			return new(*e)
		}
	}
	return nil
}

func directScalarType(underlying types.TypeRef) bool {
	return underlying.Kind == types.Primitive && underlying.Primitive >= types.PrimitiveBool && underlying.Primitive <= types.PrimitiveFloat64
}

func equalFact(left, right *hir.Expression) bool {
	if left == right {
		return true
	}
	if left == nil || right == nil || left.Kind != right.Kind || left.Type != right.Type || left.Untyped != right.Untyped {
		return false
	}
	switch left.Kind {
	case hir.ExprLocal:
		return left.Local == right.Local
	case hir.ExprConst:
		return left.ConstantID == right.ConstantID
	case hir.ExprLiteral:
		return left.Value == right.Value || left.Value != nil && right.Value != nil && *left.Value == *right.Value
	default:
		return false
	}
}

// A let binding shadows both copies of its destination and references to its
// source. Only its body sees the binding, never its initializer.
func replaceKnownLocals(e *hir.Expression, facts map[string]*hir.Expression, shadowed []string) bool {
	if e.Kind == hir.ExprLocal {
		value := facts[e.Local]
		if value == nil || slices.Contains(shadowed, e.Local) {
			return false
		}
		if value.Kind == hir.ExprLocal && (value.Type != e.Type || slices.Contains(shadowed, value.Local)) {
			return false
		}
		*e = *value
		return true
	}
	changed := false
	for child := range expressionChildren(e) {
		scope := shadowed
		if child == e.Body {
			switch e.Kind {
			case hir.ExprLet:
				scope = append(scope, e.Local)
			case hir.ExprLetResults:
				scope = append(scope, e.Locals...)
			}
		}
		if replaceKnownLocals(child, facts, scope) {
			changed = true
		}
	}
	return changed
}
