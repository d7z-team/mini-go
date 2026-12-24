package semantic

import (
	"fmt"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

// InstructionExport carries the typed declaration across a package boundary.
func InstructionExport(table *types.TypeTable, c bytecode.InstructionContract) DependencyExport {
	module, name, _ := bytecode.SplitInstructionKey(c.Key)
	return DependencyExport{Kind: ObjectInstruction, Name: name, ModulePath: module, ID: c.Key, Type: types.FormatSignature(table, c.Signature()), Instruction: &c}
}

var instructionClauseArity = map[string]int{
	"version": 1, "cost": 1, "limit": 2, "imm": 1, "write": 1, "read": 1, "overlap": 1,
}

func (a *analyzer) declareInstruction(decl *ast.Decl, scope ScopeID) {
	d := decl.Instruction
	name := d.NameID.Text
	report := func(msg string) { a.addDiagnostic("semantic.asm.declaration", msg, d.NameID.Span) }
	key := a.info.ModulePath + "#" + name
	if _, _, ok := bytecode.SplitInstructionKey(key + "@1"); !ok {
		report("reserved or invalid instruction name " + name)
		return
	}
	if _, exists := a.info.Scopes[a.info.PackageScope].Objects[name]; exists {
		report("duplicate instruction " + name)
		return
	}
	local := a.newScope(ScopeFunction, decl.NodeID, scope)
	sig := a.bindSignature(local, nil, d.Params, d.Results)
	if sig.Variadic || !validFunctionSignature(sig) {
		report("invalid instruction signature")
		return
	}
	c := bytecode.InstructionContract{Outputs: sig.Results, Inputs: make([]bytecode.InstructionInput, len(d.Params))}
	names := make(map[string]int, len(d.Params))
	for i, p := range d.Params {
		if p.Name == "" || p.Name == "_" {
			a.addDiagnostic("semantic.asm.input", "instruction inputs require names", p.Span)
			return
		}
		names[p.Name] = i
		c.Inputs[i].Type = sig.Params[i].Type
	}
	var version uint32
	for i := range d.Clauses {
		clause := &d.Clauses[i]
		args := clause.Args
		fail := func(msg string) { a.addDiagnostic("semantic.asm.constraint", msg, clause.Span) }
		if len(args) != instructionClauseArity[clause.Name] || len(args) == 0 {
			fail("invalid instruction constraint " + clause.Name)
			return
		}
		var value uint32
		switch clause.Name {
		case "version", "cost", "limit":
			e := &args[len(args)-1]
			a.analyzeExpr(e, scope)
			v, ok := a.evaluateConstantExpression(*e, scope)
			n, integer := v.Int64()
			if !ok || !integer || n <= 0 || n > 1<<32-1 {
				fail("expected a positive uint32 constant")
				return
			}
			value = uint32(n)
		case "overlap":
			if c.Snapshot || args[0].Kind != ast.ExprIdent || args[0].Name != "snapshot" {
				fail("expected overlap snapshot once")
				return
			}
			c.Snapshot = true
			continue
		}
		if clause.Name == "version" || clause.Name == "cost" {
			dest := &version
			if clause.Name == "cost" {
				dest = &c.Cost
			}
			if *dest != 0 {
				fail("duplicate " + clause.Name)
				return
			}
			*dest = value
			continue
		}
		root := &args[0]
		var selectors []*ast.Expression
		for root.Kind == ast.ExprSelector && root.Operand != nil {
			selectors = append(selectors, root)
			root = root.Operand
		}
		index, found := names[root.Name]
		if root.Kind != ast.ExprIdent || !found || len(selectors) > 0 && clause.Name != "read" && clause.Name != "write" {
			fail("expected an input name or field path")
			return
		}
		a.analyzeExpr(root, local)
		in := &c.Inputs[index]
		switch clause.Name {
		case "limit":
			if in.Limit != 0 {
				fail("duplicate limit")
				return
			}
			in.Limit = value
		case "imm":
			if in.Immediate {
				fail("duplicate immediate")
				return
			}
			in.Immediate = true
		case "read", "write":
			if len(selectors) == 0 {
				if in.Write || clause.Name == "read" {
					fail("expected a field projection or a single write")
					return
				}
				in.Write = true
				continue
			}
			f := bytecode.InstructionField{Write: clause.Name == "write"}
			t := in.Type
			view := a.info.Relations.View(t)
			if node, ok := a.typeNode(view.Underlying()); ok && node.Kind == types.Instance {
				t, _ = a.layoutUnderlying(node)
				view = a.info.Relations.View(t)
			}
			switch view.Shape() {
			case types.Slice, types.Pointer:
				t, _ = view.Elem()
			case types.Array:
				_, t, _ = view.Array()
			}
			for _, e := range slices.Backward(selectors) {
				if shape := a.info.Relations.View(t).Shape(); shape != types.Struct && shape != types.Instance {
					fail("field path must stay in inline storage")
					return
				}
				cand, ok := a.lookupSelector(t, e.Field, false)
				s := cand.selection
				if !ok || cand.ambiguous || cand.inaccessible || s.Kind != SelectionField || len(s.Index) != 1 {
					fail("invalid field " + e.Field)
					return
				}
				f.Path = append(f.Path, uint32(s.Index[0]))
				a.info.Selections[e.NodeID] = s
				a.info.NodeScopes[e.NodeID] = local
				a.info.Exprs[e.NodeID] = ExprInfo{Mode: ExprValue, Type: s.Type}
				t = s.Type
			}
			in.Fields = append(in.Fields, f)
		}
	}
	if version == 0 || c.Cost == 0 {
		report("instruction requires version and cost")
		return
	}
	for i := range c.Inputs {
		slices.SortFunc(c.Inputs[i].Fields, func(a, b bytecode.InstructionField) int { return slices.Compare(a.Path, b.Path) })
	}
	c.Key = fmt.Sprintf("%s@%d", key, version)
	// CheckMaterialized recomputes the fingerprint with concrete named types.
	digest, err := bytecode.InstructionFingerprint(a.info.TypeTable, c, a.layoutUnderlying)
	if err != nil {
		report(err.Error())
		return
	}
	c.Fingerprint = digest
	a.info.Instructions[key] = c
	fn := a.storeFunctionType(decl.NodeID, "instruction", sig)
	a.declare(a.info.PackageScope, ObjectInstruction, name, decl.NodeID, fn, false, false)
	id := a.info.Scopes[a.info.PackageScope].Objects[name]
	obj := a.info.Objects[id]
	obj.Exported = true
	obj.ModulePath = a.info.ModulePath
	a.info.Objects[id] = obj
}

// Resolve only in instruction position or an argument of the bound vm/asm.Has.
func (a *analyzer) resolveInstruction(e *ast.Expression, scope ScopeID) (bytecode.InstructionContract, bool) {
	module, name := a.info.ModulePath, e.Name
	if a.definitionModule != "" {
		module = a.definitionModule
	}
	if e.Kind == ast.ExprSelector {
		name = e.Field
	}
	if e.Operand != nil {
		if e.Operand.Kind != ast.ExprIdent {
			return bytecode.InstructionContract{}, false
		}
		obj, ok := a.info.Lookup(scope, e.Operand.Name)
		if !ok || obj.Kind != ObjectImport {
			return bytecode.InstructionContract{}, false
		}
		module = obj.ImportPath
		if e.Kind == ast.ExprInstruction {
			_, name, _ = strings.Cut(name, ".")
		}
	} else if obj, ok := a.info.Lookup(scope, name); module == a.info.ModulePath && ok && obj.Kind != ObjectInstruction {
		return bytecode.InstructionContract{}, false
	}
	c, ok := a.info.Instructions[module+"#"+name]
	if !ok {
		return c, false
	}
	if e.Operand != nil {
		a.analyzeExpr(e.Operand, scope)
		a.info.Selections[e.NodeID] = Selection{Kind: SelectionPackageMember, ModulePath: module, Name: name, Signature: c.Signature()}
	} else if module == a.info.ModulePath {
		a.info.Uses[e.NodeID] = a.info.Scopes[a.info.PackageScope].Objects[name]
	}
	a.info.InstructionUses[e.NodeID] = c.Key
	return c, true
}
