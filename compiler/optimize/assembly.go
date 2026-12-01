package optimize

import (
	"slices"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

// InlineModule carries checked assembly bodies and their defining type table.
type InlineModule struct {
	Functions []hir.Function
	Types     *types.TypeTable
}

// InlineDecision describes one assembly call considered during optimization.
// Cost counts HIR statements and expressions copied into the caller.
type InlineDecision struct {
	CallerModule, Caller, CalleeModule, Callee string
	Site                                       hir.Location
	Expanded                                   bool
	Cost                                       int
	Reason                                     string
}

type asmTarget struct{ module, id string }

const (
	maxInlineStatements   = 40
	maxInlineLocals       = 40
	maxAssemblyInlineCost = 90
)

type assemblyCandidate struct {
	calls       []asmTarget
	roots       []types.TypeRef
	fn          hir.Function
	directYield bool
	cost        int
}

func visitInlineExpression(e *hir.Expression, visit func(*hir.Expression)) {
	for child := range expressionChildren(e) {
		visitInlineExpression(child, visit)
	}
	for i := range e.Statements {
		for child := range statementExpressions(&e.Statements[i]) {
			visitInlineExpression(child, visit)
		}
	}
	visit(e)
}

// ExportInlineBodies retains the small source kernels and dispatchers an importing
// package may expand, including private helpers called by an exported kernel.
func ExportInlineBodies(program hir.Program) []hir.Function {
	kernels := make(map[string]bool)
	for _, f := range program.Functions {
		if f.Assembly {
			kernels[f.ID] = true
		}
	}
	var bodies []hir.Function
	for _, f := range program.Functions {
		if len(f.Body) > maxInlineStatements || len(f.Locals) > maxInlineLocals {
			continue
		}
		relevant := f.Assembly
		for i := range f.Body {
			if relevant {
				break
			}
			for e := range statementExpressions(&f.Body[i]) {
				visitInlineExpression(e, func(x *hir.Expression) {
					if x.Kind == hir.ExprPrimitive && x.Intrinsic == "has_ops" || x.Kind == hir.ExprCallDirect && x.ModulePath == "" && kernels[x.Function] {
						relevant = true
					}
				})
			}
		}
		if relevant {
			bodies = append(bodies, f)
		}
	}
	return bodies
}

func assemblyInlineCandidates(bodies map[asmTarget]hir.Function, level Level, explain bool) (map[asmTarget]assemblyCandidate, map[asmTarget]string) {
	candidates := map[asmTarget]assemblyCandidate{}
	reasons := map[asmTarget]string{}
	for target, fn := range bodies {
		if len(fn.Body) > maxInlineStatements || len(fn.Locals) > maxInlineLocals || len(fn.Upvalues) != 0 || len(fn.ResultLocals) != 0 || fn.Signature.Variadic || len(fn.Locals) < len(fn.Signature.Params) {
			if explain && fn.Assembly {
				reasons[target] = "frame or body exceeds inline limits"
			}
			continue
		}
		var calls []asmTarget
		var roots []types.TypeRef
		for _, local := range fn.Locals {
			roots = append(roots, local.Type)
		}
		roots = append(roots, fn.Signature.Results...)
		relevant := fn.Assembly
		safe := true
		cost := 0
		returns := 0
		for i := range fn.Body {
			s := &fn.Body[i]
			cost++
			for _, dest := range s.Targets {
				if dest.Kind != "local" && dest.Kind != "discard" {
					safe = false
				}
			}
			switch s.Kind {
			case hir.StmtReturn:
				returns++
			case hir.StmtStoreLocal, hir.StmtStoreValues, hir.StmtStoreResults, hir.StmtLabel, hir.StmtExpr:
			case hir.StmtJumpIf, hir.StmtJump:
				if level < LevelFull {
					safe = false
				}
			default:
				safe = false
			}
			for root := range statementExpressions(s) {
				visitInlineExpression(root, func(e *hir.Expression) {
					if e.Kind != "" {
						roots = append(roots, e.Type)
						roots = append(roots, e.ResultTypes...)
						cost++
					}
					switch e.Kind {
					case "", hir.ExprLocal, hir.ExprLiteral, hir.ExprZero, hir.ExprBinary, hir.ExprUnary, hir.ExprConvert, hir.ExprLen, hir.ExprValues, hir.ExprLoadIndex:
					case hir.ExprPrimitive:
						if e.Intrinsic == "has_ops" {
							relevant = true
						} else if d, ok := bytecode.Intrinsic(bytecode.IntrinsicID(e.Intrinsic)); !ok || d.Compute == 0 {
							safe = false
						}
					case hir.ExprCallDirect:
						module := e.ModulePath
						if module == "" {
							module = target.module
						}
						key := asmTarget{module, e.Function}
						calls = append(calls, key)
						callee := bodies[key]
						if callee.Assembly {
							relevant = true
						} else {
							safe = false
						}
					default:
						safe = false
					}
				})
			}
		}
		if relevant && explain {
			switch {
			case !safe:
				reasons[target] = "control flow, call or operation needs a real frame at this level"
			case cost > maxAssemblyInlineCost:
				reasons[target] = "callee growth exceeds budget"
			default:
				reasons[target] = "exit shape requires a higher optimization level"
			}
		}
		if relevant && safe && returns != 0 && (level >= LevelFull || fn.Assembly && returns == 1) && cost <= maxAssemblyInlineCost {
			candidates[target] = assemblyCandidate{fn: fn, cost: cost, directYield: returns == 1 && fn.Body[len(fn.Body)-1].Kind == hir.StmtReturn, calls: calls, roots: roots}
		}
	}
	// Only closed, acyclic chains of eligible kernels can lose their frames.
	// Peel leaves first. Cycles and callers of a suspending kernel stay real calls.
	remaining := make(map[asmTarget]int)
	parents := make(map[asmTarget][]asmTarget)
	var leaves []asmTarget
	for id, c := range candidates {
		remaining[id] = len(c.calls)
		if len(c.calls) == 0 {
			leaves = append(leaves, id)
		}
		for _, child := range c.calls {
			parents[child] = append(parents[child], id)
		}
	}
	for len(leaves) > 0 {
		leaf := leaves[len(leaves)-1]
		leaves = leaves[:len(leaves)-1]
		delete(remaining, leaf)
		for _, parent := range parents[leaf] {
			remaining[parent]--
			if remaining[parent] == 0 {
				leaves = append(leaves, parent)
			}
		}
	}
	for id := range remaining {
		delete(candidates, id)
		if explain {
			reasons[id] = "recursive or non-inlineable call chain"
		}
	}
	return candidates, reasons
}

func inlineAssembly(program *hir.Program, level Level, imports map[string]InlineModule, report func(InlineDecision)) {
	bodies := map[asmTarget]hir.Function{}
	exported := map[asmTarget]asmTarget{}
	for path, imp := range imports {
		for _, fn := range imp.Functions {
			target := asmTarget{path, fn.ID}
			bodies[target] = fn
			exported[asmTarget{path, fn.Name}] = target
		}
	}
	for _, fn := range program.Functions {
		bodies[asmTarget{program.ModulePath, fn.ID}] = fn
	}
	candidates, reasons := assemblyInlineCandidates(bodies, level, report != nil)
	if len(candidates) == 0 && report == nil {
		return
	}
	program.TypeTable.Nodes = slices.Clip(program.TypeTable.Nodes)
	for i := range program.Functions {
		owner := &program.Functions[i]
		owner.Locals = slices.Clip(owner.Locals)
		owner.DebugScopes = slices.Clip(owner.DebugScopes)
		// Apply already owns this body. A candidate also serves as a template
		// for other callers, so keep its unexpanded statements intact.
		if _, template := candidates[asmTarget{program.ModulePath, owner.ID}]; template {
			owner.Body = cloneStatements(owner.Body)
		}
		budget := 192
		serial := 0
		active := map[asmTarget]bool{{program.ModulePath, owner.ID}: true}
		var expand func(*hir.Expression, []hir.InlineSite, hir.Location)
		expand = func(e *hir.Expression, chain []hir.InlineSite, site hir.Location) {
			target := asmTarget{e.ModulePath, e.Function}
			staticExport := e.Kind == hir.ExprCallValue && e.Operand != nil && e.Operand.Kind == hir.ExprLoadExport
			if staticExport {
				target = exported[asmTarget{e.Operand.ModulePath, e.Operand.Export}]
				if target.id == "" {
					return
				}
			} else if e.Kind != hir.ExprCallDirect {
				return
			}
			if target.module == "" {
				target.module = program.ModulePath
			}
			module := target.module
			candidate, ok := candidates[target]
			if !ok || active[target] || candidate.cost > budget || len(chain) >= 8 {
				if report != nil {
					reason := reasons[target]
					if ok {
						reason = "caller growth or inline depth exceeds budget"
					}
					if reason != "" {
						report(InlineDecision{CallerModule: program.ModulePath, Caller: owner.ID, CalleeModule: module, Callee: target.id, Site: site, Cost: candidate.cost, Reason: reason})
					}
				}
				return
			}
			fn := candidate.fn
			if len(e.Args) != len(fn.Signature.Params) {
				return
			}
			if module != program.ModulePath {
				closure, err := imports[module].Types.ReachableTable(candidate.roots...)
				if err != nil {
					return
				}
				for _, node := range closure.Nodes {
					if _, ok := program.TypeTable.Node(types.Ref(node)); !ok {
						if err := program.TypeTable.Add(node); err != nil {
							return
						}
					}
				}
			}
			active[target] = true
			defer delete(active, target)
			budget -= candidate.cost
			serial++
			prefix := ".inline." + strconv.Itoa(serial) + "."
			locals := make(map[string]string, len(fn.Locals))
			scopes := make(map[int]int, len(fn.DebugScopes))
			for _, scope := range fn.DebugScopes {
				id := len(owner.DebugScopes) + 1
				owner.DebugScopes = append(owner.DebugScopes, hir.DebugScope{ID: id, Parent: scopes[scope.Parent]})
				scopes[scope.ID] = id
			}
			for _, v := range fn.Locals {
				id := prefix + v.ID
				locals[v.ID] = id
				v.ID = id
				v.Scope = scopes[v.Scope]
				if module != program.ModulePath {
					v.Declaration = nil
				}
				owner.Locals = append(owner.Locals, v)
			}
			out := hir.Expression{Kind: hir.ExprBlock, ResultCount: e.ResultCount, Type: e.Type, ResultTypes: e.ResultTypes}
			if staticExport {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtInitModule, Module: module})
			}
			for i, arg := range e.Args {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtStoreLocal, Local: locals[fn.Locals[i].ID], Expr: arg})
			}
			if !staticExport && module != program.ModulePath {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtInitModule, Module: module})
			}
			exit := prefix + "end"
			targets := make([]hir.StoreTarget, len(fn.Signature.Results))
			if !candidate.directYield {
				for j, typ := range fn.Signature.Results {
					id := prefix + "result." + strconv.Itoa(j)
					owner.Locals = append(owner.Locals, hir.Local{ID: id, Type: typ, Generated: true})
					targets[j] = hir.StoreTarget{Kind: "local", Local: id}
					out.Elements = append(out.Elements, hir.Expression{Kind: hir.ExprLocal, Local: id, Type: typ})
				}
			}
			stack := append(append([]hir.InlineSite(nil), chain...), hir.InlineSite{Module: module, Function: fn.ID, LocalPrefix: prefix, Call: site})
			for _, s := range cloneStatements(fn.Body) {
				s.Scope = scopes[s.Scope]
				s.Inline = stack
				// These private, renamed locals cannot be captured or addressed by an eligible body.
				s.Rebind = false
				if s.Local != "" {
					s.Local = locals[s.Local]
				}
				if s.Label != "" {
					s.Label = prefix + s.Label
				}
				for i := range s.Targets {
					s.Targets[i].Local = locals[s.Targets[i].Local]
					s.Targets[i].Rebind = false
				}
				pos := site
				if len(s.SourcePoints) > 0 {
					pos = s.SourcePoints[0]
				}
				for root := range statementExpressions(&s) {
					visitInlineExpression(root, func(x *hir.Expression) {
						if x.Local != "" {
							x.Local = locals[x.Local]
						}
						if x.Kind == hir.ExprCallDirect && x.ModulePath == "" && module != program.ModulePath {
							x.ModulePath = module
						}
						expand(x, stack, pos)
					})
				}
				if s.Kind == hir.StmtReturn && candidate.directYield {
					s.Kind = hir.StmtYield
					out.Statements = append(out.Statements, s)
				} else if s.Kind == hir.StmtReturn {
					if len(s.Results) > 0 {
						if len(s.Results) == 1 {
							s.Kind, s.Expr = hir.StmtStoreResults, s.Results[0]
						} else {
							s.Kind, s.Values = hir.StmtStoreValues, s.Results
						}
						s.Targets = targets
						s.Results = nil
						out.Statements = append(out.Statements, s)
					}
					out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtJump, Label: exit, Inline: stack})
				} else {
					out.Statements = append(out.Statements, s)
				}
			}
			if !candidate.directYield {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtLabel, Label: exit})
			}
			if report != nil {
				report(InlineDecision{CallerModule: program.ModulePath, Caller: owner.ID, CalleeModule: module, Callee: target.id, Site: site, Cost: candidate.cost, Expanded: true, Reason: "expanded"})
			}
			*e = out
		}
		for j := range owner.Body {
			s := &owner.Body[j]
			var pos hir.Location
			if len(s.SourcePoints) > 0 {
				pos = s.SourcePoints[0]
			}
			for root := range statementExpressions(s) {
				visitInlineExpression(root, func(e *hir.Expression) { expand(e, nil, pos) })
			}
		}
	}
}
