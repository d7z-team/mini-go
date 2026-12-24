package optimize

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

// InlineModule carries bounded source bodies and their defining type table.
type InlineModule struct {
	Functions    []hir.Function
	Types        *types.TypeTable
	RecordUse    func(string)
	RecordEffect func(string)
	Load         func(string) (hir.Function, bool)
	Effects      map[string]uint32
}

// InlineDecision describes one static call considered during optimization.
// Cost counts HIR statements and expressions copied into the caller.
type InlineDecision struct {
	CallerModule, Caller, CalleeModule, Callee string
	Site                                       hir.Location
	Expanded                                   bool
	Cost                                       int
	Reason                                     string
}

type inlineTarget struct{ module, id string }

const (
	maxInlineStatements = 40
	maxInlineLocals     = 40
	maxSourceInlineCost = 90
)

type sourceInlineCandidate struct {
	calls       []inlineTarget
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

// ExportInlineBodies retains bounded source functions and assembly dispatchers.
func ExportInlineBodies(program hir.Program) []hir.Function {
	return ExportInlineBodiesWithEffects(program, AnalyzeEffects(program, nil))
}

// ExportInlineBodiesWithEffects reuses the package's pre-optimization summaries,
// including the constraints of private residual callees.
func ExportInlineBodiesWithEffects(program hir.Program, effects map[string]uint32) []hir.Function {
	kernels := make(map[string]bool)
	all := make(map[inlineTarget]hir.Function, len(program.Functions))
	for _, f := range program.Functions {
		all[inlineTarget{program.ModulePath, f.ID}] = f
		if f.Assembly {
			kernels[f.ID] = true
		}
	}
	ordinary, _ := sourceInlineCandidates(all, LevelFull, false)
	var bodies []hir.Function
	for _, f := range program.Functions {
		if len(f.Body) > maxInlineStatements || len(f.Locals) > maxInlineLocals {
			continue
		}
		if effects[f.ID]&(effectRecursive|effectFrame) != 0 {
			continue
		}
		_, eligible := ordinary[inlineTarget{program.ModulePath, f.ID}]
		relevant := f.Assembly || eligible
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

func sourceInlineCandidates(bodies map[inlineTarget]hir.Function, level Level, explain bool) (map[inlineTarget]sourceInlineCandidate, map[inlineTarget]string) {
	candidates := map[inlineTarget]sourceInlineCandidate{}
	reasons := map[inlineTarget]string{}
	for target, fn := range bodies {
		if len(fn.Body) > maxInlineStatements || len(fn.Locals) > maxInlineLocals || len(fn.Upvalues) != 0 || fn.Signature.Variadic || len(fn.Locals) < len(fn.Signature.Params) {
			if explain {
				reasons[target] = "frame or body exceeds inline limits"
			}
			continue
		}
		var calls []inlineTarget
		var roots []types.TypeRef
		for _, local := range fn.Locals {
			roots = append(roots, local.Type)
		}
		roots = append(roots, fn.Signature.Results...)
		relevant := fn.Assembly || level >= LevelFull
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
					case "", hir.ExprLocal, hir.ExprLiteral, hir.ExprZero, hir.ExprBinary, hir.ExprUnary, hir.ExprConvert, hir.ExprLen, hir.ExprCap, hir.ExprValues, hir.ExprLoadIndex, hir.ExprLoadField, hir.ExprTypeAssert:
					case hir.ExprPrimitive:
						if e.Intrinsic == "has_ops" || strings.Contains(e.Intrinsic, "#") {
							relevant = true
						} else if d, ok := bytecode.Intrinsic(bytecode.IntrinsicID(e.Intrinsic)); !ok || d.Compute == 0 && (d.Reflect == 0 || d.Effect == bytecode.IntrinsicMayBlock || d.Effect == bytecode.IntrinsicMayCallGuest) {
							safe = false
						}
					case hir.ExprCallDirect:
						module := e.ModulePath
						if module == "" {
							module = target.module
						}
						key := inlineTarget{module, e.Function}
						calls = append(calls, key)
						callee := bodies[key]
						if callee.Assembly {
							relevant = true
						} else if level < LevelFull {
							safe = false
						}
					default:
						safe = false
					}
				})
			}
		}
		if explain {
			switch {
			case !relevant:
				reasons[target] = "source inlining requires O2"
			case !safe:
				reasons[target] = "control flow, call or operation needs a real frame at this level"
			case cost > maxSourceInlineCost:
				reasons[target] = "callee growth exceeds budget"
			default:
				reasons[target] = "exit shape requires a higher optimization level"
			}
		}
		if relevant && safe && returns != 0 && (level >= LevelFull || fn.Assembly && returns == 1) && cost <= maxSourceInlineCost {
			candidates[target] = sourceInlineCandidate{fn: fn, cost: cost, directYield: returns == 1 && fn.Body[len(fn.Body)-1].Kind == hir.StmtReturn, calls: calls, roots: roots}
		}
	}
	return candidates, reasons
}

func inlineSourceCalls(program *hir.Program, level Level, imports map[string]InlineModule, report func(InlineDecision), profile *Profile) map[string]bool {
	imports = maps.Clone(imports)
	changed := make(map[string]bool)
	bodies := map[inlineTarget]hir.Function{}
	requireSource := func(module string) {
		if module == "" || module == program.ModulePath {
			return
		}
		for _, requirement := range program.Requirements {
			if requirement.ModulePath == module {
				return
			}
		}
		program.Requirements = append(program.Requirements, hir.Requirement{Kind: "source", ModulePath: module})
	}
	for path, imp := range imports {
		for _, fn := range imp.Functions {
			target := inlineTarget{path, fn.ID}
			bodies[target] = fn
		}
	}
	for _, fn := range program.Functions {
		bodies[inlineTarget{program.ModulePath, fn.ID}] = fn
	}
	// Effects are small package summaries. Bodies are fetched only when a call
	// is considered, including missing candidates in the dependency receipt.
	pendingEffects := make(map[string]bool)
	for path, imp := range imports {
		if imp.Effects == nil && len(imp.Functions) != 0 {
			imp.Effects = make(map[string]uint32, len(imp.Functions))
			for _, fn := range imp.Functions {
				imp.Effects[fn.ID] = 0
			}
			imports[path] = imp
			pendingEffects[path] = true
		}
	}
	// Direct optimizer clients may provide bodies without precomputed package
	// summaries. Resolve them together so map iteration cannot affect decisions.
	for round := 0; round <= len(pendingEffects); round++ {
		effectsChanged := false
		for path := range pendingEffects {
			imp := imports[path]
			next := AnalyzeEffects(hir.Program{ModulePath: path, Functions: imp.Functions}, imports)
			effectsChanged = effectsChanged || !maps.Equal(imp.Effects, next)
			imp.Effects = next
			imports[path] = imp
		}
		if !effectsChanged {
			break
		}
	}
	effects := AnalyzeEffects(*program, imports)
	queriedBodies := make(map[inlineTarget]bool)
	candidates, reasons := sourceInlineCandidates(bodies, level, report != nil)
	loadCandidate := func(target inlineTarget) {
		if queriedBodies[target] {
			return
		}
		queriedBodies[target] = true
		if record := imports[target.module].RecordUse; record != nil {
			record(target.id)
		}
		if _, present := bodies[target]; !present && imports[target.module].Load != nil {
			if fn, ok := imports[target.module].Load(target.id); ok {
				bodies[target] = fn
				cs, rs := sourceInlineCandidates(map[inlineTarget]hir.Function{target: fn}, level, report != nil)
				if c, ok := cs[target]; ok {
					candidates[target] = c
				}
				reasons[target] = rs[target]
			}
		}
	}
	program.TypeTable.Nodes = slices.Clip(program.TypeTable.Nodes)
	for i := range program.Functions {
		owner := &program.Functions[i]
		owner.Locals = slices.Clip(owner.Locals)
		owner.DebugScopes = slices.Clip(owner.DebugScopes)
		// Apply already owns this body. A candidate also serves as a template
		// for other callers, so keep its unexpanded statements intact.
		if _, template := candidates[inlineTarget{program.ModulePath, owner.ID}]; template {
			owner.Body = cloneStatements(owner.Body)
		}
		budget := 192
		var hot map[hir.Location]bool
		if profile != nil {
			hot = profile.hotSites[inlineTarget{program.ModulePath, owner.ID}]
		}
		if len(hot) != 0 {
			budget = 384
		}
		serial := 0
		active := map[inlineTarget]bool{{program.ModulePath, owner.ID}: true}
		var expand func(*hir.Expression, []hir.InlineSite, hir.Location)
		expand = func(e *hir.Expression, chain []hir.InlineSite, site hir.Location) {
			target := inlineTarget{e.ModulePath, e.Function}
			if e.Kind != hir.ExprCallDirect {
				return
			}
			if target.module == "" {
				target.module = program.ModulePath
			}
			module := target.module
			if record := imports[module].RecordEffect; record != nil {
				record(target.id)
			}
			summary, known := effects[target.id]
			if module != program.ModulePath {
				summary, known = imports[module].Effects[target.id]
			}
			// Imported assembly bodies with no summary come from direct optimizer
			// clients; normal package caches always carry the analyzed summary.
			if !known && bodies[target].ID != "" {
				summary = AnalyzeEffects(hir.Program{ModulePath: module, Functions: []hir.Function{bodies[target]}}, imports)[target.id]
				known = true
			}
			reason := ""
			switch {
			case !known:
				reason = "unknown function effects"
			case summary&effectRecursive != 0 || active[target]:
				reason = "recursive call boundary"
			case summary&effectFrame != 0:
				reason = "real frame semantics"
			case summary&effectUnknown != 0:
				reason = "unknown callback or host effects"
			case budget < 1 || len(chain) >= 8:
				reason = "call-site growth or depth exceeds budget"
			}
			eligible := reason == ""
			if eligible {
				loadCandidate(target)
				reason = reasons[target]
			}
			candidate, ok := candidates[target]
			growth := 32 + 3*len(e.Args) + 4*e.ResultCount
			for _, arg := range e.Args {
				if arg.Kind == hir.ExprLiteral || arg.Kind == hir.ExprZero {
					growth += 8
				}
			}
			if len(candidate.calls) == 1 {
				growth += 16
			}
			if hot[site] || candidate.fn.Assembly {
				growth = maxSourceInlineCost
			}
			switch {
			case !eligible:
			case ok && (candidate.cost > budget || candidate.cost > growth || len(chain) >= 8):
				reason = "call-site growth or depth exceeds budget"
			case ok:
				reason = ""
			}
			if !ok || reason != "" {
				if reason == "" {
					reason = "inline body not exported"
				}
				if report != nil {
					if !ok {
						candidate.cost = len(bodies[target].Body)
						for i := range bodies[target].Body {
							s := bodies[target].Body[i]
							for root := range statementExpressions(&s) {
								visitInlineExpression(root, func(e *hir.Expression) {
									if e.Kind != "" {
										candidate.cost++
									}
								})
							}
						}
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
			for i, arg := range e.Args {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtStoreLocal, Local: locals[fn.Locals[i].ID], Expr: arg})
			}
			// Named results are activated for every call, including an inline
			// site reached repeatedly by a loop in the caller's physical frame.
			for j, local := range fn.ResultLocals {
				out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtStoreLocal, Local: locals[local], Expr: hir.Expression{Kind: hir.ExprZero, Type: fn.Signature.Results[j]}})
			}
			if module != program.ModulePath {
				requireSource(module)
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
				if s.Kind == hir.StmtReturn && len(s.Results) == 0 {
					for j, local := range fn.ResultLocals {
						s.Results = append(s.Results, hir.Expression{Kind: hir.ExprLocal, Local: local, Type: fn.Signature.Results[j]})
					}
				}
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
				for i := range s.ValueCases {
					s.ValueCases[i].Label = prefix + s.ValueCases[i].Label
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
						if x.Kind == hir.ExprCallDirect {
							requireSource(x.ModulePath)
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
			changed[owner.ID] = true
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
	return changed
}
