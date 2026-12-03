package optimize

import (
	"math/bits"

	"github.com/d7z-team/mini-go/compiler/hir"
)

type functionCFG struct {
	labels       map[string]int
	successors   [][]int
	predecessors [][]int
	locals       map[string]int
	protected    map[string]struct{}
	uses, defs   [][]uint64
	definitions  map[string][]int
}

func buildControlFlow(body []hir.Statement, results ...string) functionCFG {
	cfg := functionCFG{labels: make(map[string]int), successors: make([][]int, len(body)), predecessors: make([][]int, len(body))}
	cfg.locals, cfg.protected, cfg.definitions = make(map[string]int), make(map[string]struct{}), make(map[string][]int)
	var names []string
	add := func(name string) {
		if name != "" {
			if _, found := cfg.locals[name]; !found {
				cfg.locals[name] = len(names)
				names = append(names, name)
			}
		}
	}
	for _, name := range results {
		add(name)
		cfg.protected[name] = struct{}{}
	}
	for index, statement := range body {
		collectStatementProtectedLocals(statement, cfg.protected)
		collectStatementLocalNames(statement, add)
		if statement.Kind == hir.StmtLabel {
			cfg.labels[statement.Label] = index
		}
	}
	words := (len(names) + 63) / 64
	cfg.uses, cfg.defs = make([][]uint64, len(body)), make([][]uint64, len(body))
	for index := range body {
		cfg.uses[index], cfg.defs[index] = make([]uint64, words), make([]uint64, words)
		collectStatementBits(body[index], cfg.locals, cfg.uses[index], cfg.defs[index])
		for word, value := range cfg.defs[index] {
			for value != 0 {
				local := word*64 + bits.TrailingZeros64(value)
				name := names[local]
				cfg.definitions[name] = append(cfg.definitions[name], index)
				value &= value - 1
			}
		}
		cfg.successors[index] = hir.Successors(body, cfg.labels, index)
		for _, successor := range cfg.successors[index] {
			if successor >= 0 && successor < len(body) {
				cfg.predecessors[successor] = append(cfg.predecessors[successor], index)
			}
		}
	}
	return cfg
}

func (cfg functionCFG) dominates(definition, use int) bool {
	if definition == use {
		return false
	}
	seen := make([]bool, len(cfg.predecessors))
	pending := []int{use}
	for len(pending) != 0 {
		pc := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if pc == definition || seen[pc] {
			continue
		}
		if pc == 0 {
			return false
		}
		seen[pc] = true
		pending = append(pending, cfg.predecessors[pc]...)
	}
	return true
}
