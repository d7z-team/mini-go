package specialize

import (
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (s *genericSpecializer) inferTypeArgs(generic genericDecl, call ast.Expression, substitutions map[string]ast.TypeExpr, explicit []ast.TypeExpr) ([]ast.TypeExpr, bool) {
	args, ellipsis := call.Args, call.Ellipsis
	if s.activeAlias == "" && len(substitutions) == 0 && call.NodeID != 0 {
		if fact, ok := s.info.Calls[call.NodeID]; ok && len(fact.TypeArgs) == len(generic.typeParams) {
			resolved := make([]ast.TypeExpr, len(fact.TypeArgs))
			for i, argument := range fact.TypeArgs {
				resolved[i] = s.sourceTypeExpr(s.info.Relations.ResolveAlias(argument), call.Span)
			}
			return resolved, true
		}
	}
	if len(explicit) > len(generic.typeParams) {
		return nil, false
	}
	bindings := make(map[string]ast.TypeExpr, len(generic.typeParams))
	for i := range explicit {
		arg := cloneGenericType(explicit[i])
		substituteGenericType(&arg, substitutions)
		bindings[generic.typeParams[i].Name] = arg
	}
	params := generic.decl.Func.Params
	actuals := s.assignmentTypes(args, len(args), substitutions)
	order := make([]int, 0, len(actuals))
	var untyped []int
	for i := range actuals {
		if len(actuals) == len(args) && (s.info.Exprs[args[i].NodeID].Untyped || args[i].Kind == ast.ExprLiteral && args[i].Type == nil) {
			untyped = append(untyped, i)
		} else {
			order = append(order, i)
		}
	}
	sort.SliceStable(untyped, func(i, j int) bool {
		return untypedNumberRank(actuals[untyped[i]]) > untypedNumberRank(actuals[untyped[j]])
	})
	typedCount := len(order)
	order = append(order, untyped...)
	for index, i := range order {
		if index == typedCount && !s.inferConstraintBindings(generic, bindings) {
			return nil, false
		}
		if len(bindings) == len(generic.typeParams) {
			break
		}
		if len(actuals) == len(args) {
			if _, genericFunc := s.functions[s.genericUseName(args[i])]; genericFunc || s.info.IsNil(args[i]) {
				continue
			}
		}
		paramIndex := i
		if len(params) != 0 && params[len(params)-1].Variadic && paramIndex >= len(params)-1 {
			paramIndex = len(params) - 1
		}
		if paramIndex >= len(params) {
			break
		}
		actual := actuals[i]
		if actual.Kind == ast.TypeInvalid {
			continue
		}
		pattern := cloneGenericType(params[paramIndex].Type)
		s.qualifyImportedType(&pattern, generic.importAlias)
		if params[paramIndex].Variadic && !(ellipsis && i == len(actuals)-1) && pattern.Kind == ast.TypeSlice && pattern.Elem != nil {
			pattern = *pattern.Elem
		}
		if !hasUnboundTypeParameters(pattern, generic.typeParams, bindings) {
			continue
		}
		if !s.inferGenericType(pattern, actual, generic.typeParams, bindings) {
			return nil, false
		}
	}
	if !s.inferConstraintBindings(generic, bindings) {
		return nil, false
	}
	out := make([]ast.TypeExpr, 0, len(generic.typeParams))
	for _, param := range generic.typeParams {
		arg, ok := bindings[param.Name]
		if !ok {
			return nil, false
		}
		out = append(out, arg)
	}
	return out, true
}

func untypedNumberRank(typ ast.TypeExpr) int {
	switch canonicalGenericTypeName(typ.Name) {
	case "Complex128":
		return 4
	case "Float64":
		return 3
	case "Int32":
		return 2
	case "Int":
		return 1
	default:
		return 0
	}
}

func hasUnboundTypeParameters(typ ast.TypeExpr, params []ast.TypeParam, bindings map[string]ast.TypeExpr) bool {
	unbound := false
	ast.WalkTypes(&ast.Program{Files: []ast.File{{Decls: []ast.Decl{{Kind: ast.DeclType, Type: &ast.TypeDecl{Type: typ}}}}}}, func(typ *ast.TypeExpr) {
		if typ.Kind == ast.TypeName && bindings[typ.Name].Kind == ast.TypeInvalid {
			for _, param := range params {
				if param.Name == typ.Name {
					unbound = true
					break
				}
			}
		}
	})
	return unbound
}

func (s *genericSpecializer) inferConstraintBindings(generic genericDecl, bindings map[string]ast.TypeExpr) bool {
	for pass := 0; pass < len(generic.typeParams); pass++ {
		before := len(bindings)
		for i := range generic.typeParams {
			constraint := cloneGenericType(generic.typeParams[i].Constraint)
			s.qualifyImportedType(&constraint, generic.importAlias)
			actual, ok := bindings[generic.typeParams[i].Name]
			if !ok {
				substituteGenericType(&constraint, bindings)
				exact := s.singletonConstraintType(constraint)
				if exact.Kind != ast.TypeInvalid && !hasUnboundTypeParameters(exact, generic.typeParams, bindings) {
					exact = cloneGenericType(exact)
					substituteGenericType(&exact, bindings)
					bindings[generic.typeParams[i].Name] = exact
				}
				continue
			}
			if !s.inferConstraintType(actual, constraint, generic, bindings, map[string]bool{}) {
				return false
			}
		}
		if len(bindings) == before {
			break
		}
	}
	return true
}

func (s *genericSpecializer) singletonConstraintType(constraint ast.TypeExpr) ast.TypeExpr {
	seen := make(map[string]bool)
	for {
		key := genericTypeText(constraint)
		if seen[key] {
			return ast.TypeExpr{}
		}
		seen[key] = true
		shape := s.underlyingTypeExpr(constraint, map[string]bool{})
		if shape.Kind != ast.TypeInterface {
			if constraint.Kind != ast.TypeInstance && key != "Any" && key != "comparable" {
				return constraint
			}
			return ast.TypeExpr{}
		}
		switch {
		case len(shape.Terms) == 1 && !shape.Terms[0].Approx && len(shape.Embeds) == 0:
			constraint = shape.Terms[0].Type
		case len(shape.Terms) == 0 && len(shape.Embeds) == 1:
			constraint = shape.Embeds[0]
		default:
			return ast.TypeExpr{}
		}
	}
}

func (s *genericSpecializer) qualifyImportedType(typ *ast.TypeExpr, alias string) {
	if typ == nil || alias == "" {
		return
	}
	if typ.Kind == ast.TypeName {
		name := typ.Name
		if !strings.Contains(name, ".") {
			qualified := alias + "." + name
			if _, ok := s.typeDefs[qualified]; ok {
				typ.Name = qualified
			}
		}
	}
	if typ.Kind == ast.TypeInstance && typ.Base != nil && typ.Base.Kind == ast.TypeName {
		name := typ.Base.Name
		if !strings.Contains(name, ".") {
			qualified := alias + "." + name
			if _, ok := s.types[qualified]; ok {
				typ.Base.Name = qualified
			}
		}
	}
	s.qualifyImportedType(typ.Base, alias)
	s.qualifyImportedType(typ.Elem, alias)
	s.qualifyImportedType(typ.Key, alias)
	for i := range typ.TypeArgs {
		s.qualifyImportedType(&typ.TypeArgs[i], alias)
	}
	for _, fields := range [][]ast.Field{typ.Params, typ.Results, typ.Fields} {
		for i := range fields {
			s.qualifyImportedType(&fields[i].Type, alias)
		}
	}
	for i := range typ.Methods {
		method := &typ.Methods[i]
		if method.DefinitionModule == "" {
			method.DefinitionModule = s.importPaths[alias]
		}
		for _, fields := range [][]ast.Field{method.Params, method.Results} {
			for j := range fields {
				s.qualifyImportedType(&fields[j].Type, alias)
			}
		}
	}
	for i := range typ.Embeds {
		s.qualifyImportedType(&typ.Embeds[i], alias)
	}
	for i := range typ.Terms {
		s.qualifyImportedType(&typ.Terms[i].Type, alias)
	}
}

func (s *genericSpecializer) inferConstraintType(actual, constraint ast.TypeExpr, generic genericDecl, bindings map[string]ast.TypeExpr, seen map[string]bool) bool {
	name := constraint.Name
	if constraint.Kind == ast.TypeName {
		if name == "any" || name == "Any" || name == "comparable" {
			return true
		}
		if seen[name] {
			return true
		}
		resolved, ok := generic.namedTypes[name]
		if !ok {
			resolved, ok = s.typeDefs[name]
		}
		if !ok {
			return true
		}
		seen[name] = true
		ok = s.inferConstraintType(actual, resolved, generic, bindings, seen)
		delete(seen, name)
		return ok
	}
	if constraint.Kind == ast.TypeInstance && constraint.Base != nil {
		constraint = cloneGenericType(constraint)
		substituteGenericType(&constraint, bindings)
		resolved, decl, ok := s.expandConstraintInstance(constraint)
		if !ok {
			return true
		}
		return s.inferConstraintType(actual, resolved, decl, bindings, seen)
	}
	if constraint.Kind != ast.TypeInterface {
		s.inferGenericType(constraint, actual, generic.typeParams, bindings)
		return true
	}
	if len(constraint.Terms) != 0 {
		matched := false
		for _, term := range constraint.Terms {
			candidate := actual
			if term.Approx {
				candidate = s.underlyingTypeExpr(actual, map[string]bool{})
			}
			trial := cloneTypeBindings(bindings)
			if s.inferGenericType(term.Type, candidate, generic.typeParams, trial) {
				for key, value := range trial {
					bindings[key] = value
				}
				matched = true
				break
			}
		}
		if !matched {
			return true
		}
	}
	for _, embedded := range constraint.Embeds {
		s.inferConstraintType(actual, embedded, generic, bindings, seen)
	}
	methods := s.methodSets[genericTypeText(actual)]
	for _, required := range constraint.Methods {
		method, ok := methods[required.Name]
		if !ok || len(method.Params) != len(required.Params) || len(method.Results) != len(required.Results) {
			continue
		}
		trial := cloneTypeBindings(bindings)
		matched := true
		for i := range required.Params {
			if !s.inferGenericType(required.Params[i].Type, method.Params[i].Type, generic.typeParams, trial) {
				matched = false
				break
			}
		}
		for i := 0; matched && i < len(required.Results); i++ {
			if !s.inferGenericType(required.Results[i].Type, method.Results[i].Type, generic.typeParams, trial) {
				matched = false
				break
			}
		}
		if matched {
			for key, value := range trial {
				bindings[key] = value
			}
		}
	}
	return true
}

func (s *genericSpecializer) inferGenericType(pattern, actual ast.TypeExpr, params []ast.TypeParam, bindings map[string]ast.TypeExpr) bool {
	if pattern.Kind == ast.TypeName {
		name := pattern.Name
		for _, param := range params {
			if param.Name != name {
				continue
			}
			if existing, ok := bindings[name]; ok {
				return genericTypeText(existing) == genericTypeText(actual)
			}
			bindings[name] = actual
			return true
		}
	}
	if pattern.Kind == ast.TypeInstance && pattern.Base != nil && actual.Kind == ast.TypeName {
		instance, ok := s.typeInstances[genericTypeText(actual)]
		base := genericTypeText(*pattern.Base)
		if alias, member, qualified := strings.Cut(base, "."); qualified && s.importPaths[alias] != "" {
			base = s.importPaths[alias] + "." + member
		} else if !qualified {
			base = s.info.ModulePath + "." + base
		}
		if ok && instance.base == base && len(pattern.TypeArgs) == len(instance.args) {
			for i := range pattern.TypeArgs {
				if !s.inferGenericType(pattern.TypeArgs[i], instance.args[i], params, bindings) {
					return false
				}
			}
			return true
		}
		// A dependency may already have materialized the named instance.
		// Its exported shape still carries the type arguments in its fields
		// or function signature even when no local specialization exists.
		if !ok {
			if _, found := s.typeDefs[actual.Name]; found {
				pattern = s.underlyingTypeExpr(pattern, map[string]bool{})
			}
		}
	}
	if pattern.Kind != actual.Kind {
		if definition, ok := s.typeDefs[genericTypeText(actual)]; ok {
			actual = definition
		}
	}
	if pattern.Kind != actual.Kind {
		return false
	}
	if pattern.Kind == ast.TypeName {
		return canonicalGenericTypeName(pattern.Name) == canonicalGenericTypeName(actual.Name)
	}
	if pattern.Kind == ast.TypeInstance {
		if pattern.Base == nil || actual.Base == nil || genericTypeText(*pattern.Base) != genericTypeText(*actual.Base) || len(pattern.TypeArgs) != len(actual.TypeArgs) {
			return false
		}
	}
	if pattern.Kind == ast.TypeArray && genericArrayLength(pattern) != genericArrayLength(actual) {
		return false
	}
	if pattern.Elem != nil || actual.Elem != nil {
		if pattern.Elem == nil || actual.Elem == nil || !s.inferGenericType(*pattern.Elem, *actual.Elem, params, bindings) {
			return false
		}
	}
	if pattern.Key != nil || actual.Key != nil {
		if pattern.Key == nil || actual.Key == nil || !s.inferGenericType(*pattern.Key, *actual.Key, params, bindings) {
			return false
		}
	}
	if len(pattern.TypeArgs) != len(actual.TypeArgs) || len(pattern.Params) != len(actual.Params) || len(pattern.Results) != len(actual.Results) {
		return false
	}
	for i := range pattern.TypeArgs {
		if !s.inferGenericType(pattern.TypeArgs[i], actual.TypeArgs[i], params, bindings) {
			return false
		}
	}
	for i := range pattern.Params {
		if pattern.Params[i].Variadic != actual.Params[i].Variadic || !s.inferGenericType(pattern.Params[i].Type, actual.Params[i].Type, params, bindings) {
			return false
		}
	}
	for i := range pattern.Results {
		if !s.inferGenericType(pattern.Results[i].Type, actual.Results[i].Type, params, bindings) {
			return false
		}
	}
	if len(pattern.Fields) != len(actual.Fields) {
		return false
	}
	for i := range pattern.Fields {
		if pattern.Fields[i].Name != actual.Fields[i].Name || pattern.Fields[i].Tag != actual.Fields[i].Tag || !s.inferGenericType(pattern.Fields[i].Type, actual.Fields[i].Type, params, bindings) {
			return false
		}
	}
	return true
}

func (s *genericSpecializer) rewrittenLocal(expr ast.Expression) (ast.TypeExpr, bool) {
	if s.activeAlias == "" {
		typ, ok := s.valueTypes[s.info.Uses[expr.NodeID]]
		return typ, ok
	}
	for i := len(s.templateScopes) - 1; i >= 0; i-- {
		if typ, ok := s.templateScopes[i][expr.Name]; ok {
			// A declaration can shadow an outer local even when only the
			// checked expression carries its precise type.
			return typ, typ.Kind != ast.TypeInvalid
		}
	}
	return ast.TypeExpr{}, false
}

func (s *genericSpecializer) expressionType(expr ast.Expression, substitutions map[string]ast.TypeExpr) (ast.TypeExpr, bool) {
	if expr.Kind == ast.ExprIdent {
		if typ, ok := s.rewrittenLocal(expr); ok {
			return cloneGenericType(typ), true
		}
	}
	if expr.Operand != nil && (expr.Kind == ast.ExprAddr || expr.Kind == ast.ExprDeref) {
		operand, ok := s.expressionType(*expr.Operand, substitutions)
		if ok {
			if expr.Kind == ast.ExprAddr {
				return ast.TypeExpr{Kind: ast.TypePointer, Elem: &operand, Span: expr.Span}, true
			}
			if operand.Kind == ast.TypePointer && operand.Elem != nil {
				return cloneGenericType(*operand.Elem), true
			}
		}
	}
	if expr.Type != nil && expr.Type.Kind != ast.TypeInvalid {
		typ := cloneGenericType(*expr.Type)
		s.rewriteType(&typ, substitutions)
		return typ, true
	}
	if expr.Kind == ast.ExprCall && expr.Callee != nil {
		if generated, ok := s.generatedFunc[genericCalleeName(*expr.Callee)]; ok && len(generated.Results) == 1 {
			return generated.Results[0].Type, true
		}
		if call := s.info.Calls[expr.NodeID]; s.activeAlias == "" && call.Kind == check.CallConversion && call.Target.Valid() {
			typ := s.sourceTypeExpr(call.Target, expr.Span)
			s.rewriteType(&typ, substitutions)
			return typ, true
		}
		name := genericCalleeName(*expr.Callee)
		if _, ok := s.typeDefs[name]; ok && len(expr.Args) == 1 {
			return ast.TypeExpr{Kind: ast.TypeName, Name: name, Span: expr.Span}, true
		}
	}
	// A rewritten operand can be more precise than the original semantic
	// fact, especially after a generic call has fixed a local's element type.
	if expr.Operand != nil && (expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprSlice) {
		operand, ok := s.expressionType(*expr.Operand, substitutions)
		if ok {
			underlying := s.underlyingTypeExpr(operand, map[string]bool{})
			if underlying.Kind == ast.TypePointer && underlying.Elem != nil {
				underlying = s.underlyingTypeExpr(*underlying.Elem, map[string]bool{})
			}
			if expr.Kind == ast.ExprIndex {
				if underlying.Elem != nil && (underlying.Kind == ast.TypeArray || underlying.Kind == ast.TypeSlice || underlying.Kind == ast.TypeMap) {
					return cloneGenericType(*underlying.Elem), true
				}
				if underlying.Kind == ast.TypeName && canonicalGenericTypeName(underlying.Name) == "String" {
					return ast.TypeExpr{Kind: ast.TypeName, Name: "uint8", Span: expr.Span}, true
				}
			} else if underlying.Kind == ast.TypeSlice {
				return operand, true
			} else if underlying.Kind == ast.TypeArray && underlying.Elem != nil {
				return ast.TypeExpr{Kind: ast.TypeSlice, Elem: underlying.Elem, Span: expr.Span}, true
			} else if underlying.Kind == ast.TypeName && canonicalGenericTypeName(underlying.Name) == "String" {
				return operand, true
			}
		}
	}
	if s.activeAlias != "" {
		return ast.TypeExpr{}, false
	}
	info, ok := s.info.Exprs[expr.NodeID]
	if !ok || !info.Type.Valid() {
		return ast.TypeExpr{}, false
	}
	if info.Type.Kind == types.TypeParameter {
		for paramName, replacement := range substitutions {
			for _, object := range s.info.Objects {
				if object.Name == paramName && object.Type == info.Type {
					return replacement, true
				}
			}
		}
	}
	typ := s.sourceTypeExpr(info.Type, expr.Span)
	s.rewriteType(&typ, substitutions)
	return typ, true
}

func (s *genericSpecializer) assignmentTypes(values []ast.Expression, targets int, substitutions map[string]ast.TypeExpr) []ast.TypeExpr {
	if len(values) == 1 && values[0].Kind == ast.ExprCall && values[0].Callee != nil {
		callee := values[0].Callee
		generated, known := s.generatedFunc[genericCalleeName(*callee)]
		if !known && callee.Kind == ast.ExprSelector && callee.Operand != nil && callee.Operand.Kind == ast.ExprIdent {
			if receiver, ok := s.rewrittenLocal(*callee.Operand); ok {
				for _, method := range s.underlyingTypeExpr(receiver, map[string]bool{}).Methods {
					if method.Name == callee.Field {
						generated, known = method, true
						break
					}
				}
			}
		}
		if known {
			results := make([]ast.TypeExpr, len(generated.Results))
			for i, field := range generated.Results {
				results[i] = cloneGenericType(field.Type)
			}
			return results
		}
		if fact := s.info.Exprs[values[0].NodeID]; s.activeAlias == "" && len(fact.Results) > 1 {
			results := make([]ast.TypeExpr, len(fact.Results))
			for i, ref := range fact.Results {
				results[i] = s.sourceTypeExpr(ref, values[0].Span)
				s.rewriteType(&results[i], substitutions)
			}
			return results
		}
	}
	results := make([]ast.TypeExpr, len(values))
	for i, value := range values {
		results[i], _ = s.expressionType(value, substitutions)
	}
	if len(values) == 1 && targets == 2 {
		value := values[0]
		if value.Kind == ast.ExprReceive || value.Kind == ast.ExprAssert || s.info.Exprs[value.NodeID].Category == check.ValueMapIndex {
			results = append(results, ast.TypeExpr{Kind: ast.TypeName, Name: "bool", Span: value.Span})
		}
	}
	return results
}

func (s *genericSpecializer) sourceTypeExpr(ref types.TypeRef, span source.Span) ast.TypeExpr {
	typ := semanticTypeExpr(s.info.TypeTable, ref, span)
	s.normalizeSourceTypeNames(&typ)
	return typ
}

func (s *genericSpecializer) normalizeSourceTypeNames(typ *ast.TypeExpr) {
	if typ == nil {
		return
	}
	if typ.Kind == ast.TypeName {
		name := typ.Name
		modulePrefix := strings.TrimSpace(s.info.ModulePath) + "."
		if s.info.ModulePath != "" && strings.HasPrefix(name, modulePrefix) {
			name = strings.TrimPrefix(name, modulePrefix)
			if lifted := s.liftedTypes[name]; lifted != "" {
				name = lifted
			}
		} else {
			aliases := make([]string, 0, len(s.importPaths))
			for alias := range s.importPaths {
				aliases = append(aliases, alias)
			}
			sort.Strings(aliases)
			for _, alias := range aliases {
				prefix := strings.TrimSpace(s.importPaths[alias]) + "."
				if prefix != "." && strings.HasPrefix(name, prefix) {
					name = alias + "." + strings.TrimPrefix(name, prefix)
					break
				}
			}
		}
		typ.Name = name
		return
	}
	s.normalizeSourceTypeNames(typ.Base)
	for i := range typ.TypeArgs {
		s.normalizeSourceTypeNames(&typ.TypeArgs[i])
	}
	s.normalizeSourceTypeNames(typ.Elem)
	s.normalizeSourceTypeNames(typ.Key)
	for i := range typ.Params {
		s.normalizeSourceTypeNames(&typ.Params[i].Type)
	}
	for i := range typ.Results {
		s.normalizeSourceTypeNames(&typ.Results[i].Type)
	}
	for i := range typ.Fields {
		s.normalizeSourceTypeNames(&typ.Fields[i].Type)
	}
	for i := range typ.Methods {
		for j := range typ.Methods[i].Params {
			s.normalizeSourceTypeNames(&typ.Methods[i].Params[j].Type)
		}
		for j := range typ.Methods[i].Results {
			s.normalizeSourceTypeNames(&typ.Methods[i].Results[j].Type)
		}
	}
	for i := range typ.Embeds {
		s.normalizeSourceTypeNames(&typ.Embeds[i])
	}
	for i := range typ.Terms {
		s.normalizeSourceTypeNames(&typ.Terms[i].Type)
	}
}

func semanticTypeExpr(table *types.TypeTable, ref types.TypeRef, span source.Span, bindings ...map[types.TypeRef]string) ast.TypeExpr {
	if len(bindings) != 0 && bindings[0][ref] != "" {
		return ast.TypeExpr{Kind: ast.TypeName, Name: bindings[0][ref], Span: span}
	}
	if ref.Kind == types.Instance {
		node, ok := table.Node(ref)
		if ok {
			base := semanticTypeExpr(table, node.Base, span, bindings...)
			args := make([]ast.TypeExpr, len(node.TypeArgs))
			for i := range node.TypeArgs {
				args[i] = semanticTypeExpr(table, node.TypeArgs[i], span, bindings...)
			}
			return ast.TypeExpr{Kind: ast.TypeInstance, Base: &base, TypeArgs: args, Span: span}
		}
	}
	if ref.Kind == types.Primitive {
		return ast.TypeExpr{Kind: ast.TypeName, Name: types.GoTypeString(table, ref, nil, false), Span: span}
	}
	if ref.Kind == types.Named || ref.Kind == types.TypeParameter {
		text := types.FormatWithTable(table, ref)
		return ast.TypeExpr{Kind: ast.TypeName, Name: text, Span: span}
	}
	view := types.View(table, ref)
	switch view.Shape() {
	case types.Any:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "any", Span: span}
	case types.Slice, types.Pointer:
		elemRef, _ := view.Elem()
		elem := semanticTypeExpr(table, elemRef, span, bindings...)
		kind := ast.TypeSlice
		if view.Shape() == types.Pointer {
			kind = ast.TypePointer
		}
		return ast.TypeExpr{Kind: kind, Elem: &elem, Span: span}
	case types.Array:
		length, elemRef, _ := view.Array()
		elem := semanticTypeExpr(table, elemRef, span, bindings...)
		literal := ast.Expression{Kind: ast.ExprLiteral, Literal: strconv.FormatInt(length, 10), Span: span}
		return ast.TypeExpr{Kind: ast.TypeArray, Elem: &elem, Len: &literal, Span: span}
	case types.Map:
		keyRef, elemRef, _ := view.Map()
		key := semanticTypeExpr(table, keyRef, span, bindings...)
		elem := semanticTypeExpr(table, elemRef, span, bindings...)
		return ast.TypeExpr{Kind: ast.TypeMap, Key: &key, Elem: &elem, Span: span}
	case types.Waitable:
		direction, elemRef, _ := view.Waitable()
		elem := semanticTypeExpr(table, elemRef, span, bindings...)
		sourceDirection := ""
		switch direction {
		case types.ChannelReceive:
			sourceDirection = "recv"
		case types.ChannelSend:
			sourceDirection = "send"
		}
		return ast.TypeExpr{Kind: ast.TypeChan, Elem: &elem, Direction: sourceDirection, Span: span}
	case types.Function:
		signature, _ := view.Function()
		result := ast.TypeExpr{Kind: ast.TypeFunc, Span: span}
		for i := range signature.Params {
			result.Params = append(result.Params, ast.Field{Type: semanticTypeExpr(table, signature.Params[i].Type, span, bindings...)})
		}
		if signature.Variadic && len(result.Params) != 0 {
			result.Params[len(result.Params)-1].Variadic = true
		}
		for _, item := range signature.Results {
			result.Results = append(result.Results, ast.Field{Type: semanticTypeExpr(table, item, span, bindings...)})
		}
		return result
	case types.Struct:
		fields, _ := view.StructFields()
		result := ast.TypeExpr{Kind: ast.TypeStruct, Span: span}
		for _, field := range fields {
			sourceField := ast.Field{Name: field.Name, Type: semanticTypeExpr(table, field.Type, span, bindings...), Tag: field.Tag, PackagePath: field.PackagePath}
			if field.Embedded {
				sourceField.Name, sourceField.EmbeddedName = "", field.Name
			}
			result.Fields = append(result.Fields, sourceField)
		}
		return result
	case types.Interface:
		if node, ok := table.Node(ref); ok && node.Name == "comparable" {
			return ast.TypeExpr{Kind: ast.TypeName, Name: node.Name, Span: span}
		}
		methods, terms, _, _ := view.Interface()
		result := ast.TypeExpr{Kind: ast.TypeInterface, Span: span}
		for _, method := range methods {
			decl := ast.FuncDecl{Name: method.Name, DefinitionModule: method.ModulePath}
			for _, param := range method.Signature.Params {
				decl.Params = append(decl.Params, ast.Field{Type: semanticTypeExpr(table, param.Type, span, bindings...)})
			}
			if method.Signature.Variadic && len(decl.Params) != 0 {
				decl.Params[len(decl.Params)-1].Variadic = true
			}
			for _, item := range method.Signature.Results {
				decl.Results = append(decl.Results, ast.Field{Type: semanticTypeExpr(table, item, span, bindings...)})
			}
			result.Methods = append(result.Methods, decl)
		}
		for _, term := range terms {
			sourceType := semanticTypeExpr(table, term.Type, span, bindings...)
			switch {
			case term.Union:
				result.Terms = append(result.Terms, ast.TypeTerm{Type: sourceType, Approx: term.Approx, Span: span})
			case term.Approx:
				result.Embeds = append(result.Embeds, ast.TypeExpr{Kind: ast.TypeInterface, Terms: []ast.TypeTerm{{Type: sourceType, Approx: true, Span: span}}, Span: span})
			default:
				result.Embeds = append(result.Embeds, sourceType)
			}
		}
		return result
	}
	text := types.FormatWithTable(table, ref)
	return ast.TypeExpr{Kind: ast.TypeName, Name: text, Span: span}
}
