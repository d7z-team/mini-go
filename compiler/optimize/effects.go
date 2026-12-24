package optimize

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

const (
	effectFrame uint32 = 1 << iota
	effectUnknown
	effectRecursive
)

// AnalyzeEffects summarizes the frame and callback constraints used by inlining.
// A worklist propagates constraints; only SCC members are marked recursive, so a
// wrapper may retain a recursive call after losing its own frame.
func AnalyzeEffects(program hir.Program, imports map[string]InlineModule) map[string]uint32 {
	result := make(map[string]uint32, len(program.Functions))
	calls := make(map[string][]string)
	parents := make(map[string][]string)
	for _, fn := range program.Functions {
		result[fn.ID] = 0
	}
	for _, fn := range program.Functions {
		var effects uint32
		for i := range fn.Body {
			s := &fn.Body[i]
			if s.Kind == hir.StmtDefer || s.Kind == hir.StmtDeferGroup {
				effects |= effectFrame
			}
			for root := range statementExpressions(s) {
				visitInlineExpression(root, func(e *hir.Expression) {
					switch e.Kind {
					case hir.ExprRecover:
						effects |= effectFrame
					case hir.ExprCallValue, hir.ExprCallInterface:
						effects |= effectUnknown
					case hir.ExprCallDirect:
						if e.ModulePath == "" || e.ModulePath == program.ModulePath {
							if _, ok := result[e.Function]; ok {
								calls[fn.ID] = append(calls[fn.ID], e.Function)
								parents[e.Function] = append(parents[e.Function], fn.ID)
							} else {
								effects |= effectUnknown
							}
						} else {
							if record := imports[e.ModulePath].RecordEffect; record != nil {
								record(e.Function)
							}
							if summary, ok := imports[e.ModulePath].Effects[e.Function]; ok {
								effects |= summary &^ effectRecursive
							} else {
								effects |= effectUnknown
							}
						}
					case hir.ExprPrimitive:
						if e.Intrinsic == "has_ops" || strings.Contains(e.Intrinsic, "#") {
							break
						}
						d, ok := bytecode.Intrinsic(bytecode.IntrinsicID(e.Intrinsic))
						if !ok {
							effects |= effectUnknown
							break
						}
						if d.Effect == bytecode.IntrinsicMayCallGuest {
							effects |= effectUnknown
						}
					}
				})
			}
		}
		result[fn.ID] = effects
	}
	queue := make([]string, 0, len(result))
	queued := make(map[string]bool, len(result))
	for _, fn := range program.Functions {
		queue = append(queue, fn.ID)
		queued[fn.ID] = true
	}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		queued[id] = false
		for _, parent := range parents[id] {
			next := result[parent] | result[id]
			if next != result[parent] {
				result[parent] = next
				if !queued[parent] {
					queued[parent] = true
					queue = append(queue, parent)
				}
			}
		}
	}
	// Tarjan SCC, linear in the actual direct-call graph.
	index := 0
	indices, low := map[string]int{}, map[string]int{}
	active := map[string]bool{}
	var stack []string
	var visit func(string)
	visit = func(id string) {
		index++
		indices[id], low[id] = index, index
		stack = append(stack, id)
		active[id] = true
		for _, child := range calls[id] {
			if indices[child] == 0 {
				visit(child)
				low[id] = min(low[id], low[child])
			} else if active[child] {
				low[id] = min(low[id], indices[child])
			}
		}
		if low[id] != indices[id] {
			return
		}
		var members []string
		for {
			child := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			active[child] = false
			members = append(members, child)
			if child == id {
				break
			}
		}
		recursive := len(members) > 1
		for _, child := range calls[id] {
			recursive = recursive || child == id
		}
		if recursive {
			for _, child := range members {
				result[child] |= effectRecursive
			}
		}
	}
	for _, fn := range program.Functions {
		if indices[fn.ID] == 0 {
			visit(fn.ID)
		}
	}
	return result
}
