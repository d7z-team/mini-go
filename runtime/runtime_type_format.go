package runtime

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func rewriteRuntimeTypeText(text string, mapName func(types.TypeKey) types.TypeKey) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false
	}
	table := &types.TypeTable{}
	parser := types.NewParser("", table)
	ref, err := parser.Parse(text)
	if err != nil {
		return "", false
	}
	formatter := types.CanonicalFormatter{Table: table, MapName: mapName, ExplicitVoid: true}
	return formatter.Type(ref), true
}

func runtimeTypeElem(t vmType, kind types.Kind) (vmType, bool) {
	underlying := t.Underlying()
	if underlying.ref().Kind != kind {
		return vmType{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != kind || !node.Elem.Valid() {
		return vmType{}, false
	}
	return underlying.derived(node.Elem), true
}

func (t vmType) Underlying() vmType {
	if t.table() == nil || t.ref().Kind != types.Named {
		return t
	}
	return t.derived(t.underlyingTypeRef())
}

// Prepared types retain their resolved underlying reference. Classification
// reads that reference directly without rebuilding a type view or consulting
// the shared type-table cache on every value access.
func (t vmType) underlyingTypeRef() types.TypeRef {
	if t.table() == nil || t.ref().Kind != types.Named {
		return t.ref()
	}
	if t.underlying() != nil {
		return *t.underlying()
	}
	return t.table().Underlying(t.ref())
}

func (t vmType) Node() (types.TypeNode, bool) {
	if t.table() == nil {
		return types.TypeNode{}, false
	}
	return t.table().Node(t.ref())
}

func namedRuntimeTypeRef(modulePath, declID string) vmType {
	text := declID
	if modulePath != "" {
		text = modulePath + "." + declID
	}
	return vmType{descriptor: &runtimeTypeDescriptor{Ref: types.TypeRef{Kind: types.Named, Named: types.TypeKey{
		ModulePath: modulePath,
		DeclID:     types.DeclID(declID),
	}}, text: text}}
}

func canonicalRuntimeTypeRef(ref types.TypeRef) types.TypeRef {
	if ref.Kind == types.Named && ref.Named.ModulePath != "" && ref.Named.DeclID != "" {
		ref.Node = ""
	}
	return ref
}
