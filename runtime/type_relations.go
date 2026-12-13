package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func (m *moduleInstance) coerceAssignableValue(value vmValue, target any) (vmValue, error) {
	return m.coerceAssignableRuntimeValue(value, m.resolvedRuntimeType(target), false)
}

func (m *moduleInstance) coerceAssignableRuntimeValue(value vmValue, targetType vmType, targetVariadic bool) (vmValue, error) {
	if !targetType.Valid() {
		return vmValue{}, errors.New("missing target type")
	}
	if targetType.Equal(value.Type) {
		value.Type = targetType
		return value, nil
	}
	targetText := targetType.String()
	if targetType.ref().Kind == types.Any {
		if value.Type.ref().Kind == types.Any {
			return value, nil
		}
		if value.dynamicType.descriptor != nil {
			value.Type = targetType
			return value, nil
		}
		return newVMValue(targetType, value), nil
	}
	if targetType.ShapeKind() == types.Interface {
		out, ok := m.assertInterfaceValue(value, targetType)
		if !ok {
			candidateType := value.Type.String()
			if candidate, present, err := m.unwrapDynamicInterfaceValue(value, targetText); err == nil && present {
				candidateType = candidate.Type.String()
			}
			return vmValue{}, fmt.Errorf("type assertion failed: %s does not implement %s", candidateType, targetText)
		}
		out.Type = targetType
		return out, nil
	}
	if value.Type.ref().Kind == types.Any {
		inner, present, err := value.dynamicValue()
		if err != nil {
			return vmValue{}, errors.New("invalid Any value")
		}
		if !present {
			if m.nilAssignableRuntimeType(targetText) {
				return m.zeroValue(targetType), nil
			}
			return vmValue{}, fmt.Errorf("type assertion failed: nil is not %s", targetText)
		}
		value = inner
	} else if m.isInterfaceType(value.Type) {
		inner, present, err := value.dynamicValue()
		if err != nil {
			return vmValue{}, fmt.Errorf("invalid interface value: type=%s data=%T", value.Type, value.payload())
		}
		if !present {
			return vmValue{}, fmt.Errorf("type assertion failed: nil interface is not %s", targetText)
		}
		value = inner
	}
	if m.isFunctionType(targetText) {
		if _, function := value.payload().(functionRef); function {
			if !m.functionValueAssignable(value, targetText, &targetVariadic) {
				return vmValue{}, fmt.Errorf("type assertion failed: %s is not %s", value.Type, targetText)
			}
			value.Type = targetType
			return value, nil
		}
	}
	if !m.assignableType(value.Type, targetType) {
		return vmValue{}, fmt.Errorf("type assertion failed: %s is not %s", value.Type, targetText)
	}
	value.Type = targetType
	return value, nil
}

func (m *moduleInstance) typeAssertionValueWithVariadic(value vmValue, target any, targetVariadic bool) (vmValue, error) {
	out, ok, err := m.typeAssertionOKWithVariadic(value, target, targetVariadic)
	if err != nil {
		return vmValue{}, err
	}
	if !ok {
		return vmValue{}, fmt.Errorf("type assertion failed: %s is not %s", value.Type, m.resolvedRuntimeType(target))
	}
	return out, nil
}

func (m *moduleInstance) typeAssertOKValueWithVariadic(value vmValue, target any, targetVariadic bool) (vmValue, vmValue, error) {
	out, ok, err := m.typeAssertionOKWithVariadic(value, target, targetVariadic)
	if err != nil {
		return vmValue{}, vmValue{}, err
	}
	return out, newVMValue("Bool", ok), nil
}

func (m *moduleInstance) typeAssertionOKWithVariadic(value vmValue, target any, targetVariadic bool) (vmValue, bool, error) {
	out, ok, err := m.matchTypeAssertion(value, target, targetVariadic)
	if err == nil && !ok {
		out = m.zeroValue(target)
	}
	return out, ok, err
}

// matchTypeAssertion leaves failed assertions unmaterialized. Only an actual
// comma-ok expression needs the target's zero value.
func (m *moduleInstance) matchTypeAssertion(value vmValue, target any, targetVariadic bool) (vmValue, bool, error) {
	targetType := m.resolvedRuntimeType(target)
	targetText := targetType.String()
	if targetText == "" {
		return vmValue{}, false, errors.New("missing target type")
	}
	if value.dynamicType.descriptor != nil && targetType.ShapeKind() != types.Interface && targetType.ShapeKind() != types.Function &&
		targetType.ref().Kind != types.Any && !targetType.Primitive(types.PrimitiveFunction) {
		// Primitive and declared type identities do not depend on a table's
		// structural node IDs. Read the owned descriptor directly; function
		// and interface targets retain their signature and method checks.
		if sameConcreteTypeIdentity(value.dynamicType, targetType) {
			out, present, err := value.dynamicValue()
			if err != nil || !present {
				return vmValue{}, false, err
			}
			out.Type = targetType
			return out, true, nil
		}
	}
	if isNilDynamicInterface(m, value) {
		return vmValue{}, false, nil
	}
	if targetType.ref().Kind == types.Any {
		if value.Type.ref().Kind == types.Any {
			return value, true, nil
		}
		if m.isInterfaceType(value.Type) {
			if value.dynamicType.descriptor != nil {
				value.Type = targetType
				return value, true, nil
			}
			inner, ok := value.payload().(vmValue)
			if !ok {
				return vmValue{}, false, fmt.Errorf("invalid interface value: type=%s data=%T", value.Type, value.payload())
			}
			return newVMValue(targetType, inner), true, nil
		}
		return newVMValue(targetType, value), true, nil
	}
	if _, interfaceTarget := targetType.InterfaceInfo(); interfaceTarget {
		var ok bool
		var err error
		value, ok, err = m.unwrapDynamicInterfaceValue(value, targetText)
		if err != nil {
			return vmValue{}, false, err
		}
		if !ok {
			return vmValue{Type: targetType}, true, nil
		}
		if m.implementsInterface(value.Type, targetType) {
			return newVMValue(targetType, value), true, nil
		}
		return vmValue{}, false, nil
	}
	if value.Type.ref().Kind == types.Any {
		inner, present, err := value.dynamicValue()
		if err != nil || !present {
			return vmValue{}, false, errors.New("invalid Any value")
		}
		value = inner
	} else if m.isInterfaceType(value.Type) {
		inner, present, err := value.dynamicValue()
		if err != nil || !present {
			return vmValue{}, false, fmt.Errorf("invalid interface value: type=%s data=%T", value.Type, value.payload())
		}
		value = inner
	}
	if targetType.ShapeKind() == types.Function || targetType.Primitive(types.PrimitiveFunction) {
		if _, ok := value.payload().(functionRef); ok {
			if !m.functionValueAssignable(value, targetText, &targetVariadic) {
				return vmValue{}, false, nil
			}
			value.Type = targetType
			return value, true, nil
		}
	}
	if !m.sameRuntimeType(value.Type, targetType) {
		return vmValue{}, false, nil
	}
	value.Type = targetType
	return value, true, nil
}

func (m *moduleInstance) assignableType(source, target any) bool {
	sourceType := m.resolvedRuntimeType(source)
	targetType := m.resolvedRuntimeType(target)
	if !sourceType.Valid() || !targetType.Valid() {
		return false
	}
	if targetType.ref().Kind == types.Any {
		return true
	}
	if sourceType.Equal(targetType) || m.sameRuntimeType(sourceType, targetType) {
		return true
	}
	if m.isInterfaceType(targetType) {
		return m.implementsInterface(sourceType, targetType)
	}
	if m.isInterfaceType(sourceType) {
		return false
	}
	if m.waitableAssignableType(sourceType, targetType) {
		return true
	}
	sourceUnderlying := m.underlyingRuntimeType(sourceType)
	targetUnderlying := m.underlyingRuntimeType(targetType)
	if sourceUnderlying == "" || targetUnderlying == "" || sourceUnderlying != targetUnderlying {
		return false
	}
	return sourceType.ref().Kind != types.Named || targetType.ref().Kind != types.Named
}

func (m *moduleInstance) convertibleType(source, target any) bool {
	sourceType := m.resolvedRuntimeType(source)
	targetType := m.resolvedRuntimeType(target)
	if !sourceType.Valid() || !targetType.Valid() {
		return false
	}
	if m.assignableType(sourceType, targetType) {
		return true
	}
	if m.isInterfaceType(targetType) || m.isInterfaceType(sourceType) {
		return false
	}
	if table := sourceType.table(); table != nil && table == targetType.table() && types.NewRelations(table).Convertible(sourceType.ref(), targetType.ref()) {
		return true
	}
	// Dynamic types can belong to distinct tables. Resolve named components
	// through their owners before comparing structural types.
	if m.conversionUnderlyingIdentical(sourceType, targetType) {
		return true
	}
	if sourceType.ref().Kind == types.Pointer && targetType.ref().Kind == types.Pointer {
		left, _ := sourceType.PointerElem()
		right, _ := targetType.PointerElem()
		return m.conversionUnderlyingIdentical(left, right)
	}
	if sourceType.ShapeKind() == types.Waitable || targetType.ShapeKind() == types.Waitable {
		return false
	}
	if sourceType.Primitive(types.PrimitiveString) && m.textSliceElement(targetType).Valid() ||
		targetType.Primitive(types.PrimitiveString) && m.textSliceElement(sourceType).Valid() {
		return true
	}
	if elem, ok := sourceType.SliceElem(); ok {
		if ptr, ok := targetType.PointerElem(); ok {
			targetType = m.resolvedRuntimeType(ptr)
		}
		_, other, array := targetType.ArrayInfo()
		return array && m.sameRuntimeType(elem, other)
	}
	a, an := sourceType.NumericInfo()
	b, bn := targetType.NumericInfo()
	return an && (bn && (a.Kind == types.NumericComplex) == (b.Kind == types.NumericComplex) ||
		targetType.Primitive(types.PrimitiveString) && (a.Kind == types.NumericUnsigned || a.Kind == types.NumericSigned))
}

func (m *moduleInstance) isFunctionType(typ any) bool {
	_, _, ok := m.functionTypeInfo(typ)
	return ok
}

func (m *moduleInstance) functionTypeInfo(typ any) (string, bool, bool) {
	typeText := strings.TrimSpace(m.resolvedRuntimeType(typ).String())
	if typeText == "" {
		return "", false, false
	}
	if owner, name, ok := m.namedRuntimeType(typeText); ok {
		if owner == nil || owner.executable == nil {
			return "", false, false
		}
		decl, ok := owner.executable.Types[name]
		if !ok {
			return "", false, false
		}
		signature, variadic, ok := owner.functionTypeInfo(owner.formatType(decl.Underlying))
		if !ok {
			return "", false, false
		}
		return signature, variadic, true
	}
	runtimeType := m.resolvedRuntimeType(typeText)
	info, ok := runtimeType.FunctionInfo()
	if !ok {
		return "", false, false
	}
	signatureInfo := info.Signature
	variadic := signatureInfo.Variadic
	signatureInfo.Variadic = false
	signature := types.FormatSignature(runtimeType.table(), signatureInfo)
	return m.qualifyLocalType(signature), variadic, true
}

func (m *moduleInstance) functionValueAssignable(value vmValue, target any, explicitVariadic ...*bool) bool {
	ref, ok := value.payload().(functionRef)
	if !ok || m == nil || m.executable == nil {
		return false
	}
	owner := m
	if ref.exact != nil {
		owner = ref.exact
	} else if modulePath := strings.TrimSpace(ref.ModulePath); modulePath != "" && modulePath != m.modulePath() {
		if m.registry == nil {
			return false
		}
		var found bool
		owner, found = m.registry.module(modulePath)
		if !found {
			return false
		}
	}
	if owner == nil || owner.executable == nil {
		return false
	}
	function, ok := owner.executable.Functions[ref.FunctionID]
	if !ok {
		return false
	}
	sourceSignature := types.FormatSignature(&owner.executable.Artifact.TypeTable, function.Decl.Signature)
	sourceSignature, _, sourceOK := owner.functionTypeInfo(sourceSignature)
	if !sourceOK {
		return false
	}
	targetSignature, targetVariadic, ok := m.functionTypeInfo(target)
	if !ok || sourceSignature != targetSignature {
		return false
	}
	targetText := m.resolvedRuntimeType(target).String()
	if _, _, named := m.namedRuntimeType(targetText); !named {
		if !targetVariadic && len(explicitVariadic) != 0 && explicitVariadic[0] != nil {
			targetVariadic = *explicitVariadic[0]
		}
	}
	return function.Decl.Signature.Variadic == targetVariadic
}

func (m *moduleInstance) waitableAssignableType(source, target any) bool {
	sourceChannel, sourceOK := m.waitableTypeInfo(m.underlyingRuntimeType(source))
	targetChannel, targetOK := m.waitableTypeInfo(m.underlyingRuntimeType(target))
	if !sourceOK || !targetOK {
		return false
	}
	if sourceChannel.direction != types.ChannelBoth {
		return false
	}
	if !m.sameRuntimeType(sourceChannel.elem, targetChannel.elem) {
		return false
	}
	return m.resolvedRuntimeType(source).ref().Kind != types.Named || m.resolvedRuntimeType(target).ref().Kind != types.Named
}

type waitableTypeInfo struct {
	direction types.ChannelDir
	elem      vmType
}

func (m *moduleInstance) waitableTypeInfo(typ any) (waitableTypeInfo, bool) {
	info, ok := m.resolvedRuntimeType(typ).WaitableInfo()
	if !ok || strings.TrimSpace(info.Elem.String()) == "" {
		return waitableTypeInfo{}, false
	}
	return waitableTypeInfo{direction: info.Direction, elem: info.Elem}, true
}

func (m *moduleInstance) sameRuntimeType(left, right any) bool {
	leftType := m.resolvedRuntimeType(left)
	rightType := m.resolvedRuntimeType(right)
	if leftType.Equal(rightType) {
		return true
	}
	return m.runtimeTypeIdentity(leftType) == m.runtimeTypeIdentity(rightType)
}

func (m *moduleInstance) runtimeTypeIdentity(typ any) string {
	resolvedType := m.resolvedRuntimeType(typ)
	typeText := strings.TrimSpace(resolvedType.String())
	if typeText == "" {
		return ""
	}
	if m != nil {
		revision := uint64(0)
		if m.registry != nil {
			revision = m.registry.revision
		}
		if cached, ok := m.typeIdentityCache.load(typeText); ok && cached.revision == revision {
			return cached.text
		}
		var identity string
		if module, name, ok := m.namedRuntimeType(typeText); ok {
			identity = types.FormatWithTable(&module.executable.Artifact.TypeTable, types.Ref(module.executable.Types[name]))
		} else {
			identity = m.qualifyLocalType(typeText)
		}
		// Alias declarations can occur inside pointers, slices, and signatures,
		// not just at the outermost type. Resolve their named leaves using the
		// originating table before caching the qualified identity.
		if resolvedType.table() != nil && m.executable != nil {
			if normalized, ok := types.RewriteCanonicalText(identity, func(name string) (string, bool) {
				ref := runtimeTypeFromText(name).ref()
				if ref.Kind != types.Named {
					return name, true
				}
				for _, table := range []*types.TypeTable{resolvedType.table(), &m.executable.Artifact.TypeTable} {
					target := types.NewRelations(table).ResolveAlias(ref)
					if target != ref {
						return types.FormatWithTable(table, target), true
					}
				}
				if m.registry != nil {
					if owner, ok := m.registry.module(ref.Named.ModulePath); ok {
						if export, ok := owner.executable.Exports[string(ref.Named.DeclID)]; ok && export.Kind == "type" {
							return types.FormatWithTable(&owner.executable.Artifact.TypeTable, export.Type), true
						}
					}
				}
				return name, true
			}); ok {
				identity = normalized
			}
		}

		m.typeIdentityCache.store(typeText, typeTextResolution{text: identity, revision: revision, found: true})
		return identity
	}
	if module, name, ok := m.namedRuntimeType(typeText); ok {
		return types.FormatWithTable(&module.executable.Artifact.TypeTable, types.Ref(module.executable.Types[name]))
	}
	return typeText
}

func (m *moduleInstance) underlyingRuntimeType(typ any) string {
	typeText := strings.TrimSpace(m.resolvedRuntimeType(typ).String())
	if typeText == "" {
		return ""
	}
	if module, name, ok := m.namedRuntimeType(typeText); ok {
		return module.underlyingRuntimeTypeInModule(name)
	}
	if m != nil {
		return m.qualifyLocalType(typeText)
	}
	return typeText
}

func (m *moduleInstance) underlyingRuntimeTypeInModule(name string) string {
	if m == nil || m.executable == nil {
		return strings.TrimSpace(name)
	}
	current := strings.TrimSpace(name)
	seen := map[string]struct{}{}
	for i := 0; i < 32; i++ {
		if _, recursive := seen[current]; recursive {
			return m.qualifyLocalType(current)
		}
		seen[current] = struct{}{}
		decl, ok := m.executable.Types[current]
		if !ok {
			return m.qualifyLocalType(current)
		}
		next := strings.TrimSpace(m.formatType(decl.Underlying))
		if next == "" || next == current {
			return m.qualifyLocalType(current)
		}
		if target, targetName, ok := m.qualifiedTypeModule(next); ok {
			if target == m && targetName == current {
				return m.qualifyLocalType(current)
			}
			return target.underlyingRuntimeTypeInModule(targetName)
		}
		if _, ok := m.executable.Types[next]; ok {
			current = next
			continue
		}
		return m.qualifyLocalType(next)
	}
	return m.qualifyLocalType(current)
}

func (m *moduleInstance) namedRuntimeType(typ string) (*moduleInstance, string, bool) {
	typ = strings.TrimSpace(typ)
	if typ == "" || m == nil || types.IsBuiltinTypeName(typ) {
		return nil, "", false
	}
	if m.executable != nil {
		if _, ok := m.executable.Types[typ]; ok {
			return m, typ, true
		}
	}
	return m.qualifiedTypeModule(typ)
}

func (m *moduleInstance) modulePath() string {
	if m == nil || m.executable == nil {
		return ""
	}
	return strings.TrimSpace(m.executable.Artifact.Module.Path)
}

func isNilDynamicInterface(m *moduleInstance, value vmValue) bool {
	if value.dynamicType.descriptor != nil {
		return false
	}
	if value.Type.ref().Kind == types.Any || m.isInterfaceType(value.Type) {
		_, present, err := value.dynamicValue()
		return err == nil && !present
	}
	return false
}
