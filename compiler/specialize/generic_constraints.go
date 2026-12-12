package specialize

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (s *genericSpecializer) bindCheckedTypeArgs(name string, generic genericDecl, args []ast.TypeExpr, refs []types.TypeRef, span source.Span) (map[string]ast.TypeExpr, bool) {
	params := generic.typeParams
	if len(params) != len(args) {
		s.addDiagnostic("compiler.generic.arity", fmt.Sprintf("%s requires %d type arguments, got %d", name, len(params), len(args)), span)
		return nil, false
	}
	valid := true
	bindings := bindTypeArgs(params, args)
	for i := range params {
		constraint := cloneGenericType(params[i].Constraint)
		s.qualifyImportedType(&constraint, generic.importAlias)
		substituteGenericType(&constraint, bindings)
		if !s.satisfiesConstraint(args[i], refs[i], constraint, generic.namedTypes, map[string]bool{}) {
			s.addDiagnostic("compiler.generic.constraint", fmt.Sprintf("type argument %s does not satisfy constraint for %s", genericTypeText(args[i]), params[i].Name), args[i].Span)
			valid = false
		}
	}
	return bindings, valid
}

func (s *genericSpecializer) satisfiesConstraint(arg ast.TypeExpr, ref types.TypeRef, constraint ast.TypeExpr, namedTypes map[string]ast.TypeExpr, seen map[string]bool) bool {
	if constraint.Kind != ast.TypeInstance {
		target := s.specializationType(constraint)
		if satisfies, complete := types.NewRelations(s.identityTypes).SatisfiesConstraint(ref, target); complete {
			return satisfies
		}
	}
	name := constraint.Name
	if constraint.Kind == ast.TypeName {
		if name == "any" || name == "Any" {
			return true
		}
		if name == "comparable" {
			relations := types.NewRelations(s.identityTypes)
			if ref.Valid() && relations.View(ref).Shape() != types.Named {
				return relations.Comparable(ref).OK
			}
			return genericTypeComparable(arg, s.typeDefs, map[string]bool{})
		}
		if seen[name] {
			return false
		}
		resolved, ok := namedTypes[name]
		if !ok {
			resolved, ok = s.typeDefs[name]
		}
		if !ok {
			return genericTypeText(arg) == genericTypeText(constraint)
		}
		if underlying := s.underlyingTypeExpr(resolved, map[string]bool{}); underlying.Kind != ast.TypeInterface {
			return genericTypeText(arg) == genericTypeText(constraint)
		}
		seen[name] = true
		ok = s.satisfiesConstraint(arg, ref, resolved, namedTypes, seen)
		delete(seen, name)
		return ok
	}
	if constraint.Kind == ast.TypeInstance && constraint.Base != nil {
		resolved, generic, ok := s.expandConstraintInstance(constraint)
		if !ok {
			return false
		}
		return s.satisfiesConstraint(arg, ref, resolved, generic.namedTypes, seen)
	}
	if constraint.Kind != ast.TypeInterface {
		return genericTypeText(arg) == genericTypeText(constraint)
	}
	if len(constraint.Terms) != 0 {
		argument := genericTypeText(arg)
		underlying := genericTypeText(s.underlyingTypeExpr(arg, map[string]bool{}))
		matched := false
		for _, term := range constraint.Terms {
			termText := genericTypeText(term.Type)
			if !term.Approx && termText == argument || term.Approx && termText == underlying {
				matched = true
				break
			}
			if !term.Approx && (term.Type.Kind == ast.TypeInterface ||
				s.underlyingTypeExpr(term.Type, map[string]bool{}).Kind == ast.TypeInterface) &&
				s.satisfiesConstraint(arg, ref, term.Type, namedTypes, seen) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, embedded := range constraint.Embeds {
		if !s.satisfiesConstraint(arg, ref, embedded, namedTypes, seen) {
			return false
		}
	}
	for _, required := range constraint.Methods {
		if !s.hasConstraintMethod(arg, ref, required) {
			return false
		}
	}
	return true
}

func (s *genericSpecializer) registerMethod(receiver string, method ast.FuncDecl, pointer bool) {
	receiver = strings.TrimSpace(receiver)
	if receiver == "" || method.Name == "" || len(method.TypeParams) != 0 {
		return
	}
	keys := []string{receiver}
	if pointer {
		keys = []string{"Ptr<" + receiver + ">"}
	} else {
		keys = append(keys, "Ptr<"+receiver+">")
	}
	for _, key := range keys {
		if s.methodSets[key] == nil {
			s.methodSets[key] = make(map[string]ast.FuncDecl)
		}
		s.methodSets[key][method.Name] = method
	}
}

func (s *genericSpecializer) hasConstraintMethod(arg ast.TypeExpr, ref types.TypeRef, required ast.FuncDecl) bool {
	relations := types.NewRelations(s.identityTypes)
	shape := relations.View(ref).Shape()
	if ref.Valid() && shape != types.Named && shape != types.Instance && shape != types.TypeParameter {
		target := ast.TypeExpr{Kind: ast.TypeInterface, Methods: []ast.FuncDecl{required}}
		return relations.Implements(ref, s.specializationType(target)).OK
	}
	methods := s.methodSets[genericTypeText(arg)]
	method, ok := methods[required.Name]
	if !ok {
		return false
	}
	return sameGenericSignature(method, required)
}

func sameGenericSignature(actual, required ast.FuncDecl) bool {
	if len(actual.Params) != len(required.Params) || len(actual.Results) != len(required.Results) {
		return false
	}
	variadic := false
	requiredVariadic := false
	for i := range required.Params {
		if genericTypeText(actual.Params[i].Type) != genericTypeText(required.Params[i].Type) {
			return false
		}
		variadic = variadic || actual.Params[i].Variadic
		requiredVariadic = requiredVariadic || required.Params[i].Variadic
	}
	if variadic != requiredVariadic {
		return false
	}
	for i := range required.Results {
		if genericTypeText(actual.Results[i].Type) != genericTypeText(required.Results[i].Type) {
			return false
		}
	}
	return true
}

func genericTypeComparable(typ ast.TypeExpr, definitions map[string]ast.TypeExpr, seen map[string]bool) bool {
	name := genericTypeText(typ)
	if definition, ok := definitions[name]; ok && !seen[name] {
		seen[name] = true
		return genericTypeComparable(definition, definitions, seen)
	}
	switch typ.Kind {
	case ast.TypeSlice, ast.TypeMap, ast.TypeFunc:
		return false
	case ast.TypeArray:
		return typ.Elem == nil || genericTypeComparable(*typ.Elem, definitions, seen)
	case ast.TypeStruct:
		for _, field := range typ.Fields {
			if !genericTypeComparable(field.Type, definitions, seen) {
				return false
			}
		}
	}
	return true
}
