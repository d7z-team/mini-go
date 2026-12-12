package runtime

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) isInterfaceType(typ any) bool {
	return m.resolvedRuntimeType(typ).ShapeKind() == types.Interface
}

func (m *moduleInstance) nilAssignableRuntimeType(typ any) bool {
	runtimeType := m.resolvedRuntimeType(typ)
	if !runtimeType.Valid() {
		return false
	}
	if runtimeType.ref().Kind == types.Any || runtimeType.Primitive(types.PrimitiveFunction) {
		return true
	}
	if m.isInterfaceType(runtimeType) {
		return true
	}
	if m.isWaitableTypeName(runtimeType) {
		return true
	}
	switch runtimeType.ShapeKind() {
	case types.Pointer, types.Slice, types.Map, types.Function:
		return true
	}
	return false
}

func (m *moduleInstance) interfaceType(typ string) (string, bool) {
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return "", false
	}
	revision := uint64(0)
	if m != nil && m.registry != nil {
		revision = m.registry.revision
	}
	if m != nil {
		if cached, ok := m.interfaceTypeCache.load(typ); ok && cached.revision == revision {
			return cached.text, cached.found
		}
	}
	resolved := ""
	found := false
	if m.resolvedRuntimeType(typ).ShapeKind() == types.Interface {
		resolved, found = typ, true
	} else if m != nil {
		if underlying, ok := m.underlyingType(typ); ok && m.resolvedRuntimeType(underlying).ShapeKind() == types.Interface {
			resolved, found = underlying, true
		}
	}
	if m != nil {
		m.interfaceTypeCache.store(typ, typeTextResolution{text: resolved, revision: revision, found: found})
	}
	return resolved, found
}

func (m *moduleInstance) assertInterfaceValue(value vmValue, target vmType) (vmValue, bool) {
	var ok bool
	var err error
	value, ok, err = m.unwrapDynamicInterfaceValue(value, target.String())
	if err != nil {
		return vmValue{}, false
	}
	if !ok {
		return vmValue{Type: target}, true
	}
	if m.implementsInterface(value.Type, target) {
		return newVMValue(target, value), true
	}
	return vmValue{}, false
}

func (m *moduleInstance) unwrapDynamicInterfaceValue(value vmValue, target string) (vmValue, bool, error) {
	shape := value.Type.ShapeKind()
	if shape != types.Any && shape != types.Interface {
		return value, true, nil
	}
	inner, present, err := value.dynamicValue()
	if err != nil {
		return vmValue{}, false, fmt.Errorf("invalid dynamic value for %s: %w", target, err)
	}
	return inner, present, nil
}

func (m *moduleInstance) implementsInterface(valueType, target vmType) bool {
	resolvedValue := m.resolvedRuntimeType(valueType)
	resolvedTarget := m.resolvedRuntimeType(target)
	valueTypeText := resolvedValue.String()
	if resolvedTarget.ref().Kind == types.Any {
		return true
	}
	if sameNamedRuntimeType(resolvedValue, resolvedTarget) {
		return true
	}
	if resolvedValue.Equal(resolvedTarget) {
		return true
	}
	if m.interfaceHasTypeSet(resolvedTarget, nil) || m.interfaceHasTypeSet(resolvedValue, nil) {
		return false
	}
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	cacheKey := [2]vmType{resolvedValue, resolvedTarget}
	if cached, ok := m.interfaceImplementationCache.load(cacheKey); ok && cached.revision == revision {
		return cached.value
	}
	methods := m.interfaceMethods(resolvedTarget, map[string]struct{}{})
	if len(methods) == 0 {
		if m.isInterfaceType(resolvedTarget) {
			m.cacheInterfaceImplementation(cacheKey, revision, true)
			return true
		}
		m.cacheInterfaceImplementation(cacheKey, revision, false)
		return false
	}
	available := m.valueMethodSet(valueTypeText)
	if sourceMethods := m.interfaceMethods(resolvedValue, map[string]struct{}{}); len(sourceMethods) != 0 || m.isInterfaceType(valueType) {
		available = sourceMethods
	}
	for name, signature := range methods {
		if available[name] != signature {
			m.cacheInterfaceImplementation(cacheKey, revision, false)
			return false
		}
	}
	m.cacheInterfaceImplementation(cacheKey, revision, true)
	return true
}

func (m *moduleInstance) cacheInterfaceImplementation(key [2]vmType, revision uint64, value bool) {
	m.interfaceImplementationCache.store(key, boolResolution{value: value, revision: revision})
}

func sameNamedRuntimeType(left, right vmType) bool {
	return left.ref().Kind == types.Named && right.ref().Kind == types.Named && left.ref().Named == right.ref().Named
}

func (m *moduleInstance) interfaceMethods(runtimeType vmType, seen map[string]struct{}) map[string]string {
	typ := runtimeType.String()
	if typ == "" {
		return nil
	}
	if _, recursive := seen[typ]; recursive {
		return nil
	}
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	topLevel := len(seen) == 0
	if topLevel {
		if cached, ok := m.interfaceMethodsCache.load(runtimeType); ok && cached.revision == revision {
			return cached.methods
		}
	}
	seen[typ] = struct{}{}
	defer delete(seen, typ)
	out := map[string]string{}
	if owner, decl, ok := m.interfaceTypeDecl(typ); ok {
		for _, method := range decl.Methods {
			name := strings.TrimSpace(method.Name)
			signature := types.FormatSignature(&owner.executable.Artifact.TypeTable, method.Signature)
			if name == "" || signature == "" {
				continue
			}
			methodOwner := strings.TrimSpace(method.ModulePath)
			if methodOwner == "" {
				methodOwner = owner.modulePath()
			}
			signature = owner.qualifyLocalType(signature)
			out[methodIdentity(methodOwner, name)] = signature
		}
		if topLevel {
			m.cacheInterfaceMethods(runtimeType, revision, out)
		}
		return out
	}
	info, ok := runtimeType.InterfaceInfo()
	if !ok {
		if topLevel {
			m.cacheInterfaceMethods(runtimeType, revision, nil)
		}
		return nil
	}
	for _, method := range info.Methods {
		name := strings.TrimSpace(method.Name)
		if name == "" || name == "_" {
			continue
		}
		owner := strings.TrimSpace(method.ModulePath)
		if owner == "" || runtimeType.isStandalone() && owner == "runtime" {
			owner = m.modulePath()
		}
		signature := m.qualifyLocalType(types.FormatSignature(runtimeType.table(), method.Signature))
		if signature != "" {
			out[methodIdentity(owner, name)] = signature
		}
	}
	for _, term := range info.Terms {
		if term.Approx || term.Union {
			continue
		}
		member := strings.TrimSpace(types.FormatWithTable(runtimeType.table(), term.Type))
		if _, ok := m.interfaceType(member); !ok {
			continue
		}
		for identity, signature := range m.interfaceMethods(m.resolvedRuntimeType(member), seen) {
			out[identity] = signature
		}
	}
	if topLevel {
		m.cacheInterfaceMethods(runtimeType, revision, out)
	}
	return out
}

func (m *moduleInstance) cacheInterfaceMethods(typ vmType, revision uint64, methods map[string]string) {
	m.interfaceMethodsCache.store(typ, methodSetResolution{methods: methods, revision: revision})
}

func (m *moduleInstance) interfaceTypeDecl(typ string) (*moduleInstance, types.TypeNode, bool) {
	if m == nil || m.executable == nil {
		return nil, types.TypeNode{}, false
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return nil, types.TypeNode{}, false
	}
	module := m
	name := typ
	if target, localName, ok := m.qualifiedTypeModule(typ); ok {
		module = target
		name = localName
	}
	decl, ok := module.executable.Types[name]
	if !ok {
		return nil, types.TypeNode{}, false
	}
	underlying := module.formatType(decl.Underlying)
	if m.resolvedRuntimeType(underlying).ShapeKind() != types.Interface {
		return nil, types.TypeNode{}, false
	}
	return module, decl, true
}

func (m *moduleInstance) interfaceHasTypeSet(runtimeType vmType, seen map[vmType]struct{}) bool {
	info, ok := runtimeType.InterfaceInfo()
	if !ok {
		return false
	}
	if info.TypeSet {
		return true
	}
	if len(info.Terms) == 0 {
		return false
	}
	if _, recursive := seen[runtimeType]; recursive {
		return false
	}
	if seen == nil {
		seen = make(map[vmType]struct{})
	}
	seen[runtimeType] = struct{}{}
	defer delete(seen, runtimeType)
	for _, term := range info.Terms {
		if term.Approx || term.Union {
			return true
		}
		if term.Type.Kind == types.Any {
			continue
		}
		nested := m.resolvedRuntimeType(runtimeType.derived(term.Type))
		if m.isInterfaceType(nested) {
			if m.interfaceHasTypeSet(nested, seen) {
				return true
			}
			continue
		}
		// A bare canonical member that is not a known interface is a
		// singleton type term. This keeps interface{Int} distinct from
		// interface{Reader} after the compiler has emitted bytecode.
		return true
	}
	return false
}
