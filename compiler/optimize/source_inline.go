package optimize

import (
	"maps"
	"slices"
	"strconv"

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
	fn          hir.Function
	roots       []types.TypeRef
	reason      string
	cost        int
	callCount   int
	directYield bool
	queried     bool
}

// ExportInlineBodies retains bounded source functions.
func ExportInlineBodies(program hir.Program) []hir.Function {
	return ExportInlineBodiesWithEffects(program, AnalyzeEffects(program, nil))
}

// ExportInlineBodiesWithEffects reuses the package's pre-optimization summaries,
// including the constraints of private residual callees.
func ExportInlineBodiesWithEffects(program hir.Program, effects map[string]uint32) []hir.Function {
	var bodies []hir.Function
	for _, fn := range program.Functions {
		if len(fn.Body) > maxInlineStatements || len(fn.Locals) > maxInlineLocals || effects[fn.ID]&(effectRecursive|effectFrame) != 0 {
			continue
		}
		body := sourceInlineCandidate{fn: fn}
		body.analyze(false)
		if body.reason == "" {
			bodies = append(bodies, fn)
		}
	}
	return bodies
}

// Analyze each body once, including its cost for rejected calls. Only imports
// need a list of types to bring into the caller's type table.
func (body *sourceInlineCandidate) analyze(imported bool) {
	fn := &body.fn
	body.cost = len(fn.Body)
	if imported {
		for _, local := range fn.Locals {
			body.roots = append(body.roots, local.Type)
		}
		body.roots = append(body.roots, fn.Signature.Results...)
	}
	safe := true
	returns := 0
	for i := range fn.Body {
		s := &fn.Body[i]
		for _, dest := range s.Targets {
			if dest.Kind != "local" && dest.Kind != "discard" {
				safe = false
			}
		}
		switch s.Kind {
		case hir.StmtReturn:
			returns++
		case hir.StmtStoreLocal, hir.StmtStoreValues, hir.StmtStoreResults, hir.StmtLabel, hir.StmtExpr,
			hir.StmtJumpIf, hir.StmtJump:
		default:
			safe = false
		}
		for root := range statementExpressions(s) {
			visitPostorder(root, func(e *hir.Expression) {
				body.cost++
				if imported {
					body.roots = append(body.roots, e.Type)
					body.roots = append(body.roots, e.ResultTypes...)
				}
				switch e.Kind {
				case hir.ExprLocal, hir.ExprLiteral, hir.ExprZero, hir.ExprBinary, hir.ExprUnary, hir.ExprConvert, hir.ExprLen, hir.ExprCap, hir.ExprValues, hir.ExprLoadIndex, hir.ExprLoadField, hir.ExprTypeAssert, hir.ExprInstruction:
				case hir.ExprPrimitive:
					if e.Intrinsic != "has_ops" {
						d, ok := bytecode.Intrinsic(bytecode.IntrinsicID(e.Intrinsic))
						if !ok || d.Reflect == 0 || d.Effect == bytecode.IntrinsicMayBlock || d.Effect == bytecode.IntrinsicMayCallGuest {
							safe = false
						}
					}
				case hir.ExprCallDirect:
					body.callCount++
				default:
					safe = false
				}
			})
		}
	}
	switch {
	case len(fn.Body) > maxInlineStatements || len(fn.Locals) > maxInlineLocals || len(fn.Upvalues) != 0 || fn.Signature.Variadic || len(fn.Locals) < len(fn.Signature.Params):
		body.reason = "frame or body exceeds inline limits"
	case !safe:
		body.reason = "control flow, call or operation needs a real frame at this level"
	case body.cost > maxSourceInlineCost:
		body.reason = "callee growth exceeds budget"
	case returns == 0:
		body.reason = "function has no return"
	default:
		body.directYield = returns == 1 && fn.Body[len(fn.Body)-1].Kind == hir.StmtReturn
	}
}

type sourceInliner struct {
	program    *hir.Program
	imports    map[string]InlineModule
	effects    map[string]uint32
	candidates map[inlineTarget]*sourceInlineCandidate
	hotSites   map[inlineTarget]map[hir.Location]bool
	report     func(InlineDecision)

	owner  *hir.Function
	budget int
	serial int
}

func inlineSourceCalls(program *hir.Program, imports map[string]InlineModule, report func(InlineDecision), profile *Profile) map[string]bool {
	imports = maps.Clone(imports)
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
	in := sourceInliner{
		program: program, imports: imports, report: report,
		effects:    AnalyzeEffects(*program, imports),
		candidates: make(map[inlineTarget]*sourceInlineCandidate, len(program.Functions)),
	}
	if profile != nil {
		in.hotSites = profile.hotSites
	}
	index := func(module string, functions []hir.Function) {
		for _, fn := range functions {
			target := inlineTarget{module, fn.ID}
			in.candidates[target] = &sourceInlineCandidate{fn: fn}
		}
	}
	index(program.ModulePath, program.Functions)
	for path, imp := range imports {
		index(path, imp.Functions)
	}
	for target, c := range in.candidates {
		c.analyze(target.module != program.ModulePath)
	}

	changed := make(map[string]bool)
	program.TypeTable.Nodes = slices.Clip(program.TypeTable.Nodes)
	program.Requirements = slices.Clip(program.Requirements)
	for i := range program.Functions {
		owner := &program.Functions[i]
		// Later passes can also append locals, even in functions without calls.
		owner.Locals = slices.Clip(owner.Locals)
		owner.DebugScopes = slices.Clip(owner.DebugScopes)
		physical := inlineTarget{program.ModulePath, owner.ID}
		body := in.candidates[physical]
		if body.callCount == 0 {
			continue
		}
		// Keep the unexpanded template intact for other callers.
		if body.reason == "" {
			owner.Body = cloneStatements(owner.Body)
		}
		in.owner, in.serial, in.budget = owner, 0, 192
		if len(in.hotSites[physical]) != 0 {
			in.budget = 384
		}
		for j := range owner.Body {
			stmt := &owner.Body[j]
			for root := range statementExpressions(stmt) {
				visitPostorder(root, func(e *hir.Expression) { in.expand(e, stmt) })
			}
		}
		if in.serial > 0 {
			changed[owner.ID] = true
		}
	}
	return changed
}

func (in *sourceInliner) requireSource(module string) {
	if module == "" || module == in.program.ModulePath {
		return
	}
	for _, requirement := range in.program.Requirements {
		if requirement.ModulePath == module {
			return
		}
	}
	in.program.Requirements = append(in.program.Requirements, hir.Requirement{Kind: "source", ModulePath: module})
}

// Check effects before loading a body. Cache misses also participate in the
// dependency receipt, since a future build may export a previously absent body.
func (in *sourceInliner) candidate(target inlineTarget, chain []hir.InlineSite) (*sourceInlineCandidate, string) {
	imp := in.imports[target.module]
	if imp.RecordEffect != nil {
		imp.RecordEffect(target.id)
	}
	c := in.candidates[target]
	summary, known := in.effects[target.id]
	if target.module != in.program.ModulePath {
		summary, known = imp.Effects[target.id]
	}
	if !known && c != nil && c.fn.ID != "" {
		summary = AnalyzeEffects(hir.Program{ModulePath: target.module, Functions: []hir.Function{c.fn}}, in.imports)[target.id]
		known = true
	}
	switch {
	case !known:
		return c, "unknown function effects"
	case summary&effectRecursive != 0 || target.module == in.program.ModulePath && target.id == in.owner.ID:
		return c, "recursive call boundary"
	case summary&effectFrame != 0:
		return c, "real frame semantics"
	case summary&effectUnknown != 0:
		return c, "unknown callback or host effects"
	case in.budget < 1 || len(chain) >= 8:
		return c, "call-site growth or depth exceeds budget"
	}
	for _, site := range chain {
		if site.Module == target.module && site.Function == target.id {
			return c, "recursive call boundary"
		}
	}
	if imp.RecordUse != nil && (c == nil || !c.queried) {
		imp.RecordUse(target.id)
	}
	if c == nil {
		c = &sourceInlineCandidate{}
		var ok bool
		if imp.Load != nil {
			c.fn, ok = imp.Load(target.id)
		}
		if ok {
			c.analyze(true)
		} else {
			c.reason = "inline body not exported"
		}
		in.candidates[target] = c
	}
	c.queried = true
	return c, c.reason
}

func (in *sourceInliner) expand(e *hir.Expression, stmt *hir.Statement) {
	if e.Kind != hir.ExprCallDirect {
		return
	}
	chain := stmt.Inline
	caller := inlineTarget{in.program.ModulePath, in.owner.ID}
	if len(chain) != 0 {
		parent := chain[len(chain)-1]
		caller = inlineTarget{parent.Module, parent.Function}
	}
	var site hir.Location
	if e.CallSite != nil {
		site = *e.CallSite
	} else if len(stmt.SourcePoints) != 0 {
		site = stmt.SourcePoints[0]
	}
	target := inlineTarget{e.ModulePath, e.Function}
	if target.module == "" {
		target.module = caller.module
	}
	c, reason := in.candidate(target, chain)
	if reason == "" {
		growth := 32 + 3*len(e.Args) + 4*e.ResultCount
		for _, arg := range e.Args {
			if arg.Kind == hir.ExprLiteral || arg.Kind == hir.ExprZero {
				growth += 8
			}
		}
		if c.callCount == 1 {
			growth += 16
		}
		// A sampled PC can point to the enclosing statement instead of the call.
		hot := in.hotSites[caller]
		if hot[site] || len(stmt.SourcePoints) != 0 && hot[stmt.SourcePoints[0]] {
			growth = maxSourceInlineCost
		}
		if c.cost > min(in.budget, growth) {
			reason = "call-site growth or depth exceeds budget"
		} else if len(e.Args) != len(c.fn.Signature.Params) {
			reason = "argument count mismatch"
		}
	}
	if reason == "" && len(c.roots) != 0 {
		// TypeTable.Add detaches on write. Publish the entire closure only if
		// its named types agree with the caller's existing declarations.
		table := in.program.TypeTable
		closure, err := in.imports[target.module].Types.ReachableTable(c.roots...)
		if err == nil {
			for _, node := range closure.Nodes {
				if _, ok := table.Node(types.Ref(node)); ok {
					continue
				}
				if err = table.Add(node); err != nil {
					break
				}
			}
		}
		if err != nil {
			reason = err.Error()
		} else {
			in.program.TypeTable = table
			c.roots = nil
		}
	}
	if reason == "" {
		in.budget -= c.cost
		in.serial++
		*e = in.inlineBlock(e, c, target.module, chain, site)
	}
	if in.report != nil {
		decision := InlineDecision{
			CallerModule: caller.module, Caller: caller.id, CalleeModule: target.module, Callee: target.id,
			Site: site, Expanded: reason == "", Reason: reason,
		}
		if c != nil {
			decision.Cost = c.cost
		}
		if decision.Expanded {
			decision.Reason = "expanded"
		}
		in.report(decision)
	}
}

func (in *sourceInliner) inlineBlock(e *hir.Expression, candidate *sourceInlineCandidate, module string, chain []hir.InlineSite, site hir.Location) hir.Expression {
	owner, fn := in.owner, &candidate.fn
	imported := module != in.program.ModulePath
	prefix := ".inline." + strconv.Itoa(in.serial) + "."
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
		if imported {
			v.Declaration = nil
		}
		owner.Locals = append(owner.Locals, v)
	}
	size := len(e.Args) + len(fn.ResultLocals) + len(fn.Body)
	if imported {
		size++
	}
	out := hir.Expression{
		Kind: hir.ExprBlock, ResultCount: e.ResultCount, Type: e.Type, ResultTypes: e.ResultTypes,
		Statements: make([]hir.Statement, 0, size),
	}
	for i, arg := range e.Args {
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtStoreLocal, Local: locals[fn.Locals[i].ID], Expr: arg})
	}
	// Named results are activated for every call, including an inline
	// site reached repeatedly by a loop in the caller's physical frame.
	for j, local := range fn.ResultLocals {
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtStoreLocal, Local: locals[local], Expr: hir.Expression{Kind: hir.ExprZero, Type: fn.Signature.Results[j]}})
	}
	if imported {
		in.requireSource(module)
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtInitModule, Module: module})
	}
	exit := prefix + "end"
	var targets []hir.StoreTarget
	if !candidate.directYield {
		targets = make([]hir.StoreTarget, len(fn.Signature.Results))
		for j, typ := range fn.Signature.Results {
			id := prefix + "result." + strconv.Itoa(j)
			owner.Locals = append(owner.Locals, hir.Local{ID: id, Type: typ, Generated: true})
			targets[j] = hir.StoreTarget{Kind: "local", Local: id}
			out.Elements = append(out.Elements, hir.Expression{Kind: hir.ExprLocal, Local: id, Type: typ})
		}
	}
	stack := append(slices.Clip(chain), hir.InlineSite{Module: module, Function: fn.ID, LocalPrefix: prefix, Call: site})
	body := cloneStatements(fn.Body)
	for i := range body {
		s := &body[i]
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
		for i := range s.Targets {
			s.Targets[i].Local = locals[s.Targets[i].Local]
			s.Targets[i].Rebind = false
		}
		for root := range statementExpressions(s) {
			visitPostorder(root, func(x *hir.Expression) {
				if x.Local != "" {
					x.Local = locals[x.Local]
				}
				if x.Kind == hir.ExprCallDirect {
					if x.ModulePath == "" && imported {
						x.ModulePath = module
					}
					in.requireSource(x.ModulePath)
					in.expand(x, s)
				}
			})
		}
		if s.Kind != hir.StmtReturn {
			out.Statements = append(out.Statements, *s)
			continue
		}
		if candidate.directYield {
			s.Kind = hir.StmtYield
			out.Statements = append(out.Statements, *s)
			continue
		}
		if len(s.Results) > 0 {
			if len(s.Results) == 1 {
				s.Kind, s.Expr = hir.StmtStoreResults, s.Results[0]
			} else {
				s.Kind, s.Values = hir.StmtStoreValues, s.Results
			}
			s.Targets, s.Results = targets, nil
			out.Statements = append(out.Statements, *s)
		}
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtJump, Label: exit, Inline: stack})
	}
	if !candidate.directYield {
		out.Statements = append(out.Statements, hir.Statement{Kind: hir.StmtLabel, Label: exit})
	}
	return out
}
