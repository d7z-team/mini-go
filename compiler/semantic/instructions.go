package semantic

import (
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
	c := bytecode.InstructionContract{Key: key + "@1", Outputs: sig.Results, Inputs: make([]types.TypeRef, len(sig.Params))}
	for i, param := range sig.Params {
		c.Inputs[i] = param.Type
	}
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

// Resolve the symbol in instruction position or a direct argument of vm/asm.Has.
func (a *analyzer) resolveInstruction(e *ast.Expression, scope ScopeID) (bytecode.InstructionContract, bool) {
	if e.Kind != ast.ExprInstruction && e.Kind != ast.ExprIdent && e.Kind != ast.ExprSelector {
		return bytecode.InstructionContract{}, false
	}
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

func (a *analyzer) analyzeInstructionQuery(expr *ast.Expression, scope ScopeID) {
	if len(expr.Args) == 0 || expr.Ellipsis {
		a.addDiagnostic("semantic.asm.query", "asm.Has expects instruction symbols", expr.Span)
	}
	ops := make([]string, 0, len(expr.Args))
	for i := range expr.Args {
		arg := &expr.Args[i]
		contract, ok := a.resolveInstruction(arg, scope)
		if !ok {
			a.addDiagnostic("semantic.asm.query", "expected an instruction symbol", arg.Span)
			continue
		}
		ops = append(ops, contract.Key)
		a.info.Exprs[arg.NodeID] = ExprInfo{Mode: ExprValue, Type: types.AnyType()}
	}
	slices.Sort(ops)
	a.info.OpSets[expr.NodeID] = slices.Compact(ops)
	a.info.Exprs[expr.NodeID] = ExprInfo{Mode: ExprValue, Category: Value, Type: types.Builtin(types.PrimitiveBool)}
}

func (a *analyzer) analyzeInstruction(expr *ast.Expression) ExprInfo {
	scope := a.info.NodeScopes[expr.NodeID]
	contract, ok := a.resolveInstruction(expr, scope)
	if !ok {
		a.addDiagnostic("semantic.asm.op", "unknown assembly instruction "+expr.Name, expr.Span)
		return ExprInfo{}
	}
	signature := contract.Signature()
	if len(expr.Args) != len(signature.Params) {
		a.addDiagnostic("semantic.asm.arity", "wrong operand count for "+expr.Name, expr.Span)
	} else {
		a.validateAssignments(expr.Args, contract.Inputs)
	}
	a.info.Calls[expr.NodeID] = CallInfo{Kind: CallIntrinsic, Signature: signature}
	return a.callResults(ExprInfo{Category: Value}, signature.Results)
}
