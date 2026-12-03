package optimize

import (
	"math/bits"

	"github.com/d7z-team/mini-go/compiler/hir"
)

type functionCFG struct {
	labels        map[string]int
	successors    [][]int
	predecessors  [][]int
	locals        map[string]int
	protected     map[string]struct{}
	protectedFrom map[string]int
	uses, defs    [][]uint64
	definitions   map[string][]int
	blocks        []flowBlock
	blockAt       []int
	dominators    []int
	domFirst      []int
	domEnd        []int
}

type localProtection struct {
	all   map[string]struct{}
	since map[string]int
	point int
}

func (protection localProtection) contains(local string) bool {
	if protection.since != nil {
		pc, found := protection.since[local]
		return found && pc <= protection.point
	}
	_, found := protection.all[local]
	return found
}

func (protection localProtection) filter(state map[string]*hir.Expression) map[string]*hir.Expression {
	if len(protection.all) == 0 {
		return state
	}
	var filtered map[string]*hir.Expression
	for local, fact := range state {
		if protection.contains(local) || fact.Local != "" && protection.contains(fact.Local) {
			if filtered == nil {
				filtered = cloneFacts(state)
			}
			delete(filtered, local)
		}
	}
	if filtered != nil {
		return filtered
	}
	return state
}

func (cfg *functionCFG) protectionAt(pc int) localProtection {
	return localProtection{all: cfg.protected, since: cfg.protectedFrom, point: pc}
}

type flowBlock struct {
	first, end               int
	successors, predecessors []int
}

// Facts belong to one mutable function, never to a program-wide cache. Passes
// keep the graph until they actually change expressions, locals or control flow.
type functionFacts struct {
	function *hir.Function
	cfg      *functionCFG
}

func (facts *functionFacts) controlFlow() *functionCFG {
	if facts.cfg == nil {
		cfg := buildControlFlow(facts.function.Body, facts.function.ResultLocals...)
		facts.cfg = &cfg
	}
	return facts.cfg
}

func (facts *functionFacts) invalidate() { facts.cfg = nil }

func buildControlFlow(body []hir.Statement, results ...string) functionCFG {
	cfg := functionCFG{labels: make(map[string]int), successors: make([][]int, len(body)), predecessors: make([][]int, len(body))}
	cfg.locals, cfg.protected, cfg.definitions = make(map[string]int), make(map[string]struct{}), make(map[string][]int)
	cfg.protectedFrom = make(map[string]int)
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
		cfg.protectedFrom[name] = -1
	}
	protectedHere := make(map[string]struct{})
	for index, statement := range body {
		clear(protectedHere)
		collectStatementProtectedLocals(statement, protectedHere)
		for local := range protectedHere {
			if _, found := cfg.protected[local]; !found {
				cfg.protectedFrom[local] = index
			}
			cfg.protected[local] = struct{}{}
		}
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
			// A backward edge can revisit an earlier source point after an
			// address/capture has escaped. Keep whole-function protection there.
			if successor <= index {
				cfg.protectedFrom = nil
			}
			if successor >= 0 && successor < len(body) {
				cfg.predecessors[successor] = append(cfg.predecessors[successor], index)
			}
		}
	}
	// Straight paths share one state; only block entries need fixed-point facts.
	cfg.blockAt = make([]int, len(body))
	for first := 0; first < len(body); {
		end := first + 1
		for end < len(body) && len(cfg.successors[end-1]) == 1 && cfg.successors[end-1][0] == end && len(cfg.predecessors[end]) == 1 && body[end].Kind != hir.StmtLabel {
			end++
		}
		for pc := first; pc < end; pc++ {
			cfg.blockAt[pc] = len(cfg.blocks)
		}
		cfg.blocks = append(cfg.blocks, flowBlock{first: first, end: end})
		first = end
	}
	for i := range cfg.blocks {
		block := &cfg.blocks[i]
		for _, pc := range cfg.successors[block.end-1] {
			target := cfg.blockAt[pc]
			block.successors = append(block.successors, target)
			cfg.blocks[target].predecessors = append(cfg.blocks[target].predecessors, i)
		}
	}
	return cfg
}

func (cfg *functionCFG) dominates(definition, use int) bool {
	if definition == use {
		return false
	}
	if cfg.dominators == nil {
		cfg.buildDominators()
	}
	a, b := cfg.blockAt[definition], cfg.blockAt[use]
	if cfg.domFirst[a] < 0 || cfg.domFirst[b] < 0 {
		return false
	}
	if a == b {
		return definition < use
	}
	return cfg.domFirst[a] >= 0 && cfg.domFirst[b] >= cfg.domFirst[a] && cfg.domFirst[b] < cfg.domEnd[a]
}

// Cooper's iterative immediate dominators use reverse postorder and linear
// storage. Interval queries then avoid a predecessor walk at every use site.
func (cfg *functionCFG) buildDominators() {
	n := len(cfg.blocks)
	cfg.dominators = make([]int, n)
	cfg.domFirst, cfg.domEnd = make([]int, n), make([]int, n)
	for i := range cfg.domFirst {
		cfg.domFirst[i] = -1
		cfg.dominators[i] = -1
	}
	seen := make([]bool, n)
	var post []int
	if n != 0 {
		type pendingBlock struct{ block, next int }
		pending := []pendingBlock{{}}
		seen[0] = true
		for len(pending) != 0 {
			top := &pending[len(pending)-1]
			if top.next < len(cfg.blocks[top.block].successors) {
				next := cfg.blocks[top.block].successors[top.next]
				top.next++
				if !seen[next] {
					seen[next] = true
					pending = append(pending, pendingBlock{block: next})
				}
			} else {
				post = append(post, top.block)
				pending = pending[:len(pending)-1]
			}
		}
	}
	work := max(1024, min(4<<20, n*64))
	idom, order := make([]int, n), make([]int, n)
	for i := range idom {
		idom[i], order[i] = -1, -1
	}
	for i := range post {
		order[post[len(post)-1-i]] = i
	}
	if n != 0 {
		idom[0] = 0
	}
	for changed := true; changed; {
		changed = false
		for i := len(post) - 2; i >= 0; i-- {
			block, parent := post[i], -1
			for _, predecessor := range cfg.blocks[block].predecessors {
				work--
				if work < 0 {
					return
				}
				if idom[predecessor] < 0 {
					continue
				}
				if parent < 0 {
					parent = predecessor
					continue
				}
				a, b := parent, predecessor
				for a != b {
					work--
					if work < 0 {
						return
					}
					for order[a] > order[b] {
						a = idom[a]
					}
					for order[b] > order[a] {
						b = idom[b]
					}
				}
				parent = a
			}
			if idom[block] != parent {
				idom[block], changed = parent, true
			}
		}
	}
	cfg.dominators = idom
	cfg.domFirst, cfg.domEnd = make([]int, n), make([]int, n)
	children := make([][]int, n)
	for i, parent := range idom {
		cfg.domFirst[i] = -1
		if i != 0 && parent >= 0 {
			children[parent] = append(children[parent], i)
		}
	}
	clock := 0
	pending := []int{0}
	for len(pending) != 0 && n != 0 {
		last := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if last < 0 {
			cfg.domEnd[^last] = clock
			continue
		}
		cfg.domFirst[last] = clock
		clock++
		pending = append(pending, ^last)
		pending = append(pending, children[last]...)
	}
}
