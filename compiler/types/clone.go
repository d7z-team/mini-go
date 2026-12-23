package types

// CloneTable owns its nodes and shares immutable indexes for the same graph.
// Add, Replace and Reindex detach those indexes before changing the graph.
func CloneTable(table TypeTable) TypeTable {
	out := TypeTable{Nodes: make([]TypeNode, len(table.Nodes)), byID: table.byID, byName: table.byName}
	if table.byID != nil {
		out.cache = newTypeTableCache()
	}
	for index, node := range table.Nodes {
		out.Nodes[index] = cloneNode(node)
	}
	return out
}

func cloneNode(node TypeNode) TypeNode {
	out := node
	out.Tuple = append([]TypeRef(nil), node.Tuple...)
	out.Fields = append([]Field(nil), node.Fields...)
	out.Methods = make([]Method, len(node.Methods))
	for methodIndex, method := range node.Methods {
		out.Methods[methodIndex] = method
		out.Methods[methodIndex].Signature = cloneFunctionSignature(method.Signature)
	}
	out.Terms = append([]TypeTerm(nil), node.Terms...)
	out.TypeArgs = append([]TypeRef(nil), node.TypeArgs...)
	if node.Signature != nil {
		signature := cloneFunctionSignature(*node.Signature)
		out.Signature = &signature
	}
	return out
}

func cloneFunctionSignature(signature FunctionSignature) FunctionSignature {
	signature.Params = append([]TypeParam(nil), signature.Params...)
	signature.Results = append([]TypeRef(nil), signature.Results...)
	return signature
}

// ImportInterface projects a foreign interface into a private comparison table.
// Node IDs are local to a checker. Defined types bind by package and declaration,
// while structural types in the method signatures need fresh IDs.
func (t *TypeTable) ImportInterface(from Relations, ref TypeRef) TypeRef {
	refs := map[TypeRef]TypeRef{}
	var bind func(TypeRef) TypeRef
	signature := func(sig *FunctionSignature) {
		for i := range sig.Params {
			sig.Params[i].Type = bind(sig.Params[i].Type)
		}
		for i := range sig.Results {
			sig.Results[i] = bind(sig.Results[i])
		}
	}
	bind = func(ref TypeRef) TypeRef {
		ref = from.ResolveAlias(ref)
		if ref.Kind == Named && !emptyTypeKey(ref.Named) {
			return TypeRef{Kind: Named, Named: ref.Named}
		}
		if ref.Node == "" {
			return ref
		}
		if mapped, ok := refs[ref]; ok {
			return mapped
		}
		node, ok := from.Table.Node(ref)
		if !ok {
			return TypeRef{}
		}
		if ref.Kind == Named && !emptyTypeKey(node.Identity) {
			return TypeRef{Kind: Named, Named: node.Identity}
		}
		n := cloneNode(node)
		n.ID = "query." + node.ID
		mapped := Ref(n)
		refs[ref] = mapped
		n.Elem, n.Key, n.Base, n.Constraint = bind(n.Elem), bind(n.Key), bind(n.Base), bind(n.Constraint)
		for i, r := range n.Tuple {
			n.Tuple[i] = bind(r)
		}
		for i, r := range n.TypeArgs {
			n.TypeArgs[i] = bind(r)
		}
		for i := range n.Fields {
			n.Fields[i].Type = bind(n.Fields[i].Type)
		}
		for i := range n.Terms {
			n.Terms[i].Type = bind(n.Terms[i].Type)
		}
		for i := range n.Methods {
			n.Methods[i].Receiver = bind(n.Methods[i].Receiver)
			signature(&n.Methods[i].Signature)
		}
		if n.Signature != nil {
			signature(n.Signature)
		}
		if t.Add(n) != nil {
			return TypeRef{}
		}
		return mapped
	}
	return bind(from.View(ref).Underlying())
}
