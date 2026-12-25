package optimize

import (
	"slices"

	"github.com/d7z-team/mini-go/compiler/hir"
)

func (facts *functionFacts) eliminateDeadLocalStores() {
	function := facts.function
	unavailable := map[string]bool{}
	for {
		next, removed := removeDeadPureLocalStoresOnce(function.Body, facts.controlFlow(), unavailable)
		if !removed {
			break
		}
		clear(function.Body[len(next):])
		function.Body = next
		facts.invalidate()
	}
	if len(unavailable) != 0 {
		function.Locals = slices.Clone(function.Locals)
		for i := range function.Locals {
			if unavailable[function.Locals[i].ID] {
				function.Locals[i].Optimized = true
			}
		}
	}
}

func removeDeadPureLocalStoresOnce(body []hir.Statement, cfg *functionCFG, unavailable map[string]bool) ([]hir.Statement, bool) {
	localIndex, protected := cfg.locals, cfg.protected
	uses, defs := cfg.uses, cfg.defs
	words := (len(localIndex) + 63) / 64
	liveIn := make([][]uint64, len(cfg.blocks))
	liveOut := make([][]uint64, len(cfg.blocks))
	for index := range cfg.blocks {
		liveIn[index] = make([]uint64, words)
		liveOut[index] = make([]uint64, words)
	}
	queue := make([]int, len(cfg.blocks))
	queued := make([]bool, len(cfg.blocks))
	for i := range queue {
		queue[i], queued[i] = i, true
	}
	scratch := make([]uint64, words)
	for len(queue) != 0 {
		index := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		queued[index] = false
		block := cfg.blocks[index]
		clear(scratch)
		for _, successor := range block.successors {
			for word := range scratch {
				scratch[word] |= liveIn[successor][word]
			}
		}
		copy(liveOut[index], scratch)
		for pc := block.end - 1; pc >= block.first; pc-- {
			for word := range scratch {
				scratch[word] = uses[pc][word] | (scratch[word] &^ defs[pc][word])
			}
		}
		if !slices.Equal(liveIn[index], scratch) {
			copy(liveIn[index], scratch)
			for _, previous := range block.predecessors {
				if !queued[previous] {
					queued[previous] = true
					queue = append(queue, previous)
				}
			}
		}
	}
	remove := make([]bool, len(body))
	for index, block := range cfg.blocks {
		copy(scratch, liveOut[index])
		for pc := block.end - 1; pc >= block.first; pc-- {
			statement := &body[pc]
			if statement.Kind == hir.StmtStoreLocal && !statement.Rebind {
				switch statement.Expr.Kind {
				case hir.ExprLiteral, hir.ExprConst, hir.ExprLocal, hir.ExprUpvalue, hir.ExprGlobal:
					local := localIndex[statement.Local]
					_, escaped := protected[statement.Local]
					remove[pc] = !escaped && scratch[local/64]&(uint64(1)<<(local%64)) == 0
					if remove[pc] && unavailable != nil {
						unavailable[statement.Local] = true
					}
				}
			}
			// A removed store contributes no reads, allowing chains of dead
			// straight-line definitions to disappear in this same traversal.
			if !remove[pc] {
				for word := range scratch {
					scratch[word] = uses[pc][word] | (scratch[word] &^ defs[pc][word])
				}
			}
		}
	}
	return removeStatements(body, remove)
}

func collectStatementLocalNames(statement *hir.Statement, add func(string)) {
	add(statement.Local)
	for _, target := range statement.Targets {
		add(target.Local)
	}
	collectStatementLocalReads(statement, add)
	for _, selected := range statement.SelectCases {
		add(selected.Channel)
		add(selected.Send)
		add(selected.Value)
		add(selected.OK)
	}
}

func collectStatementBits(statement *hir.Statement, localIndex map[string]int, uses, defs []uint64) {
	collectStatementLocalReads(statement, func(local string) {
		if index, ok := localIndex[local]; ok {
			setBit(uses, index)
		}
	})
	if statement.Kind == hir.StmtStoreLocal {
		if index, ok := localIndex[statement.Local]; ok {
			setBit(defs, index)
		}
	}
	if statement.Kind == hir.StmtStoreResults || statement.Kind == hir.StmtStoreValues {
		for _, target := range statement.Targets {
			if target.Kind == "local" {
				if index, ok := localIndex[target.Local]; ok {
					setBit(defs, index)
				}
			}
		}
	}
}

func setBit(bits []uint64, index int) { bits[index/64] |= uint64(1) << (index % 64) }

func collectStatementProtectedLocals(statement *hir.Statement, protected map[string]struct{}) {
	for e := range statementExpressions(statement) {
		collectExpressionProtectedLocals(e, protected)
	}
}

func collectExpressionProtectedLocals(expression *hir.Expression, protected map[string]struct{}) {
	for i := range expression.Statements {
		stmt := &expression.Statements[i]
		collectStatementProtectedLocals(stmt, protected)
		collectStatementLocalNames(stmt, func(local string) { protected[local] = struct{}{} })
	}
	// Let bindings are expression-local writes rather than CFG statements.
	// Exclude their locals from statement data-flow substitution.
	if (expression.Kind == hir.ExprLet || expression.Kind == hir.ExprAddressOf) && expression.Local != "" {
		protected[expression.Local] = struct{}{}
	}
	if expression.Kind == hir.ExprLetResults {
		for _, local := range expression.Locals {
			if local != "" {
				protected[local] = struct{}{}
			}
		}
	}
	if expression.Kind == hir.ExprAddressOf {
		for _, segment := range expression.Path {
			if segment.Local != "" {
				protected[segment.Local] = struct{}{}
			}
		}
	}
	for _, capture := range expression.Captures {
		if capture.Local != "" {
			protected[capture.Local] = struct{}{}
		}
	}
	for child := range expressionChildren(expression) {
		collectExpressionProtectedLocals(child, protected)
	}
}

func collectStatementLocalReads(statement *hir.Statement, add func(string)) {
	if statement.Kind == hir.StmtTypeDispatch {
		add(statement.Local)
	}
	for _, selected := range statement.SelectCases {
		add(selected.Channel)
		if selected.Send != "" {
			add(selected.Send)
		}
	}
	for e := range statementExpressions(statement) {
		collectExpressionLocalReads(e, add)
	}
	for _, target := range statement.Targets {
		if target.Local != "" && target.Kind != "local" {
			add(target.Local)
		}
	}
}

func collectExpressionLocalReads(expression *hir.Expression, add func(string)) {
	for i := range expression.Statements {
		collectStatementLocalReads(&expression.Statements[i], add)
	}
	if expression.Local != "" {
		add(expression.Local)
	}
	for _, local := range expression.Locals {
		if local != "" {
			add(local)
		}
	}
	for _, capture := range expression.Captures {
		if capture.Local != "" {
			add(capture.Local)
		}
	}
	for _, segment := range expression.Path {
		if segment.Local != "" {
			add(segment.Local)
		}
	}
	for child := range expressionChildren(expression) {
		collectExpressionLocalReads(child, add)
	}
}
