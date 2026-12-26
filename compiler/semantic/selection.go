package semantic

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

type selectorCandidate struct {
	selection    Selection
	ambiguous    bool
	inaccessible bool
}

type selectorFrontier struct {
	typ      types.TypeRef
	index    []int
	indirect bool
	multiple bool
	key      string
}

func (a *analyzer) finalizeSelector(expr *ast.Expression, info ExprInfo) ExprInfo {
	if expr.Operand == nil || strings.TrimSpace(expr.Field) == "" {
		return info
	}
	operand := a.info.Exprs[expr.Operand.NodeID]
	if operand.Mode == ExprPackage {
		object, ok := a.info.Object(operand.Object)
		if !ok {
			return info
		}
		export, ok := a.importedMember(object.ImportPath, expr.Operand.Name, expr.Field, expr.Span)
		if !ok {
			info.Type = types.TypeRef{}
			info.Mode = ExprInvalid
			return info
		}
		selection := Selection{
			Kind: SelectionPackageMember, Name: export.Name, ModulePath: export.ModulePath,
			FunctionID: export.ID, Type: a.dependencyType(export), Variadic: export.Variadic,
		}
		info.Type = selection.Type
		switch export.Kind {
		case ObjectType:
			info.Mode = ExprType
		case ObjectConst:
			info.Mode = ExprConstant
			info.Untyped = export.Untyped
		default:
			info.Mode = ExprValue
		}
		if export.Kind == ObjectVar {
			info.Category = ValueAddressable
		}
		if signature, ok := a.info.Relations.View(info.Type).Function(); ok {
			selection.Signature = signature
			selection.Variadic = selection.Variadic || signature.Variadic
			info.Signature = &signature
		}
		a.info.Selections[expr.NodeID] = selection
		return info
	}
	if !operand.Type.Valid() {
		return info
	}
	if a.inLayout {
		for _, id := range a.pendingMethods[expr.Field] {
			a.resolveShape(id)
		}
	}
	methodExpression := operand.Mode == ExprType
	candidate, ok := a.lookupSelector(operand.Type, expr.Field, methodExpression)
	if !ok {
		if methodExpression {
			if a.info.TypeExact(operand.Type) {
				a.addDiagnostic("semantic.method_expression.method", "method expression requires a visible method in receiver type method set", expr.Span)
			}
			return info
		}
		if operand.Type.Kind == types.TypeParameter && a.typeParameterInScope(operand.Type, expr.NodeID) {
			constraint, known := a.info.Relations.View(operand.Type).Constraint()
			if constraint.Kind == types.Any {
				a.addDiagnostic("semantic.generic.selector", "type parameter constraint has no method "+expr.Field, expr.Span)
			} else if interfaceNode, interfaceOK := a.info.TypeTable.IsInterface(constraint); known && interfaceOK {
				found := false
				for _, method := range interfaceNode.Methods {
					found = found || method.Name == expr.Field
				}
				if !found {
					a.addDiagnostic("semantic.generic.selector", "type parameter constraint has no method "+expr.Field, expr.Span)
				}
			}
		}
		return info
	}
	selection := candidate.selection
	info.Object = selection.Object
	info.Mode = ExprValue
	if selection.Kind == SelectionMethod {
		signature := selection.Signature
		if methodExpression {
			selection.Kind = SelectionMethodExpression
			signature.Params = append([]types.TypeParam{{Type: selection.Receiver}}, signature.Params...)
			selection.Signature = signature
		}
		selection.Type = a.storeFunctionType(expr.NodeID, "selection", signature)
		info.Signature = &signature
	} else {
		if operand.Category.Addressable() || a.info.Relations.View(operand.Type).Shape() == types.Pointer {
			info.Category = ValueAddressable
		}
		if signature, ok := a.info.Relations.View(selection.Type).Function(); ok {
			info.Signature = &signature
		}
	}
	info.Type = selection.Type
	a.info.Selections[expr.NodeID] = selection
	return info
}

func (a *analyzer) lookupSelector(receiver types.TypeRef, name string, methodExpression bool) (selectorCandidate, bool) {
	receiver = a.resolveAlias(receiver)
	lookupKey := func(ref types.TypeRef, indirect bool) string {
		pointer := a.info.Relations.View(ref).Shape() == types.Pointer
		if pointer {
			ref, _ = a.info.Relations.View(ref).Elem()
			ref = a.resolveAlias(ref)
		}
		// Member names belong to the declaration. Recursive instantiations
		// must not expand that declaration again for each changing argument.
		if node, ok := a.typeNode(ref); ok && node.Kind == types.Instance {
			ref = a.resolveAlias(node.Base)
		}
		key := types.FormatWithTable(a.info.TypeTable, ref)
		if pointer {
			key = "Ptr<" + key + ">"
		}
		if indirect {
			key += "\x00indirect"
		}
		return key
	}
	frontier := []selectorFrontier{{typ: receiver, key: lookupKey(receiver, false)}}
	seen := make(map[string]bool)
	for len(frontier) != 0 {
		var match selectorCandidate
		var found bool
		var next []selectorFrontier
		nextIndex := make(map[string]int)
		for _, item := range frontier {
			if seen[item.key] {
				continue
			}
			seen[item.key] = true
			fields := a.structFields(item.typ)
			if direct := a.directSelectorCandidates(item, fields, name); len(direct) != 0 {
				if found || item.multiple || len(direct) > 1 {
					return selectorCandidate{ambiguous: true}, false
				}
				match, found = direct[0], true
				// A field or pointer-only method still hides deeper methods.
				sel := match.selection
				if methodExpression && (sel.Kind != SelectionMethod || sel.Indirect && !item.indirect) {
					return selectorCandidate{}, false
				}
			}
			if found {
				continue
			}
			for index, field := range fields {
				if !field.Embedded {
					continue
				}
				indirect := item.indirect || a.info.Relations.View(item.typ).Shape() == types.Pointer
				embedded := a.resolveAlias(field.Type)
				key := lookupKey(embedded, indirect)
				if seen[key] {
					continue
				}
				// Keep one path per type and depth, but retain multiplicity:
				// a diamond is ambiguous even when both paths reach one type.
				if previous, exists := nextIndex[key]; exists {
					next[previous].multiple = true
					continue
				}
				nextIndex[key] = len(next)
				path := append(append([]int(nil), item.index...), index)
				next = append(next, selectorFrontier{
					typ: embedded, index: path, indirect: indirect,
					multiple: item.multiple, key: key,
				})
			}
		}
		if found {
			// A defined pointer permits implicit dereference for fields only.
			if receiver.Kind == types.Named && a.info.Relations.View(receiver).Shape() == types.Pointer && match.selection.Kind == SelectionMethod {
				return selectorCandidate{}, false
			}
			match.selection.Receiver = receiver
			return match, !match.inaccessible
		}
		frontier = next
	}
	return selectorCandidate{}, false
}

func (a *analyzer) resolveAlias(ref types.TypeRef) types.TypeRef {
	seen := make(map[types.TypeID]struct{})
	for {
		node, ok := a.typeNode(ref)
		if !ok || len(seen) >= 128 {
			return ref
		}
		if _, exists := seen[node.ID]; exists {
			return ref
		}
		switch {
		case node.Kind == types.Named && node.Alias && node.AliasTarget.Valid():
			seen[node.ID] = struct{}{}
			ref = node.AliasTarget
		case node.Kind == types.Instance:
			base, found := a.typeNode(node.Base)
			if !found || !base.Alias || !base.AliasTarget.Valid() {
				return ref
			}
			if _, cycle := seen[base.ID]; cycle {
				return ref
			}
			bindings, valid := a.instanceTypeBindings(node)
			if !valid {
				return ref
			}
			target, valid := a.substituteType(base.AliasTarget, bindings, "alias."+string(node.ID), make(map[types.TypeID]types.TypeRef))
			if !valid {
				return ref
			}
			seen[base.ID], seen[node.ID] = struct{}{}, struct{}{}
			ref = target
		default:
			return ref
		}
	}
}

// Seal the fields and signatures used by method sets before checking
// interface assignments. Recursive embeddings stop at the same declaration.
func (a *analyzer) bindEmbeddedInstances() {
	active := make(map[types.TypeRef]bool)
	var visit func([]types.Field)
	visit = func(fields []types.Field) {
		for _, field := range fields {
			if !field.Embedded {
				continue
			}
			ref := a.resolveAlias(field.Type)
			if ref.Kind == types.Pointer {
				ref, _ = a.info.Relations.View(ref).Elem()
				ref = a.resolveAlias(ref)
			}
			if ref.Kind != types.Instance {
				continue
			}
			instance, ok := a.typeNode(ref)
			if !ok || active[instance.Base] || instance.Fields != nil || instance.Methods != nil {
				continue
			}
			instance.Fields = a.structFields(ref)
			for _, generic := range a.genericReceiverMethods(ref, "") {
				if len(a.info.GenericDecls[generic.Object]) == 0 {
					instance.Methods = append(instance.Methods, generic.Method)
				}
			}
			_ = a.info.TypeTable.Replace(instance)
			active[instance.Base] = true
			visit(instance.Fields)
			delete(active, instance.Base)
		}
	}
	for _, node := range a.info.TypeTable.Nodes {
		visit(node.Fields)
	}
}

func (a *analyzer) genericReceiverMethods(receiver types.TypeRef, name string) []GenericMethod {
	var methods []GenericMethod
	base := a.resolveAlias(receiver)
	if a.info.Relations.View(base).Shape() == types.Pointer {
		base, _ = a.info.Relations.View(base).Elem()
	}
	instance, _ := a.typeNode(base)
	if instance.Kind == types.Instance {
		base = instance.Base
	}
	for _, generic := range a.info.GenericMethods {
		if name != "" && generic.Method.Name != name {
			continue
		}
		owner := generic.Method.Receiver
		if a.info.Relations.View(owner).Shape() == types.Pointer {
			owner, _ = a.info.Relations.View(owner).Elem()
		}
		declared, _ := a.typeNode(owner)
		if declared.Kind == types.Instance {
			owner = declared.Base
		}
		if !a.info.Relations.Identical(a.resolveAlias(base), a.resolveAlias(owner)).OK {
			continue
		}
		if instance.Kind == types.Instance && len(instance.TypeArgs) == len(declared.TypeArgs) {
			bindings := make(map[types.TypeRef]types.TypeRef, len(instance.TypeArgs))
			for i, arg := range instance.TypeArgs {
				bindings[declared.TypeArgs[i]] = arg
			}
			ref := a.info.Objects[generic.Object].Type
			prefix := "method." + string(instance.ID)
			cache := make(map[types.TypeID]types.TypeRef)
			bindings[types.Ref(declared)] = types.Ref(instance)
			if resolved, ok := a.substituteType(ref, bindings, prefix, cache); ok {
				generic.Method.Signature, _ = a.info.Relations.View(resolved).Function()
				generic.Method.Receiver, _ = a.substituteType(generic.Method.Receiver, bindings, prefix, cache)
			}
		}
		methods = append(methods, generic)
	}
	return methods
}

func (a *analyzer) directSelectorCandidates(item selectorFrontier, fields []types.Field, name string) []selectorCandidate {
	var out []selectorCandidate
	for index, field := range fields {
		if field.Name == name {
			path := append(append([]int(nil), item.index...), index)
			out = append(out, selectorCandidate{
				selection:    Selection{Kind: SelectionField, Name: name, Receiver: item.typ, DeclaringReceiver: item.typ, Type: field.Type, Index: path},
				inaccessible: !a.visibleMember(name, firstNonEmpty(field.PackagePath, a.typeModule(item.typ))),
			})
		}
	}
	methods := a.directMethods(item.typ)
	var genericObject ObjectID
	for _, generic := range a.genericReceiverMethods(item.typ, name) {
		methods = append(methods, generic.Method)
		genericObject = generic.Object
	}
	for _, method := range methods {
		modulePath := strings.TrimSpace(method.ModulePath)
		if modulePath == "" {
			modulePath = a.typeModule(item.typ)
		}
		if method.Name != name || !a.visibleMember(name, firstNonEmpty(method.DefinitionModule, modulePath)) {
			continue
		}
		declaringReceiver := method.Receiver
		if !declaringReceiver.Valid() {
			declaringReceiver = item.typ
		}
		out = append(out, selectorCandidate{selection: Selection{
			Kind: SelectionMethod, Name: name, ModulePath: modulePath,
			Object:     genericObject,
			FunctionID: method.FunctionID, Receiver: item.typ, DeclaringReceiver: declaringReceiver,
			Signature: method.Signature, Variadic: method.Signature.Variadic,
			Interface: a.isInterface(item.typ), Indirect: item.typ.Kind != types.Pointer && method.Receiver.Kind == types.Pointer,
			Index: append([]int(nil), item.index...),
		}})
	}
	return out
}

func (a *analyzer) structFields(ref types.TypeRef) []types.Field {
	for a.info.Relations.View(ref).Shape() == types.Pointer {
		elem, ok := a.info.Relations.View(ref).Elem()
		if !ok {
			return nil
		}
		ref = elem
	}
	ref = a.resolveAlias(ref)
	if instance, ok := a.typeNode(ref); ok && instance.Kind == types.Instance && instance.Fields == nil {
		fields, _ := a.info.Relations.View(instance.Base).StructFields()
		bindings, ok := a.instanceTypeBindings(instance)
		if !ok {
			return fields
		}
		cache := make(map[types.TypeID]types.TypeRef)
		for i := range fields {
			if resolved, valid := a.substituteType(fields[i].Type, bindings, "fields."+string(instance.ID), cache); valid {
				fields[i].Type = resolved
			}
		}
		return fields
	}
	fields, ok := a.info.Relations.View(ref).StructFields()
	if !ok {
		return nil
	}
	return fields
}

func (a *analyzer) directMethods(ref types.TypeRef) []types.Method {
	if constraint, ok := a.info.Relations.View(ref).Constraint(); ok {
		if interfaceNode, interfaceOK := a.info.TypeTable.IsInterface(constraint); interfaceOK {
			return append([]types.Method(nil), interfaceNode.Methods...)
		}
	}
	if interfaceNode, ok := a.info.TypeTable.IsInterface(ref); ok {
		if namedNode, named := a.typeNode(ref); named && namedNode.Kind == types.Named && len(namedNode.Methods) != 0 {
			return append([]types.Method(nil), namedNode.Methods...)
		}
		return append([]types.Method(nil), interfaceNode.Methods...)
	}
	base := ref
	if a.info.Relations.View(ref).Shape() == types.Pointer {
		base, _ = a.info.Relations.View(ref).Elem()
	}
	node, ok := a.typeNode(a.resolveAlias(base))
	if !ok || node.Kind != types.Named {
		return nil
	}
	var out []types.Method
	for _, method := range node.Methods {
		declaring := method.Receiver
		if a.info.Relations.View(declaring).Shape() == types.Pointer {
			declaring, _ = a.info.Relations.View(declaring).Elem()
		}
		// Imported method sets include promoted methods. Their receiver still
		// belongs to the embedded field, which selector traversal must visit.
		if declaring.Valid() && !a.info.Relations.Identical(a.resolveAlias(base), a.resolveAlias(declaring)).OK {
			continue
		}
		out = append(out, method)
	}
	return out
}

func (a *analyzer) isInterface(ref types.TypeRef) bool {
	_, ok := a.info.TypeTable.IsInterface(ref)
	return ok
}

func (a *analyzer) typeModule(ref types.TypeRef) string {
	if a.info.Relations.View(ref).Shape() == types.Pointer {
		ref, _ = a.info.Relations.View(ref).Elem()
	}
	ref = a.resolveAlias(ref)
	if node, ok := a.typeNode(ref); ok && node.Kind == types.Instance {
		ref = a.resolveAlias(node.Base)
	}
	if node, ok := a.typeNode(ref); ok && node.Kind == types.Named {
		return node.Identity.ModulePath
	}
	return a.info.ModulePath
}

func (a *analyzer) typeNode(ref types.TypeRef) (types.TypeNode, bool) {
	if ref.Kind == types.Named && ref.Node == "" {
		return a.info.TypeTable.Named(ref.Named)
	}
	return a.info.TypeTable.Node(ref)
}

func (a *analyzer) visibleMember(name, modulePath string) bool {
	return isExported(name) || strings.TrimSpace(modulePath) == strings.TrimSpace(a.info.ModulePath) || modulePath != "" && modulePath == a.definitionModule
}

// SelectorMembers resolves visible members with the same ambiguity and
// promotion rules as a source selector. Generic substitution can intern new
// types, so the returned selections belong to a private view of the table.
func (p *ProgramInfo) SelectorMembers(receiver types.TypeRef, prefix string, dependency func(string) []DependencyExport) (*ProgramInfo, []Selection) {
	table := types.CloneTable(*p.TypeTable)
	view := *p
	view.TypeTable = &table
	view.Relations = types.NewRelations(&table)
	a := analyzer{info: &view, dependencies: map[string]map[string]DependencyExport{}}
	names := map[string]bool{}
	seen := map[types.TypeRef]bool{}
	queue := []types.TypeRef{receiver}
	for _, g := range p.GenericMethods {
		names[g.Method.Name] = true
	}
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		if view.Relations.View(ref).Shape() == types.Pointer {
			ref, _ = view.Relations.View(ref).Elem()
		}
		base := a.resolveAlias(ref)
		if node, ok := a.typeNode(base); ok && node.Kind == types.Instance {
			base = node.Base
			module := base.Named.ModulePath
			if module != "" && module != p.ModulePath && a.dependencies[module] == nil {
				a.dependencies[module] = map[string]DependencyExport{}
				for _, member := range dependency(module) {
					a.dependencies[module][member.Name] = member
				}
			}
		}
		if seen[base] {
			continue
		}
		seen[base] = true
		for _, field := range a.structFields(ref) {
			names[field.Name] = true
			if field.Embedded {
				queue = append(queue, field.Type)
			}
		}
		for _, m := range a.directMethods(ref) {
			names[m.Name] = true
		}
	}
	var result []Selection
	for name := range names {
		if name == "" || name == "_" || !strings.HasPrefix(name, prefix) {
			continue
		}
		if candidate, ok := a.lookupSelector(receiver, name, false); ok {
			result = append(result, candidate.selection)
		}
	}
	return &view, result
}
