package optimize

import (
	"math/bits"
	"slices"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

// scheduleScalarStores schedules bounded, nontrapping scalar runs inside CFG
// blocks. Memory, calls, capability queries and debug scopes are barriers. RAW,
// WAR and WAW edges use the same local bits as liveness and slot allocation.
func (facts *functionFacts) scheduleScalarStores(table *types.TypeTable) bool {
	cfg := facts.controlFlow()
	body := facts.function.Body
	safe := func(pc int) bool {
		s := &body[pc]
		if s.Kind != hir.StmtStoreLocal || s.Rebind || cfg.protectionAt(pc).contains(s.Local) {
			return false
		}
		valid := true
		visitPostorder(&s.Expr, func(e *hir.Expression) {
			if !directScalarType(types.View(table, e.Type).Underlying()) || len(e.Statements) != 0 {
				valid = false
				return
			}
			switch e.Kind {
			case hir.ExprLocal:
				if cfg.protectionAt(pc).contains(e.Local) {
					valid = false
				}
			case hir.ExprLiteral, hir.ExprConst, hir.ExprZero:
			case hir.ExprUnary:
				if e.Operator != "+" && e.Operator != "-" && e.Operator != "!" && e.Operator != "^" {
					valid = false
				}
			case hir.ExprBinary:
				if e.Operator == "/" || e.Operator == "%" || e.Operator == "<<" || e.Operator == ">>" || e.Operator == "&&" || e.Operator == "||" {
					valid = false
				}
				if e.Left == nil {
					valid = false
					return
				}
				left := types.View(table, e.Left.Type).Underlying()
				if !directScalarType(left) || left.Primitive == types.PrimitiveString {
					valid = false
				}
			default:
				valid = false
			}
		})
		return valid
	}
	changed := false
	for _, block := range cfg.blocks {
		for first := block.first; first < block.end; {
			if !safe(first) {
				first++
				continue
			}
			end := first + 1
			for end < block.end && end-first < 64 && body[end].Scope == body[first].Scope && slices.Equal(body[end].Inline, body[first].Inline) && safe(end) {
				end++
			}
			n := end - first
			if n < 3 {
				first = end
				continue
			}
			dependencies := make([]uint64, n)
			remainingUses := make([]int, len(cfg.uses[first])*64)
			for j := 0; j < n; j++ {
				for word, uses := range cfg.uses[first+j] {
					for uses != 0 {
						bit := bits.TrailingZeros64(uses)
						remainingUses[word*64+bit]++
						uses &= uses - 1
					}
				}
				for i := 0; i < j; i++ {
					for word, defs := range cfg.defs[first+i] {
						if defs&(cfg.uses[first+j][word]|cfg.defs[first+j][word]) != 0 || cfg.uses[first+i][word]&cfg.defs[first+j][word] != 0 {
							dependencies[j] |= uint64(1) << i
							break
						}
					}
				}
			}
			var emitted uint64
			ordered := make([]hir.Statement, 0, n)
			for len(ordered) < n {
				best, bestScore := -1, -1<<30
				for i := 0; i < n; i++ {
					if emitted&(uint64(1)<<i) != 0 || dependencies[i]&^emitted != 0 {
						continue
					}
					score := 0
					for word, uses := range cfg.uses[first+i] {
						for uses != 0 {
							bit := bits.TrailingZeros64(uses)
							if remainingUses[word*64+bit] == 1 {
								score += 2
							}
							uses &= uses - 1
						}
					}
					for _, defs := range cfg.defs[first+i] {
						score -= bits.OnesCount64(defs)
					}
					if best < 0 || score > bestScore {
						best, bestScore = i, score
					}
				}
				emitted |= uint64(1) << best
				for word, uses := range cfg.uses[first+best] {
					for uses != 0 {
						bit := bits.TrailingZeros64(uses)
						remainingUses[word*64+bit]--
						uses &= uses - 1
					}
				}
				changed = changed || best != len(ordered)
				ordered = append(ordered, body[first+best])
			}
			copy(body[first:end], ordered)
			first = end
		}
	}
	if changed {
		facts.invalidate()
	}
	return changed
}
