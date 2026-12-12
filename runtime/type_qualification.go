package runtime

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) methodReceiverTypes(valueType string) (*moduleInstance, []string) {
	module := m
	valueType = strings.TrimSpace(valueType)
	if elem, ok := m.resolvedRuntimeType(valueType).PointerElem(); ok {
		inner := elem.String()
		if target, name, ok := m.qualifiedTypeModule(inner); ok {
			module = target
			if module.executable.Types[name].Identity.ModulePath != module.modulePath() {
				name = inner
			}
			return module, []string{"Ptr<" + name + ">", name}
		}
		return module, []string{valueType, inner}
	}
	if target, name, ok := m.qualifiedTypeModule(valueType); ok {
		module = target
		if module.executable.Types[name].Identity.ModulePath != module.modulePath() {
			name = valueType
		}
		return module, []string{name}
	}
	return module, []string{valueType}
}

func (m *moduleInstance) qualifiedTypeModule(typ string) (*moduleInstance, string, bool) {
	typ = strings.TrimSpace(typ)
	if typ == "" || m == nil {
		return nil, "", false
	}
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	if cached, ok := m.qualifiedTypeCache.load(typ); ok && cached.revision == revision {
		return cached.module, cached.name, cached.found
	}
	resolution := qualifiedTypeResolution{revision: revision}
	if dot := strings.LastIndexByte(typ, '.'); dot > 0 && dot < len(typ)-1 {
		path, name := typ[:dot], strings.TrimSpace(typ[dot+1:])
		key := types.TypeKey{ModulePath: path, DeclID: types.DeclID(name)}
		var target *moduleInstance
		if m.modulePath() == path {
			target = m
		} else if m.registry != nil {
			target = m.registry.modules[path]
		}
		if target == nil || target.executable == nil || target.executable.Types[name].Identity != key {
			target = nil
			if m.registry != nil {
				target = m.registry.instances[key]
			}
		}
		if target != nil {
			resolution.module, resolution.name, resolution.found = target, name, true
		}
	}
	m.qualifiedTypeCache.store(typ, resolution)
	return resolution.module, resolution.name, resolution.found
}

func (m *moduleInstance) localizeType(typ string) string {
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return ""
	}
	if m != nil {
		if cached, ok := m.localizeTypeCache.load(typ); ok {
			return cached
		}
	}
	modulePath := ""
	if m != nil && m.executable != nil {
		modulePath = strings.TrimSpace(m.executable.Artifact.Module.Path)
	}
	localized, ok := rewriteRuntimeTypeText(typ, func(key types.TypeKey) types.TypeKey {
		if modulePath != "" && key.ModulePath == modulePath {
			key.ModulePath = ""
		}
		return key
	})
	if ok {
		if m != nil {
			m.localizeTypeCache.store(typ, localized)
		}
		return localized
	}
	if m != nil {
		m.localizeTypeCache.store(typ, typ)
	}
	return typ
}

func (m *moduleInstance) qualifyLocalType(typ string) string {
	typ = strings.TrimSpace(typ)
	if typ == "" || m == nil || m.executable == nil {
		return typ
	}

	if cached, ok := m.qualifyTypeCache.load(typ); ok {
		return cached
	}

	modulePath := strings.TrimSpace(m.executable.Artifact.Module.Path)
	if modulePath == "" {
		return typ
	}
	qualified, ok := rewriteRuntimeTypeText(typ, func(key types.TypeKey) types.TypeKey {
		if key.ModulePath == "" {
			if node, ok := m.executable.Types[string(key.DeclID)]; ok {
				return node.Identity
			}
		}
		return key
	})
	if ok {
		m.qualifyTypeCache.store(typ, qualified)
		return qualified
	}

	m.qualifyTypeCache.store(typ, typ)
	return typ
}
