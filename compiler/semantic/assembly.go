package semantic

import (
	"slices"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func asmResults(results []types.TypeRef) ExprInfo {
	info := ExprInfo{Results: results, Mode: ExprMultiValue, Category: Value}
	switch len(results) {
	case 0:
		info.Mode, info.Type = ExprNoValue, types.VoidType()
	case 1:
		info.Mode, info.Type = ExprValue, results[0]
	}
	return info
}

func (a *analyzer) analyzeInstruction(expr *ast.Expression) ExprInfo {
	if expr.Name == "has_ops" {
		return asmResults([]types.TypeRef{types.Builtin(types.PrimitiveBool)})
	}
	scope := a.info.NodeScopes[expr.NodeID]
	var signature types.FunctionSignature
	contract, extension := a.resolveInstruction(expr, scope)
	if extension {
		signature = contract.Signature()
	} else {
		op, _ := bytecode.ParseOpcode(expr.Name)
		descriptor, ok := (bytecode.Instruction{Op: op}).OperationContract()
		if !ok || descriptor.Compute == 0 {
			a.addDiagnostic("semantic.asm.op", "unknown assembly instruction "+expr.Name, expr.Span)
			return ExprInfo{}
		}
		ref, err := a.parser.Parse(descriptor.Signature)
		if err != nil {
			a.addDiagnostic("semantic.asm.type", err.Error(), expr.Span)
			return ExprInfo{}
		}
		signature, _ = a.info.Relations.View(ref).Function()
		a.info.IntrinsicCalls[expr.NodeID] = descriptor
	}
	if len(expr.Args) != len(signature.Params) {
		a.addDiagnostic("semantic.asm.arity", "wrong operand count for "+expr.Name, expr.Span)
	} else {
		targets := make([]types.TypeRef, len(signature.Params))
		for i, param := range signature.Params {
			targets[i] = param.Type
			if extension && contract.Inputs[i].Immediate {
				if _, ok := a.evaluateConstantExpression(expr.Args[i], scope); !ok {
					a.addDiagnostic("semantic.asm.immediate", "expected constant operand", expr.Args[i].Span)
				}
			}
		}
		a.validateAssignments(expr.Args, targets)
	}
	a.info.Calls[expr.NodeID] = CallInfo{Kind: CallIntrinsic, Signature: signature}
	return asmResults(signature.Results)
}

func (a *analyzer) analyzeAssemblyBlock(expr *ast.Expression, scope ScopeID) {
	var results []types.TypeRef
	for i := range expr.AsmBlocks {
		block := &expr.AsmBlocks[i]
		a.analyzeBlock(block, scope, true)
		var check func(ast.Statement)
		check = func(s ast.Statement) {
			switch s.Kind {
			case ast.StmtReturn:
				a.addDiagnostic("semantic.asm.return", "use yield to return from an assembly expression", s.Span)
			case ast.StmtAssign:
				for _, lhs := range s.Left {
					if lhs.Kind != ast.ExprIdent {
						continue
					}
					obj, ok := a.info.Objects[a.info.Uses[lhs.NodeID]]
					if !ok {
						continue
					}
					for parent := scope; parent != 0; parent = a.info.Scopes[parent].Parent {
						if parent == obj.Scope {
							a.addDiagnostic("semantic.asm.assignment", "assign assembly results through yield", lhs.Span)
							break
						}
					}
				}
			case ast.StmtYield:
				found := a.expressionListTypes(s.Results)
				if results == nil {
					results = append([]types.TypeRef{}, found...)
				} else if len(found) != len(results) {
					a.addDiagnostic("semantic.asm.yield", "inconsistent assembly result count", s.Span)
				} else {
					a.validateAssignments(s.Results, results)
				}
			}
			for _, nested := range s.Body.Stmts {
				check(nested)
			}
			for _, c := range s.Cases {
				for _, nested := range c.Body.Stmts {
					check(nested)
				}
			}
			for _, nested := range []*ast.Statement{s.Init, s.Post, s.Else} {
				if nested != nil {
					check(*nested)
				}
			}
		}
		for _, s := range block.Stmts {
			check(s)
		}
	}
	a.info.Exprs[expr.NodeID] = asmResults(results)
}

func walkAssemblyBody(block ast.BlockStmt, visit func(*ast.Expression)) {
	ast.WalkBlockExpressions(&block, func(e *ast.Expression) bool {
		visit(e)
		return e.Kind != ast.ExprFunc && !(e.Kind == ast.ExprAssembly && len(e.AsmBlocks) == 2)
	})
}

func (a *analyzer) resolveAssembly(program *ast.Program) {
	requirements := make(map[ObjectID][]string)
	callers := make(map[ObjectID][]ObjectID)
	var query []*ast.Expression
	used := map[ast.NodeID]bool{}
	// An explicit specialization refers to the same template during source
	// analysis. The second analysis sees the concrete, rewritten target.
	base := func(e *ast.Expression) *ast.Expression {
		if e != nil && (e.Kind == ast.ExprIndex || e.Kind == ast.ExprIndexList) && e.Operand != nil {
			return e.Operand
		}
		return e
	}
	accumulate := func(expr *ast.Expression, ops []string) []string {
		if key := a.info.InstructionUses[expr.NodeID]; expr.Kind == ast.ExprInstruction && key != "" {
			ops = append(ops, key)
		}
		if d, ok := a.info.IntrinsicCalls[expr.NodeID]; ok && d.Compute != 0 {
			ops = append(ops, d.Compute.String())
		}
		if expr.Kind == ast.ExprCall && expr.Callee != nil {
			selection := a.info.Selections[base(expr.Callee).NodeID]
			if member, ok := a.dependencies[selection.ModulePath][selection.Name]; ok {
				ops = append(ops, member.RequiredOps...)
			}
		}
		return ops
	}
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			if decl.Func == nil || !decl.Func.Assembly {
				continue
			}
			id := a.info.Functions[decl.Func.NodeID]
			ops := []string{}
			walkAssemblyBody(decl.Func.Body, func(e *ast.Expression) {
				ops = accumulate(e, ops)
				if e.Kind == ast.ExprCall && e.Callee != nil {
					target := a.info.Uses[base(e.Callee).NodeID]
					if target != "" {
						callers[target] = append(callers[target], id)
					}
				}
			})
			slices.Sort(ops)
			requirements[id] = slices.Compact(ops)
		}
	}
	var queue []ObjectID
	for id := range requirements {
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, caller := range callers[id] {
			before := len(requirements[caller])
			requirements[caller] = append(requirements[caller], requirements[id]...)
			slices.Sort(requirements[caller])
			requirements[caller] = slices.Compact(requirements[caller])
			if len(requirements[caller]) > before {
				queue = append(queue, caller)
			}
		}
	}
	a.info.AssemblyFunctions = requirements
	a.info.OpSets = make(map[ast.NodeID][]string)
	ast.WalkExpressions(program, func(e *ast.Expression) {
		if e.Kind == ast.ExprAssembly && len(e.AsmBlocks) == 2 {
			ops := []string{}
			walkAssemblyBody(e.AsmBlocks[0], func(child *ast.Expression) {
				ops = accumulate(child, ops)
				if child.Callee != nil {
					ops = append(ops, requirements[a.info.Uses[base(child.Callee).NodeID]]...)
				}
			})
			slices.Sort(ops)
			a.info.OpSets[e.NodeID] = slices.Compact(ops)
		}
		if e.Kind == ast.ExprInstruction && e.Name == "has_ops" {
			query = append(query, e)
		}
		if e.Kind != ast.ExprCall || e.Callee == nil {
			return
		}
		used[base(e.Callee).NodeID] = true
		selection := a.info.Selections[e.Callee.NodeID]
		if selection.ModulePath == "vm/asm" && selection.Name == "Has" {
			query = append(query, e)
		}
	})
	for _, e := range query {
		ops := []string{}
		if len(e.Args) == 0 {
			a.addDiagnostic("semantic.asm.query", "has_ops requires an instruction, group or assembly function", e.Span)
		}
		for _, operand := range e.Args {
			arg := base(&operand)
			if key := a.info.InstructionUses[arg.NodeID]; key != "" {
				ops = append(ops, key)
				continue
			}
			if target, ok := requirements[a.info.Uses[arg.NodeID]]; ok {
				used[arg.NodeID] = true
				ops = append(ops, target...)
				continue
			}
			selection := a.info.Selections[arg.NodeID]
			if target := a.dependencies[selection.ModulePath][selection.Name]; target.RequiredOps != nil {
				used[arg.NodeID] = true
				ops = append(ops, target.RequiredOps...)
				continue
			}
			if selection.ModulePath == "vm/asm" {
				if group := bytecode.OperationGroup(selection.Name); group != nil {
					ops = append(ops, group...)
					continue
				}
			}
			name, err := strconv.Unquote(arg.Literal)
			if value, ok := a.info.Constants[arg.NodeID]; ok && value.IsString {
				name, err = value.Text, nil
			}
			op, ok := bytecode.ParseOpcode(name)
			if err != nil || !ok {
				a.addDiagnostic("semantic.asm.query", "expected a known instruction, group or assembly function", arg.Span)
				continue
			}
			if spec, _ := bytecode.OpcodeSpecFor(op); spec.Extension != "" {
				ops = append(ops, name)
			}
		}
		slices.Sort(ops)
		a.info.OpSets[e.NodeID] = slices.Compact(ops)
	}
	ast.WalkExpressions(program, func(e *ast.Expression) {
		if used[e.NodeID] {
			return
		}
		s := a.info.Selections[e.NodeID]
		if len(requirements[a.info.Uses[e.NodeID]]) != 0 || len(a.dependencies[s.ModulePath][s.Name].RequiredOps) != 0 || s.ModulePath == "vm/asm" && s.Name == "Has" {
			a.addDiagnostic("semantic.asm.reference", "assembly target requires a direct call or capability query", e.Span)
		}
	})
}
