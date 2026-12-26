package semantic

import (
	"fmt"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
)

// Explicit local instantiations with concrete arguments can be checked even
// when they occur in a template that is never materialized.
func (a *analyzer) validateConcreteInstance(node ast.NodeID, span source.Span) {
	instance, ok := a.info.Instances[node]
	if !ok {
		return
	}
	params := a.genericParameters(instance.Generic, a.info.Selections[instance.Operand])
	if instance.Base.Valid() && len(params) == 0 {
		if member, ok := a.dependency(instance.Base.Named.ModulePath, string(instance.Base.Named.DeclID)); ok {
			params = a.dependencyParameters(member)
		}
	}
	a.validateTypeArguments(node, params, instance.TypeArgs, span)
}

func (a *analyzer) genericParameters(id ObjectID, selection Selection) []types.TypeRef {
	if objects := a.info.GenericDecls[id]; len(objects) != 0 {
		params := make([]types.TypeRef, len(objects))
		for i, id := range objects {
			params[i] = a.info.Objects[id].Type
		}
		return params
	}
	object := a.info.Objects[id]
	module, name := object.ModulePath, object.ExportName
	if selection.Kind == SelectionPackageMember {
		module, name = selection.ModulePath, selection.Name
	}
	if member, ok := a.dependency(module, name); ok {
		return a.dependencyParameters(member)
	}
	return nil
}

func (a *analyzer) validateTypeArguments(node ast.NodeID, params, args []types.TypeRef, span source.Span) {
	if len(params) == 0 || len(params) != len(args) {
		return
	}
	bindings := make(map[types.TypeRef]types.TypeRef, len(params))
	for i, arg := range args {
		if !a.info.TypeExact(arg) {
			return
		}
		bindings[params[i]] = arg
	}
	prefix := "concrete." + strconv.FormatUint(uint64(node), 10)
	cache := make(map[types.TypeID]types.TypeRef)
	relations := a.info.Relations
	for i, param := range params {
		constraint, ok := relations.View(param).Constraint()
		if !ok || constraint.Kind == types.Any {
			continue
		}
		constraint, ok = a.substituteType(constraint, bindings, prefix, cache)
		if !ok {
			continue
		}
		arg := args[i]
		if instance, found := a.typeNode(constraint); found && instance.Kind == types.Instance {
			if arguments, concrete := a.instanceTypeBindings(instance); concrete {
				base := types.View(a.info.TypeTable, instance.Base).Underlying()
				constraint, _ = a.substituteType(base, arguments, prefix+".constraint", make(map[types.TypeID]types.TypeRef))
			}
		}
		if satisfies, complete := relations.SatisfiesConstraint(arg, constraint); complete && !satisfies {
			parameter, _ := a.info.TypeTable.Node(param)
			a.addDiagnostic("compiler.generic.constraint", fmt.Sprintf("type argument %s does not satisfy constraint for %s", types.DisplayType(a.info.TypeTable, arg), parameter.Name), span)
		}
	}
}

func (a *analyzer) validateTypeSetConstraint(constraint ast.TypeExpr) {
	if constraint.Kind != ast.TypeInterface || len(constraint.Terms) == 0 {
		return
	}
	type checkedTerm struct {
		ref    types.TypeRef
		approx bool
	}
	checked := make([]checkedTerm, 0, len(constraint.Terms))
	for _, term := range constraint.Terms {
		ref := a.info.Relations.ResolveAlias(a.resolvedType(term.Type))
		if !ref.Valid() {
			continue
		}
		view := a.info.Relations.View(ref)
		if node, ok := a.info.TypeTable.IsInterface(ref); ok || view.Shape() == types.Interface {
			if term.Approx || len(constraint.Terms) > 1 && (len(node.Methods) != 0 || view.ComparableConstraint()) {
				a.addDiagnostic("semantic.type_set.term.interface", "union term cannot be an approximation of an interface or include methods or comparable", term.Span)
				continue
			}
		}
		if term.Approx && (ref.Kind == types.TypeParameter || ref.Kind == types.Named && ref != view.Underlying()) {
			a.addDiagnostic("semantic.type_set.term.approx", "approximation term must name its own underlying type", term.Span)
			continue
		}
		duplicate := false
		for _, previous := range checked {
			if term.Approx == previous.approx && a.info.Relations.Identical(ref, previous.ref).OK {
				a.addDiagnostic("semantic.type_set.term.duplicate", "type set contains a duplicate term", term.Span)
				duplicate = true
				break
			}
			if (term.Approx || previous.approx) && a.info.Relations.UnderlyingIdentical(ref, previous.ref).OK {
				a.addDiagnostic("semantic.type_set.term.overlap", "type set contains overlapping terms", term.Span)
				duplicate = true
				break
			}
		}
		if !duplicate {
			checked = append(checked, checkedTerm{ref: ref, approx: term.Approx})
		}
	}
}

func (a *analyzer) deferTypeParameterCheck(ref types.TypeRef) bool {
	constraint, ok := a.info.Relations.View(ref).Constraint()
	if !ok || constraint.Kind != types.Instance {
		return false
	}
	_, resolved := a.constraintTerms(constraint)
	return !resolved
}

func (a *analyzer) typeParameterTerms(ref types.TypeRef) ([]types.TypeRef, bool) {
	constraint, ok := a.info.Relations.View(ref).Constraint()
	if !ok || constraint.Kind == types.Any {
		return nil, false
	}
	terms, ok := a.constraintTerms(constraint)
	if !ok || terms == nil {
		return nil, false
	}
	out := make([]types.TypeRef, len(terms))
	for i, term := range terms {
		out[i] = term.Type
	}
	return out, len(out) != 0
}

// A nil set represents an unrestricted set of underlying types. A non-nil
// empty set has no members. Method requirements are checked independently.
func (a *analyzer) constraintTerms(ref types.TypeRef) ([]types.TypeTerm, bool) {
	return a.expandConstraintTerms(ref, make(map[types.TypeRef]bool), make(map[types.TypeRef][]types.TypeTerm))
}

func (a *analyzer) expandConstraintTerms(ref types.TypeRef, active map[types.TypeRef]bool, memo map[types.TypeRef][]types.TypeTerm) (result []types.TypeTerm, complete bool) {
	ref = a.resolveAlias(ref)
	if terms, ok := memo[ref]; ok {
		return terms, true
	}
	if !ref.Valid() || active[ref] || len(active) >= 128 {
		return nil, false
	}
	active[ref] = true
	defer func() {
		delete(active, ref)
		if complete {
			memo[ref] = result
		}
	}()
	var bindings map[types.TypeRef]types.TypeRef
	prefix := ""
	base := ref
	if ref.Kind == types.Instance {
		instance, ok := a.typeNode(ref)
		if !ok {
			return nil, false
		}
		bindings, ok = a.instanceTypeBindings(instance)
		if !ok {
			return nil, false
		}
		base, prefix = instance.Base, "constraint."+string(instance.ID)
	}
	node, ok := a.info.TypeTable.IsInterface(base)
	if !ok {
		return []types.TypeTerm{{Type: ref}}, ref.Kind != types.TypeParameter
	}
	var out, union []types.TypeTerm
	hasUnion, unrestrictedUnion := false, false
	seenTerms := make(map[types.TypeTerm]bool)
	cache := make(map[types.TypeID]types.TypeRef)
	for _, term := range node.Terms {
		if bindings != nil {
			resolved, valid := a.substituteType(term.Type, bindings, prefix, cache)
			if !valid {
				return nil, false
			}
			term.Type = resolved
		}
		expanded := []types.TypeTerm{term}
		if !term.Approx {
			var valid bool
			expanded, valid = a.expandConstraintTerms(term.Type, active, memo)
			if !valid {
				return nil, false
			}
		}
		if term.Union {
			hasUnion = true
			unrestrictedUnion = unrestrictedUnion || expanded == nil
			if union == nil {
				union = []types.TypeTerm{}
			}
			for _, member := range expanded {
				member.Union = false
				if !seenTerms[member] {
					seenTerms[member] = true
					union = append(union, member)
				}
			}
		} else {
			out = a.intersectConstraintTerms(out, expanded)
		}
	}
	if hasUnion && !unrestrictedUnion {
		out = a.intersectConstraintTerms(out, union)
	}
	return out, true
}

func (a *analyzer) intersectConstraintTerms(left, right []types.TypeTerm) []types.TypeTerm {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	type termsByShape struct {
		approximate *types.TypeTerm
		exact       []types.TypeTerm
	}
	rightByShape := make(map[[32]byte]termsByShape, len(right))
	for i := range right {
		term := &right[i]
		shape := a.info.Relations.IdentityDigest(a.info.TypeTable.Underlying(term.Type))
		bucket := rightByShape[shape]
		if term.Approx {
			bucket.approximate = term
		} else {
			bucket.exact = append(bucket.exact, *term)
		}
		rightByShape[shape] = bucket
	}
	out := make([]types.TypeTerm, 0, min(len(left), len(right)))
	seen := make(map[types.TypeTerm]bool)
	add := func(term types.TypeTerm) {
		term.Union = false
		if !seen[term] {
			seen[term] = true
			out = append(out, term)
		}
	}
	for _, aTerm := range left {
		shape := a.info.Relations.IdentityDigest(a.info.TypeTable.Underlying(aTerm.Type))
		bucket := rightByShape[shape]
		if bTerm := bucket.approximate; bTerm != nil && a.info.Relations.UnderlyingIdentical(aTerm.Type, bTerm.Type).OK {
			add(aTerm)
		}
		for _, bTerm := range bucket.exact {
			if aTerm.Approx && a.info.Relations.UnderlyingIdentical(aTerm.Type, bTerm.Type).OK {
				add(bTerm)
			} else if !aTerm.Approx && a.info.Relations.Identical(aTerm.Type, bTerm.Type).OK {
				add(aTerm)
				break
			}
		}
	}
	return out
}

func (a *analyzer) instanceTypeBindings(instance types.TypeNode) (map[types.TypeRef]types.TypeRef, bool) {
	bindings := make(map[types.TypeRef]types.TypeRef, len(instance.TypeArgs))
	if export, ok := a.dependency(instance.Base.Named.ModulePath, string(instance.Base.Named.DeclID)); ok && len(export.TypeParams) == len(instance.TypeArgs) {
		parser := a.dependencyParser(export)
		for i, param := range export.TypeParams {
			bindings[parser.Bindings[param.Binding]] = instance.TypeArgs[i]
		}
		return bindings, true
	}
	var params []ObjectID
	for objectID, candidates := range a.info.GenericDecls {
		object, exists := a.info.Object(objectID)
		if exists && object.Type == instance.Base {
			params = candidates
			break
		}
	}
	if len(params) == 0 || len(params) != len(instance.TypeArgs) {
		return nil, false
	}
	for i, objectID := range params {
		object, exists := a.info.Object(objectID)
		if !exists || !object.Type.Valid() || !instance.TypeArgs[i].Valid() {
			return nil, false
		}
		bindings[object.Type] = instance.TypeArgs[i]
	}
	return bindings, true
}

func (a *analyzer) substituteType(ref types.TypeRef, bindings map[types.TypeRef]types.TypeRef, prefix string, cache map[types.TypeID]types.TypeRef) (types.TypeRef, bool) {
	if replacement, ok := bindings[ref]; ok {
		return replacement, true
	}
	if ref.Node == "" || ref.Kind == types.Named {
		return ref, ref.Valid()
	}
	if replacement, ok := cache[ref.Node]; ok {
		return replacement, true
	}
	node, ok := a.info.TypeTable.Node(ref)
	if !ok || node.Kind == types.TypeParameter {
		return ref, ok && ref.Valid()
	}
	switch node.Kind {
	case types.Slice, types.Array, types.Map, types.Pointer, types.Waitable, types.Function, types.Tuple, types.Struct, types.Interface, types.Instance:
	default:
		return ref, ref.Valid()
	}
	node.ID = types.TypeID(prefix + "." + string(node.ID))
	resolved := types.TypeRef{Kind: node.Kind, Node: node.ID}
	cache[ref.Node] = resolved
	if node.Kind == types.Instance {
		// Embedded members belong to the original type arguments.
		node.Fields, node.Methods = nil, nil
	}
	node.Tuple = append([]types.TypeRef(nil), node.Tuple...)
	node.Fields = append([]types.Field(nil), node.Fields...)
	node.TypeArgs = append([]types.TypeRef(nil), node.TypeArgs...)
	resolve := func(current types.TypeRef) (types.TypeRef, bool) {
		if !current.Valid() {
			return current, true
		}
		return a.substituteType(current, bindings, prefix, cache)
	}
	if node.Elem, ok = resolve(node.Elem); !ok {
		return types.TypeRef{}, false
	}
	if node.Key, ok = resolve(node.Key); !ok {
		return types.TypeRef{}, false
	}
	for i := range node.Tuple {
		if node.Tuple[i], ok = resolve(node.Tuple[i]); !ok {
			return types.TypeRef{}, false
		}
	}
	for i := range node.Fields {
		if node.Fields[i].Type, ok = resolve(node.Fields[i].Type); !ok {
			return types.TypeRef{}, false
		}
	}
	for i := range node.TypeArgs {
		if node.TypeArgs[i], ok = resolve(node.TypeArgs[i]); !ok {
			return types.TypeRef{}, false
		}
	}
	node.Terms = append([]types.TypeTerm(nil), node.Terms...)
	for i := range node.Terms {
		if node.Terms[i].Type, ok = resolve(node.Terms[i].Type); !ok {
			return types.TypeRef{}, false
		}
	}
	resolveSignature := func(signature types.FunctionSignature) (types.FunctionSignature, bool) {
		signature.Params = append([]types.TypeParam(nil), signature.Params...)
		signature.Results = append([]types.TypeRef(nil), signature.Results...)
		for i := range signature.Params {
			if signature.Params[i].Type, ok = resolve(signature.Params[i].Type); !ok {
				return types.FunctionSignature{}, false
			}
		}
		for i := range signature.Results {
			if signature.Results[i], ok = resolve(signature.Results[i]); !ok {
				return types.FunctionSignature{}, false
			}
		}
		return signature, true
	}
	if node.Signature != nil {
		signature, valid := resolveSignature(*node.Signature)
		if !valid {
			return types.TypeRef{}, false
		}
		node.Signature = &signature
	}
	node.Methods = append([]types.Method(nil), node.Methods...)
	for i := range node.Methods {
		if node.Methods[i].Signature, ok = resolveSignature(node.Methods[i].Signature); !ok {
			return types.TypeRef{}, false
		}
	}
	if _, exists := a.info.TypeTable.Node(resolved); exists {
		_ = a.info.TypeTable.Replace(node)
	} else if err := a.info.TypeTable.Add(node); err != nil {
		return types.TypeRef{}, false
	}
	return resolved, true
}
