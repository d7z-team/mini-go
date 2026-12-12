package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) initTypeRefs() {
	if l.typeTable == nil {
		l.typeTable = &types.TypeTable{}
	}
	if l.typeParser == nil {
		l.typeParser = types.NewParser(l.modulePath, l.typeTable)
	}
	if l.typeRefs == nil {
		l.typeRefs = map[string]types.TypeRef{}
	}
	l.relations = types.NewRelations(l.typeTable)
}

func (l *lowerer) typeRef(text string) (types.TypeRef, bool) {
	l.initTypeRefs()
	if ref, ok := l.typeRefs[text]; ok {
		return ref, ref.Valid()
	}
	canonical := strings.TrimSpace(l.resolveType(text))
	if canonical == "" {
		return types.TypeRef{}, false
	}
	if ref, ok := l.typeRefs[canonical]; ok {
		return ref, ref.Valid()
	}
	ref, err := l.typeParser.Parse(canonical)
	if err != nil || !ref.Valid() {
		return types.TypeRef{}, false
	}
	l.typeRefs[canonical] = ref
	return ref, true
}

func (l *lowerer) typeView(text string) (types.TypeView, bool) {
	ref, ok := l.typeRef(text)
	if !ok {
		return types.TypeView{}, false
	}
	return types.View(l.typeTable, ref), true
}

func (l *lowerer) typeRelations() types.Relations {
	l.initTypeRefs()
	return l.relations
}

func (l *lowerer) typeRefString(ref types.TypeRef) string {
	if !ref.Valid() {
		return ""
	}
	if text, ok := l.typeTextCache[ref]; ok {
		return text
	}
	text := l.canonicalFormatter().Type(ref)
	if text != "" && l.typeTextCache != nil {
		l.typeTextCache[ref] = text
	}
	return text
}

func (l *lowerer) typeStringsFromRefs(refs []types.TypeRef) []string {
	texts := make([]string, len(refs))
	for i, ref := range refs {
		texts[i] = l.typeRefString(ref)
	}
	return texts
}

func (l *lowerer) signatureParamTypes(signature types.FunctionSignature) []string {
	texts := make([]string, len(signature.Params))
	for i, param := range signature.Params {
		texts[i] = l.typeRefString(param.Type)
	}
	return texts
}

func (l *lowerer) signatureResultTypes(signature types.FunctionSignature) []string {
	return l.typeStringsFromRefs(signature.Results)
}

func (l *lowerer) signatureString(signature types.FunctionSignature) string {
	return l.canonicalFormatter().Signature(signature)
}

func (l *lowerer) canonicalFormatter() types.CanonicalFormatter {
	return types.CanonicalFormatter{Table: l.typeTable, MapName: func(key types.TypeKey) types.TypeKey {
		if l.isCurrentModulePath(key.ModulePath) && !types.IsBuiltinTypeName(string(key.DeclID)) {
			key.ModulePath = ""
		}
		return key
	}}
}

func (l *lowerer) isCurrentModulePath(modulePath string) bool {
	modulePath = strings.TrimSpace(modulePath)
	if modulePath == "" {
		return false
	}
	if modulePath == strings.TrimSpace(l.modulePath) {
		return true
	}
	return l.program != nil && modulePath == strings.TrimSpace(l.program.ModulePath)
}
