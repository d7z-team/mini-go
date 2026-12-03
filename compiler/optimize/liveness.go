package optimize

import "github.com/d7z-team/mini-go/compiler/hir"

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
		changed := false
		for word := range scratch {
			if liveIn[index][word] != scratch[word] {
				changed = true
				liveIn[index][word] = scratch[word]
			}
		}
		if changed {
			for _, previous := range block.predecessors {
				if !queued[previous] {
					queued[previous] = true
					queue = append(queue, previous)
				}
			}
		}
	}
	protectedBits := make([]bool, len(localIndex))
	for local := range protected {
		if index, ok := localIndex[local]; ok {
			protectedBits[index] = true
		}
	}
	remove := make([]bool, len(body))
	for index, block := range cfg.blocks {
		copy(scratch, liveOut[index])
		for pc := block.end - 1; pc >= block.first; pc-- {
			statement := body[pc]
			if statement.Kind == hir.StmtStoreLocal && !statement.Rebind && isPureValueExpression(statement.Expr) {
				local := localIndex[statement.Local]
				remove[pc] = !protectedBits[local] && !hasBit(scratch, local)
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
	result := make([]hir.Statement, 0, len(body))
	var pending []hir.Location
	changed := false
	for index, statement := range body {
		if remove[index] {
			if unavailable != nil {
				unavailable[statement.Local] = true
			}
			pending = appendUniqueLocations(pending, statement.SourcePoints)
			changed = true
			continue
		}
		if len(pending) != 0 {
			statement.SourcePoints = prependUniqueLocations(pending, statement.SourcePoints)
			pending = nil
		}
		result = append(result, statement)
	}
	if len(pending) != 0 && len(result) != 0 {
		result[len(result)-1].SourcePoints = appendUniqueLocations(result[len(result)-1].SourcePoints, pending)
	}
	return result, changed
}

func collectStatementLocalNames(statement hir.Statement, add func(string)) {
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

func collectStatementBits(statement hir.Statement, localIndex map[string]int, uses, defs []uint64) {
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
func hasBit(bits []uint64, index int) bool {
	return index/64 < len(bits) && bits[index/64]&(uint64(1)<<(index%64)) != 0
}
