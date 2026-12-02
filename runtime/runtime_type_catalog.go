package runtime

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) resolvedRuntimeType(value any) vmType {
	switch value := value.(type) {
	case vmType:
		if value.ref().Kind != types.Named || value.underlying() != nil {
			if value.table() != nil || m == nil || m.executable == nil {
				return value
			}
			resolved := runtimeTypeWithTable(value.ref(), &m.executable.Artifact.TypeTable)
			resolved = resolved.withDisplay(value.display(), resolved.isStandalone())
			return resolved
		}
		if m != nil {
			if cached, ok := m.resolvedRuntimeTypes.load(value.ref()); ok {
				return cached
			}
			resolved := m.resolveNamedRuntimeType(value)
			if resolved.ShapeKind() == types.Named && m.vm != nil {
				if known, ok := m.vm.valueLayouts.resolvedType(value); ok {
					resolved = known
				}
			}
			if resolved.ShapeKind() != types.Named {
				m.resolvedRuntimeTypes.store(value.ref(), resolved)
			}
			return resolved
		}
		if value.table() != nil || m == nil || m.executable == nil {
			return value
		}
		resolved := runtimeTypeWithTable(value.ref(), &m.executable.Artifact.TypeTable)
		resolved = resolved.withDisplay(value.display(), resolved.isStandalone())
		return resolved
	case types.TypeRef:
		return m.runtimeType(value)
	case string:
		text := strings.TrimSpace(value)
		if text == "" {
			return vmType{}
		}
		if m != nil {
			if cached, ok := m.runtimeTypeCache.load(text); ok {
				return m.resolvedRuntimeType(cached)
			}
		}
		if owner, name, ok := m.namedRuntimeType(text); ok && owner != nil && owner.executable != nil {
			if node, found := owner.executable.Types[name]; found {
				if node.Alias && node.AliasTarget.Valid() {
					resolved := owner.resolvedRuntimeType(owner.runtimeType(node.AliasTarget))
					m.cacheRuntimeType(text, resolved)
					return resolved
				}
				resolved := runtimeTypeWithTable(types.TypeRef{Kind: types.Named, Named: types.TypeKey{
					ModulePath: owner.modulePath(), DeclID: types.DeclID(name),
				}}, &owner.executable.Artifact.TypeTable)
				m.cacheRuntimeType(text, resolved)
				return resolved
			}
		}
		parsed := runtimeTypeFromText(text)
		if m != nil && m.executable != nil && parsed.table() == nil {
			parsed = parsed.withTable(&m.executable.Artifact.TypeTable)
		}
		m.cacheRuntimeType(text, parsed)
		return parsed
	default:
		return vmType{}
	}
}

func (m *moduleInstance) resolveNamedRuntimeType(value vmType) vmType {
	if value.isStandalone() {
		if owner, name, ok := m.namedRuntimeType(value.String()); ok && owner != nil && owner.executable != nil {
			if node, found := owner.executable.Types[name]; found {
				if node.Alias && node.AliasTarget.Valid() {
					return owner.resolvedRuntimeType(owner.runtimeType(node.AliasTarget))
				}
				return runtimeTypeWithTable(types.TypeRef{Kind: types.Named, Named: types.TypeKey{
					ModulePath: owner.modulePath(), DeclID: types.DeclID(name),
				}}, &owner.executable.Artifact.TypeTable)
			}
		}
	}
	if value.ref().Named.ModulePath != "" && value.ref().Named.DeclID != "" {
		var owner *moduleInstance
		if m.modulePath() == value.ref().Named.ModulePath {
			owner = m
		} else if m.registry != nil {
			owner, _ = m.registry.module(value.ref().Named.ModulePath)
		}
		if owner != nil && owner.executable != nil {
			if node, ok := owner.executable.Types[string(value.ref().Named.DeclID)]; ok {
				if node.Alias && node.AliasTarget.Valid() {
					return owner.resolvedRuntimeType(owner.runtimeType(node.AliasTarget))
				}
				return runtimeTypeWithTable(canonicalRuntimeTypeRef(value.ref()), &owner.executable.Artifact.TypeTable)
			}
		}
		if value.table() != nil {
			if node, ok := value.table().Named(value.ref().Named); ok && (node.Underlying.Valid() || node.AliasTarget.Valid()) {
				return value
			}
		}
	}
	if value.table() != nil || m.executable == nil {
		return value
	}
	resolved := runtimeTypeWithTable(value.ref(), &m.executable.Artifact.TypeTable)
	resolved = resolved.withDisplay(value.display(), resolved.isStandalone())
	return resolved
}

func (m *moduleInstance) cacheRuntimeType(text string, runtimeType vmType) {
	if m == nil {
		return
	}

	m.runtimeTypeCache.store(text, runtimeType)
}
