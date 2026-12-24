package specialize

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (s *genericSpecializer) rewriteDecl(decl *ast.Decl, substitutions map[string]ast.TypeExpr) {
	if s.context != nil && s.context.Err() != nil {
		return
	}
	switch decl.Kind {
	case ast.DeclConst:
		s.rewriteValueDecl(decl.Const, decl.NodeID, substitutions)
	case ast.DeclVar:
		s.rewriteValueDecl(decl.Var, decl.NodeID, substitutions)
	case ast.DeclType:
		s.rewriteType(&decl.Type.Type, substitutions)
	case ast.DeclInstruction:
		d := decl.Instruction
		for _, fields := range [][]ast.Field{d.Params, d.Results} {
			for i := range fields {
				s.rewriteType(&fields[i].Type, substitutions)
			}
		}
	case ast.DeclFunc:
		s.rewriteFunc(decl.Func, substitutions)
	}
}

func (s *genericSpecializer) rewriteValueDecl(decl *ast.ValueDecl, node ast.NodeID, substitutions map[string]ast.TypeExpr) {
	s.rewriteType(&decl.Type, substitutions)
	for i := range decl.Values {
		if decl.Type.Kind != ast.TypeInvalid {
			s.rewriteGenericFunctionValue(&decl.Values[i], decl.Type, substitutions)
		}
		s.rewriteExpr(&decl.Values[i], substitutions)
	}
	if decl.Type.Kind != ast.TypeInvalid && s.activeAlias == "" {
		return
	}
	var inferred []ast.TypeExpr
	if decl.Type.Kind == ast.TypeInvalid {
		inferred = s.assignmentTypes(decl.Values, len(decl.Names), substitutions)
	}
	for i, name := range decl.Names {
		typ := decl.Type
		if i < len(inferred) {
			typ = inferred[i]
		}
		s.bindLocal(name, node, typ)
	}
}

func (s *genericSpecializer) rewriteFunc(decl *ast.FuncDecl, substitutions map[string]ast.TypeExpr) {
	if decl.Receiver != nil {
		s.rewriteType(&decl.Receiver.Type, substitutions)
	}
	for i := range decl.Params {
		s.rewriteType(&decl.Params[i].Type, substitutions)
	}
	for i := range decl.Results {
		s.rewriteType(&decl.Results[i].Type, substitutions)
	}
	outer := s.templateScopes
	if s.activeAlias != "" {
		s.templateScopes = append(s.templateScopes, nil)
		if decl.Receiver != nil {
			s.bindTemplateLocal(decl.Receiver.Name, decl.Receiver.Type)
		}
		for _, fields := range [][]ast.Field{decl.Params, decl.Results} {
			for _, field := range fields {
				s.bindTemplateLocal(field.Name, field.Type)
			}
		}
	}
	previousResults := s.resultFields
	s.resultFields = decl.Results
	s.rewriteBlock(&decl.Body, substitutions)
	s.resultFields = previousResults
	s.templateScopes = outer
}

func (s *genericSpecializer) rewriteType(typ *ast.TypeExpr, substitutions map[string]ast.TypeExpr) {
	if typ == nil || typ.Kind == ast.TypeInvalid {
		return
	}
	if typ.Kind == ast.TypeName {
		object := s.info.Objects[s.info.Uses[typ.NodeID]]
		if replacement, ok := substitutions[typ.Name]; ok && (s.activeAlias != "" || object.Kind == check.ObjectTypeParam || typ.NodeID == 0) {
			span, nodeID := typ.Span, typ.NodeID
			*typ = cloneGenericType(replacement)
			typ.Span, typ.NodeID = span, nodeID
			return
		}
		if object.Kind == check.ObjectType && object.Name == typ.Name && object.Type.Kind == types.Named {
			if name := s.liftedTypes[string(object.Type.Named.DeclID)]; name != "" {
				typ.Name = name
				return
			}
		}
		if s.activeAlias != "" && typ.NodeID == 0 && !strings.Contains(typ.Name, ".") {
			if _, ok := s.activeNamedTypes[typ.Name]; ok {
				typ.Name = s.activeAlias + "." + typ.Name
			}
		}

		return
	}
	s.rewriteType(typ.Base, substitutions)
	for i := range typ.TypeArgs {
		s.rewriteType(&typ.TypeArgs[i], substitutions)
	}
	if typ.Kind == ast.TypeInstance && typ.Base != nil && typ.Base.Kind == ast.TypeName {
		name := typ.Base.Name
		object := s.info.Objects[s.info.Uses[typ.Base.NodeID]]
		if s.activeAlias != "" || object.ID == "" || object.Scope == s.info.PackageScope || object.Kind == check.ObjectImport || object.ExportName != "" {
			if generated := s.instantiate(s.types, name, typ.TypeArgs, typ.Span); generated != "" {
				*typ = ast.TypeExpr{NodeID: typ.NodeID, Kind: ast.TypeName, Name: generated, Span: typ.Span}
				return
			}
		}
	}
	s.rewriteType(typ.Elem, substitutions)
	s.rewriteType(typ.Key, substitutions)
	if typ.Len != nil {
		s.rewriteExpr(typ.Len, substitutions)
	}
	for i := range typ.Params {
		s.rewriteType(&typ.Params[i].Type, substitutions)
	}
	for i := range typ.Results {
		s.rewriteType(&typ.Results[i].Type, substitutions)
	}
	for i := range typ.Fields {
		field := &typ.Fields[i]
		embeddedName := field.Type.BaseName()
		name := field.Name
		if name == "" {
			name = embeddedName
		}
		if field.PackagePath == "" && s.activeAlias != "" && !token.IsExportedName(name) {
			field.PackagePath = s.info.ModulePath
			if owner := s.importPaths[s.activeAlias]; owner != "" {
				field.PackagePath = owner
			}
		}
		s.rewriteType(&field.Type, substitutions)
		if field.Name == "" && field.EmbeddedName == "" && embeddedName != field.Type.BaseName() {
			field.EmbeddedName = embeddedName
		}
	}
	for i := range typ.Methods {
		method := &typ.Methods[i]
		if method.DefinitionModule == "" && s.activeAlias != "" && !token.IsExportedName(method.Name) {
			method.DefinitionModule = s.info.ModulePath
			if owner := s.importPaths[s.activeAlias]; owner != "" {
				method.DefinitionModule = owner
			}
		}
		s.rewriteFunc(&typ.Methods[i], substitutions)
	}
	for i := range typ.Embeds {
		s.rewriteType(&typ.Embeds[i], substitutions)
	}
	for i := range typ.Terms {
		s.rewriteType(&typ.Terms[i].Type, substitutions)
	}
}

func (s *genericSpecializer) rewriteBlock(block *ast.BlockStmt, substitutions map[string]ast.TypeExpr) {
	if len(block.Stmts) == 0 {
		return
	}
	// Imported node IDs belong to the defining package. Track rewritten
	// locals in lexical scope without indexing the caller's object table.
	outer := s.templateScopes
	if s.activeAlias != "" {
		s.templateScopes = append(s.templateScopes, nil)
	}
	for i := range block.Stmts {
		s.rewriteStmt(&block.Stmts[i], substitutions)
	}
	s.templateScopes = outer
}

func (s *genericSpecializer) bindTemplateLocal(name string, typ ast.TypeExpr) {
	if name == "" || name == "_" {
		return
	}
	i := len(s.templateScopes) - 1
	if s.templateScopes[i] == nil {
		s.templateScopes[i] = make(map[string]ast.TypeExpr)
	}
	s.templateScopes[i][name] = typ
}

func (s *genericSpecializer) bindLocal(name string, node ast.NodeID, typ ast.TypeExpr) {
	if s.activeAlias != "" {
		s.bindTemplateLocal(name, typ)
		return
	}
	if typ.Kind == ast.TypeInvalid {
		return
	}
	for _, id := range s.info.Defs[node] {
		if s.info.Objects[id].Name == name {
			s.valueTypes[id] = typ
		}
	}
}

func (s *genericSpecializer) rewriteStmt(stmt *ast.Statement, substitutions map[string]ast.TypeExpr) {
	if stmt == nil {
		return
	}
	outer := s.templateScopes
	if s.activeAlias != "" && (stmt.Init != nil || stmt.Range != nil) {
		s.templateScopes = append(s.templateScopes, nil)
	}
	for i := range stmt.Decls {
		decl := &stmt.Decls[i]
		s.rewriteDecl(decl, substitutions)
		if decl.Kind != ast.DeclType || decl.Type.Alias || len(s.activeDecl) != 0 {
			continue
		}
		for _, id := range s.info.Defs[decl.NodeID] {
			object := s.info.Objects[id]
			if object.Kind == check.ObjectType && object.Name == decl.Type.Name {
				s.localTypes[string(object.Type.Named.DeclID)] = localTypeDeclaration{decl.Type, s.currentFile, decl.Span}
				break
			}
		}
	}
	s.rewriteStmt(stmt.Init, substitutions)
	s.rewriteExpr(stmt.Expr, substitutions)
	for i := range stmt.Left {
		s.rewriteExpr(&stmt.Left[i], substitutions)
	}
	if len(stmt.Left) == len(stmt.Right) {
		for i := range stmt.Right {
			// Newly declared variables obtain their concrete type from the
			// rewritten initializer, not its provisional generic source type.
			if len(s.info.Defs[stmt.Left[i].NodeID]) != 0 {
				continue
			}
			if target, ok := s.expressionType(stmt.Left[i], substitutions); ok {
				if stmt.Kind == ast.StmtSend {
					target = s.underlyingTypeExpr(target, map[string]bool{})
					if target.Kind == ast.TypeChan && target.Elem != nil {
						target = *target.Elem
					}
				}
				s.rewriteGenericFunctionValue(&stmt.Right[i], target, substitutions)
			}
		}
	}
	for i := range stmt.Right {
		s.rewriteExpr(&stmt.Right[i], substitutions)
	}
	if stmt.Kind == ast.StmtAssign && stmt.Op == ":=" {
		valueTypes := s.assignmentTypes(stmt.Right, len(stmt.Left), substitutions)
		for i := range stmt.Left {
			target := &stmt.Left[i]
			if target.Kind != ast.ExprIdent {
				continue
			}
			var typ ast.TypeExpr
			if i < len(valueTypes) {
				typ = valueTypes[i]
			}
			s.bindLocal(target.Name, target.NodeID, typ)
		}
	}

	s.rewriteExpr(stmt.Cond, substitutions)
	s.rewriteStmt(stmt.Post, substitutions)
	s.rewriteStmt(stmt.Else, substitutions)
	s.rewriteExpr(stmt.Key, substitutions)
	s.rewriteExpr(stmt.Value, substitutions)
	s.rewriteExpr(stmt.Range, substitutions)
	if stmt.Range != nil && stmt.Op == ":=" {
		var yielded []ast.Field
		if seq, ok := s.expressionType(*stmt.Range, substitutions); ok {
			fn := s.underlyingTypeExpr(seq, map[string]bool{})
			if fn.Kind == ast.TypeFunc && len(fn.Params) == 1 {
				yielded = s.underlyingTypeExpr(fn.Params[0].Type, map[string]bool{}).Params
			}
		}
		for i, target := range []*ast.Expression{stmt.Key, stmt.Value} {
			if target == nil {
				continue
			}
			var typ ast.TypeExpr
			if i < len(yielded) {
				typ = yielded[i].Type
			}
			s.bindLocal(target.Name, target.NodeID, typ)
		}
	}
	s.rewriteBlock(&stmt.Body, substitutions)
	if stmt.TypeSwitch && len(substitutions) != 0 {
		stmt.TypeSwitchInstantiated = true
	}
	for i := range stmt.Cases {
		clause := &stmt.Cases[i]
		for j := range clause.Values {
			s.rewriteExpr(&clause.Values[j], substitutions)
		}
		for j := range clause.Types {
			s.rewriteType(&clause.Types[j], substitutions)
		}
		enclosing := s.templateScopes
		if s.activeAlias != "" && (clause.Comm != nil || stmt.TypeSwitchName != "") {
			s.templateScopes = append(s.templateScopes, nil)
			if stmt.TypeSwitchName != "" {
				var typ ast.TypeExpr
				if len(clause.Types) == 1 && !clause.Nil {
					typ = clause.Types[0]
				}
				s.bindTemplateLocal(stmt.TypeSwitchName, typ)
			}
		}
		s.rewriteStmt(clause.Comm, substitutions)
		s.rewriteBlock(&clause.Body, substitutions)
		s.templateScopes = enclosing
	}
	for i := range stmt.Results {
		if i < len(s.resultFields) {
			s.rewriteGenericFunctionValue(&stmt.Results[i], s.resultFields[i].Type, substitutions)
		}
		s.rewriteExpr(&stmt.Results[i], substitutions)
	}
	s.templateScopes = outer
}

func (s *genericSpecializer) rewriteExpr(expr *ast.Expression, substitutions map[string]ast.TypeExpr) {
	if expr == nil || expr.Kind == ast.ExprInvalid {
		return
	}
	for i := range expr.AsmBlocks {
		s.rewriteBlock(&expr.AsmBlocks[i], substitutions)
	}
	if expr.FunctionID != "" {
		s.rewriteType(expr.Type, substitutions)
		return
	}
	if s.rewriteGenericMethodCall(expr, substitutions) {
		return
	}
	if expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprIndexList {
		if name, receiver, args := s.prepareGenericMethod(*expr, substitutions); name != "" && len(args) == len(s.functions[name].typeParams) {
			if generated := s.instantiate(s.functions, name, args, expr.Span); generated != "" {
				s.bindMethodValue(expr, generated, receiver)
			}
			return
		}
	}
	if expr.Kind == ast.ExprCall && s.activeAlias != "" && expr.Callee != nil && expr.Callee.Kind == ast.ExprIdent && len(expr.Args) == 1 {
		if replacement, ok := substitutions[expr.Callee.Name]; ok {
			s.rewriteExpr(&expr.Args[0], substitutions)
			operand := expr.Args[0]
			target := cloneGenericType(replacement)
			*expr = ast.Expression{NodeID: expr.NodeID, Kind: ast.ExprConvert, Type: &target, Operand: &operand, Span: expr.Span}
			return
		}
	}
	if expr.Kind == ast.ExprIdent {
		object := s.info.Objects[s.info.Uses[expr.NodeID]]
		if replacement, ok := substitutions[expr.Name]; ok && (s.activeAlias != "" || object.Kind == check.ObjectTypeParam) {
			expr.Name = "type"
			target := cloneGenericType(replacement)
			expr.Type = &target
			expr.Type.Span = expr.Span
			return
		}
	}
	s.rewriteType(expr.Type, substitutions)
	if s.activeAlias == "" && len(expr.Args) == 1 {
		if call := s.info.Calls[expr.NodeID]; call.Kind == check.CallConversion {
			target := s.sourceTypeExpr(call.Target, expr.Span)
			s.rewriteGenericFunctionValue(&expr.Args[0], target, substitutions)
			if call.Target.Kind == types.TypeParameter {
				s.rewriteExpr(&expr.Args[0], substitutions)
				s.rewriteType(&target, substitutions)
				operand := expr.Args[0]
				*expr = ast.Expression{NodeID: expr.NodeID, Kind: ast.ExprConvert, Span: expr.Span, Type: &target, Operand: &operand}
				return
			}
		}
	}
	if expr.Kind == ast.ExprComposite {
		s.rewriteCompositeFunctionValues(expr, substitutions)
	}
	if expr.Kind == ast.ExprCall && expr.Callee != nil {
		name := s.genericUseName(*expr.Callee)
		if generic, ok := s.functions[name]; ok {
			for i := range expr.Args {
				s.rewriteExpr(&expr.Args[i], substitutions)
			}
			explicit := explicitTypeArgs(*expr.Callee, substitutions)
			if s.activeAlias == "" {
				if instance, found := s.info.Instances[expr.Callee.NodeID]; found && len(instance.TypeArgs) == len(explicit) {
					for i, ref := range instance.TypeArgs {
						if s.info.TypeExact(ref) {
							explicit[i] = s.sourceTypeExpr(s.info.Relations.ResolveAlias(ref), explicit[i].Span)
						}
					}
				}
			}
			typeArgs, inferred := s.inferTypeArgs(generic, *expr, substitutions, explicit)
			if !inferred {
				s.addDiagnostic("compiler.generic.inference", "cannot infer type arguments for "+name, expr.Span)
				return
			}
			s.rewriteCallArgumentContexts(expr.Args, generic.decl.Func.Params, bindTypeArgs(generic.typeParams, typeArgs), expr.Ellipsis)
			if generated := s.instantiate(s.functions, name, typeArgs, expr.Span); generated != "" {
				expr.Callee = &ast.Expression{NodeID: expr.Callee.NodeID, Kind: ast.ExprIdent, Name: generated, Span: expr.Callee.Span}
				s.setGeneratedCallResult(expr, generated)
			}
			return
		}
		s.rewriteSemanticCallArgumentContexts(expr, substitutions)
	}
	s.rewriteExpr(expr.Left, substitutions)
	s.rewriteExpr(expr.Right, substitutions)
	s.rewriteExpr(expr.Operand, substitutions)
	s.rewriteExpr(expr.Callee, substitutions)
	for i := range expr.Args {
		s.rewriteExpr(&expr.Args[i], substitutions)
	}
	s.rewriteExpr(expr.Index, substitutions)
	s.rewriteExpr(expr.Start, substitutions)
	s.rewriteExpr(expr.End, substitutions)
	s.rewriteExpr(expr.Max, substitutions)
	for i := range expr.Items {
		s.rewriteExpr(expr.Items[i].Key, substitutions)
		s.rewriteExpr(&expr.Items[i].Value, substitutions)
	}
	if expr.Kind == ast.ExprFunc {
		s.rewriteFunc(expr.Func, substitutions)
	}
	if (expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprIndexList) && expr.Operand != nil {
		name := s.genericUseName(*expr.Operand)
		typeArgs := explicitTypeArgs(*expr, substitutions)
		if len(typeArgs) != 0 {
			if generated := s.instantiate(s.functions, name, typeArgs, expr.Span); generated != "" {
				*expr = ast.Expression{NodeID: expr.NodeID, Kind: ast.ExprIdent, Name: generated, Span: expr.Span}
				return
			}
			if generated := s.instantiate(s.types, name, typeArgs, expr.Span); generated != "" {
				*expr = ast.Expression{NodeID: expr.NodeID, Kind: ast.ExprIdent, Name: generated, Type: &ast.TypeExpr{Kind: ast.TypeName, Name: generated, Span: expr.Span}, Span: expr.Span}
				return
			}
		}
	}
}

func explicitTypeArgs(expr ast.Expression, substitutions map[string]ast.TypeExpr) []ast.TypeExpr {
	if (expr.Kind != ast.ExprIndex && expr.Kind != ast.ExprIndexList) || expr.Operand == nil {
		return nil
	}
	if expr.Kind == ast.ExprIndex && expr.Index != nil {
		typ, ok := genericExprType(*expr.Index, substitutions)
		if !ok {
			return nil
		}
		return []ast.TypeExpr{typ}
	}
	typeArgs := make([]ast.TypeExpr, 0, len(expr.Args))
	for _, arg := range expr.Args {
		typ, ok := genericExprType(arg, substitutions)
		if !ok {
			return nil
		}
		typeArgs = append(typeArgs, typ)
	}
	return typeArgs
}
