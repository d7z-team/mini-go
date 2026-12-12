package types

import (
	"errors"
	"sort"

	"github.com/d7z-team/mini-go/compiler/token"
)

func (t *TypeTable) Underlying(ref TypeRef) TypeRef {
	if t == nil || ref.Kind != Named {
		return ref
	}
	if t.byID == nil {
		if err := t.rebuildIndexes(); err != nil {
			return ref
		}
	}
	t.cache.RLock()
	underlying, ok := t.cache.underlying[ref]
	t.cache.RUnlock()
	if ok {
		return underlying
	}
	original := ref
	// A valid chain cannot visit more named nodes than the table contains.
	// Bounding the walk avoids allocating a cycle-detection map on every
	// runtime type query while still terminating malformed cyclic tables.
	for steps := 0; ref.Kind == Named && steps <= len(t.Nodes); steps++ {
		node, ok := t.nodeForRef(ref)
		if !ok {
			break
		}
		if node.Alias {
			if !node.AliasTarget.Valid() {
				break
			}
			ref = node.AliasTarget
			continue
		}
		if node.Underlying.Valid() {
			ref = node.Underlying
			continue
		}
		break
	}
	t.cache.Lock()
	t.cache.underlying[original] = ref
	t.cache.Unlock()
	return ref
}

// ReachableTable returns the deterministic type-node closure required by roots.
func (t *TypeTable) ReachableTable(roots ...TypeRef) (*TypeTable, error) {
	if t == nil {
		return nil, errors.New("nil type table")
	}
	seen := make(map[TypeID]bool)
	queue := append([]TypeRef(nil), roots...)
	for len(queue) != 0 {
		ref := queue[0]
		queue = queue[1:]
		node, ok := t.nodeForRef(ref)
		if !ok || seen[node.ID] {
			continue
		}
		seen[node.ID] = true
		queue = append(queue, nodeRefs(node)...)
	}
	nodes := make([]TypeNode, 0, len(seen))
	for _, node := range t.Nodes {
		if seen[node.ID] {
			nodes = append(nodes, node)
		}
	}
	out := NewTable(nodes...)
	if out == nil {
		return nil, errors.New("reachable type table is invalid")
	}
	return out, nil
}

func (t *TypeTable) IsNamed(ref TypeRef) bool {
	return ref.Kind == Named
}

// ContainsReference checks the references that contribute to a type's
// identity, stopping at defined names and following transparent aliases.
func (t *TypeTable) ContainsReference(ref TypeRef, matches func(TypeRef) bool) bool {
	seen := make(map[TypeRef]bool)
	work := []TypeRef{ref}
	for len(work) != 0 {
		current := work[len(work)-1]
		work = work[:len(work)-1]
		if !current.Valid() || seen[current] {
			continue
		}
		seen[current] = true
		if matches(current) {
			return true
		}
		node, ok := t.nodeForRef(current)
		if !ok {
			continue
		}
		switch node.Kind {
		case TypeParameter:
		case Named:
			if node.Alias {
				work = append(work, node.AliasTarget)
			}
		case Instance:
			if matches(node.Base) {
				return true
			}
			work = append(work, node.TypeArgs...)
		default:
			work = append(work, nodeRefs(node)...)
		}
	}
	return false
}

func (t *TypeTable) IsInterface(ref TypeRef) (TypeNode, bool) {
	underlying := t.Underlying(ref)
	if underlying == Builtin(PrimitiveError) {
		return TypeNode{Kind: Interface, Methods: []Method{{
			Name: "Error", Signature: FunctionSignature{Results: []TypeRef{Builtin(PrimitiveString)}},
		}}}, true
	}
	if underlying.Kind == Any {
		return TypeNode{Kind: Interface}, true
	}
	if underlying.Kind != Interface {
		return TypeNode{}, false
	}
	shape, ok := t.nodeForRef(underlying)
	if !ok {
		return TypeNode{}, false
	}
	if ref.Kind == Named {
		if named, exists := t.nodeForRef(ref); exists && len(named.Methods) != 0 {
			shape.Methods = append([]Method(nil), named.Methods...)
		}
	}
	return shape, true
}

// NormalizeInterfaceMethods orders the method set by its Go member identity.
// Identical methods contributed by multiple embeddings collapse to one.
func (t *TypeTable) NormalizeInterfaceMethods(methods []Method) ([]Method, bool) {
	sort.SliceStable(methods, func(i, j int) bool {
		return methodKey(methods[i]) < methodKey(methods[j])
	})
	relations := NewRelations(t)
	out := methods[:0]
	for _, method := range methods {
		if len(out) != 0 && methodKey(out[len(out)-1]) == methodKey(method) {
			if !relations.SignatureIdentical(out[len(out)-1].Signature, method.Signature).OK {
				return methods, false
			}
			continue
		}
		out = append(out, method)
	}
	return out, true
}

func (t *TypeTable) IsFunction(ref TypeRef) (FunctionSignature, bool) {
	underlying := t.Underlying(ref)
	if underlying.Kind != Function || underlying.Node == "" {
		return FunctionSignature{}, false
	}
	node, ok := t.Node(underlying)
	if !ok || node.Signature == nil {
		return FunctionSignature{}, false
	}
	return *node.Signature, true
}

func (t *TypeTable) Assignable(source, target TypeRef) bool {
	return NewRelations(t).Assignable(source, target).OK
}

func (t *TypeTable) Implements(source, target TypeRef) bool {
	return NewRelations(t).Implements(source, target).OK
}

type waitableInfo struct {
	Direction ChannelDir
	Elem      TypeRef
}

func methodKey(method Method) string {
	owner := method.DefinitionModule
	if owner == "" {
		owner = method.ModulePath
	}
	if owner == "" || method.Name == "" || token.IsExportedName(method.Name) {
		return method.Name
	}
	return owner + ":" + method.Name
}

func SortedNodeIDs(t *TypeTable) []TypeID {
	if t == nil {
		return nil
	}
	ids := make([]TypeID, 0, len(t.Nodes))
	for _, node := range t.Nodes {
		ids = append(ids, node.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
