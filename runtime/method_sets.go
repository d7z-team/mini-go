package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

func methodIdentity(owner, name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if isExportedName(name) {
		return name
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return name
	}
	return owner + "." + name
}

func (m *moduleInstance) valueMethodSet(valueType string) map[string]string {
	valueType = strings.TrimSpace(valueType)
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	if cached, ok := m.valueMethodSetCache.load(valueType); ok && cached.revision == revision {
		return cached.methods
	}
	out := map[string]string{}
	candidates := map[string]promotedRuntimeMethodCandidate{}
	m.collectMethodSetCandidates(m.resolvedRuntimeType(valueType), 0, map[string]struct{}{}, candidates)
	for name, candidate := range candidates {
		if candidate.count == 1 && candidate.signature != "" {
			out[name] = candidate.signature
		}
	}

	m.valueMethodSetCache.store(valueType, methodSetResolution{methods: out, revision: revision})
	return out
}

// declaredMethodSet derives type conformance from immutable type metadata.
// Executable functions are consulted only when a retained call is dispatched.
func (m *moduleInstance) declaredMethodSet(valueType string) map[string]string {
	valueType = strings.TrimSpace(valueType)
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	if cached, ok := m.declaredMethodSetCache.load(valueType); ok && cached.revision == revision {
		return cached.methods
	}
	out := map[string]string{}
	module, typeName, pointerReceiver, ok := m.methodSetOwner(valueType)
	if !ok {
		m.cacheDeclaredMethodSet(valueType, revision, out)
		return out
	}
	decl, ok := module.executable.Types[typeName]
	if !ok {
		m.cacheDeclaredMethodSet(valueType, revision, out)
		return out
	}
	for _, method := range decl.Methods {
		receiver := module.resolvedRuntimeType(method.Receiver)
		if element, pointer := receiver.PointerElem(); pointer {
			if !pointerReceiver {
				continue
			}
			receiver = element
		}
		if receiver.ref().Named != decl.Identity {
			continue
		}
		name := strings.TrimSpace(method.Name)
		signature := types.CanonicalFormatter{Table: &module.executable.Artifact.TypeTable, ExplicitVoid: true}.Signature(method.Signature)
		if name == "" || signature == "" {
			continue
		}
		owner := strings.TrimSpace(method.DefinitionModule)
		if owner == "" {
			owner = strings.TrimSpace(method.ModulePath)
		}
		if owner == "" {
			owner = module.modulePath()
		}
		out[methodIdentity(owner, name)] = signature
	}
	m.cacheDeclaredMethodSet(valueType, revision, out)
	return out
}

func (m *moduleInstance) cacheDeclaredMethodSet(valueType string, revision uint64, methods map[string]string) {
	m.declaredMethodSetCache.store(valueType, methodSetResolution{methods: methods, revision: revision})
}

type promotedRuntimeMethodCandidate struct {
	depth     int
	signature string
	count     int
}

type promotedRuntimeMethodFunctionCandidate struct {
	depth       int
	receiver    vmValue
	module      *moduleInstance
	functionID  string
	signature   string
	receiverTyp string
	count       int
	fault       error
}

type interfaceDispatchPlan struct {
	module      *moduleInstance
	typ         vmType
	function    int
	receiver    vmType
	dereference bool
}

type interfaceCallCache struct {
	entries [4]interfaceDispatchPlan
	count   uint8
	next    uint8
}

func (m *moduleInstance) resolveInterfaceCall(receiver vmValue, inst *preparedInstruction) (vmValue, *moduleInstance, *loadedFunction, error) {
	dynamic, present, err := m.unwrapDynamicInterfaceValue(receiver, "interface call")
	if err != nil {
		return vmValue{}, nil, nil, err
	}
	dynamicType := dynamic.Type
	var cache *interfaceCallCache
	if present && inst.interfaceCallIndex < len(m.interfaceCalls) {
		cache = m.interfaceCalls[inst.interfaceCallIndex].Load()
		if cache != nil {
			for i := uint8(0); i < cache.count; i++ {
				plan := &cache.entries[i]
				if plan.typ != dynamicType {
					continue
				}
				if plan.dereference {
					dynamic, err = derefPointer(dynamic)
					dynamic.Type = plan.receiver
				}
				return dynamic, plan.module, plan.module.executable.FunctionOrder[plan.function], err
			}
		}
	}
	interfaceType := m.resolvedRuntimeType(inst.interfaceCall.InterfaceType)
	method := strings.TrimSpace(inst.interfaceCall.Method)
	if !interfaceType.Valid() {
		return vmValue{}, nil, nil, errors.New("missing interface type")
	}
	if method == "" {
		return vmValue{}, nil, nil, errors.New("missing interface method")
	}
	methods := m.interfaceMethods(interfaceType, map[string]struct{}{})
	expectedSignature, ok := methods[methodIdentity(m.modulePath(), method)]
	if !ok {
		return vmValue{}, nil, nil, fmt.Errorf("interface %s has no method %s", interfaceType, method)
	}
	asserted, err := m.coerceAssignableValue(receiver, interfaceType)
	if err != nil {
		return vmValue{}, nil, nil, err
	}
	dynamic = asserted
	if m.isInterfaceType(dynamic.Type) {
		dynamic, present, err = dynamic.dynamicValue()
		if err != nil {
			return vmValue{}, nil, nil, err
		}
		if !present {
			return vmValue{}, nil, nil, newGuestPanic(fmt.Errorf("nil interface method call: %s.%s", interfaceType, method))
		}
	}
	methodModule, functionID, actualSignature, receiverType, direct := m.methodFunction(dynamic.Type, method)
	cacheable := present && direct && dynamic.Type == dynamicType
	pointerReceiver := dynamic.Type.ShapeKind() == types.Pointer
	if !direct {
		var promotedReceiver vmValue
		promotedReceiver, methodModule, functionID, actualSignature, err = m.promotedMethodFunction(dynamic, method)
		if err != nil {
			return vmValue{}, nil, nil, err
		}
		dynamic = promotedReceiver
	} else {
		dynamic, err = projectMethodReceiver(dynamic, methodModule, receiverType)
		if err != nil {
			return vmValue{}, nil, nil, err
		}
	}
	if actualSignature != expectedSignature {
		return vmValue{}, nil, nil, fmt.Errorf("method %s signature mismatch: got %s, want %s", method, actualSignature, expectedSignature)
	}
	function := methodModule.executable.Functions[functionID]
	if cacheable && inst.interfaceCallIndex < len(m.interfaceCalls) {
		receiver := methodModule.resolvedRuntimeType(methodModule.qualifyLocalType(receiverType))
		next := &interfaceCallCache{}
		if cache != nil {
			*next = *cache
		}
		next.entries[next.next] = interfaceDispatchPlan{
			module: methodModule, typ: dynamicType,
			function: methodModule.executable.FunctionIndexes[functionID], receiver: receiver,
			dereference: pointerReceiver && receiver.ShapeKind() != types.Pointer,
		}
		next.count = min(4, next.count+1)
		next.next = (next.next + 1) % 4
		// A racing miss may win publication. Both plans are immutable and
		// revision-local, so dropping this candidate requires no retry.
		m.interfaceCalls[inst.interfaceCallIndex].CompareAndSwap(cache, next)
	}
	return dynamic, methodModule, function, nil
}

func (m *moduleInstance) methodFunction(valueType any, method string) (*moduleInstance, string, string, string, bool) {
	if m == nil || m.executable == nil {
		return nil, "", "", "", false
	}
	typeText := strings.TrimSpace(m.resolvedRuntimeType(valueType).String())
	method = strings.TrimSpace(method)
	if typeText == "" || method == "" {
		return nil, "", "", "", false
	}
	revision := uint64(0)
	if m.registry != nil {
		revision = m.registry.revision
	}
	cacheKey := typeText + "\x00" + method
	if cached, ok := m.methodFunctionCache.load(cacheKey); ok && cached.revision == revision {
		return cached.module, cached.functionID, cached.signature, cached.receiverType, cached.found
	}
	module, receiverTypes := m.methodReceiverTypes(typeText)
	for _, receiver := range receiverTypes {
		functionID := "method." + receiver + "." + method
		fn, ok := module.executable.Functions[functionID]
		if !ok {
			continue
		}
		bound := fn.Decl.Signature
		if len(bound.Params) == 0 {
			continue
		}
		formatter := types.CanonicalFormatter{Table: &module.executable.Artifact.TypeTable, ExplicitVoid: true}
		receiverType := formatter.Type(bound.Params[0].Type)
		// Only the method symbol uses the local receiver name. The signature
		// keeps all package identities, including types named Error or Int.
		if module.localizeType(receiverType) != receiver {
			continue
		}
		bound.Params = bound.Params[1:]
		signature := formatter.Signature(bound)

		m.methodFunctionCache.store(cacheKey, methodFunctionResolution{
			module: module, functionID: functionID, signature: signature,
			receiverType: receiverType, revision: revision, found: true,
		})
		return module, functionID, signature, receiverType, true
	}

	m.methodFunctionCache.store(cacheKey, methodFunctionResolution{revision: revision})
	return nil, "", "", "", false
}

func mergePromotedRuntimeMethodCandidate(candidates map[string]promotedRuntimeMethodCandidate, name, signature string, depth int) {
	name = strings.TrimSpace(name)
	signature = strings.TrimSpace(signature)
	if name == "" {
		return
	}
	current, ok := candidates[name]
	if !ok || depth < current.depth {
		candidates[name] = promotedRuntimeMethodCandidate{depth: depth, signature: signature, count: 1}
		return
	}
	if depth == current.depth {
		current.count++
		candidates[name] = current
	}
}

func (m *moduleInstance) collectMethodSetCandidates(typ vmType, depth int, seen map[string]struct{}, candidates map[string]promotedRuntimeMethodCandidate) {
	key := typ.String()
	if _, recursive := seen[key]; recursive {
		return
	}
	seen[key] = struct{}{}
	defer delete(seen, key)
	methods := m.declaredMethodSet(key)
	if m.isInterfaceType(typ) {
		methods = m.interfaceMethods(typ, map[string]struct{}{})
	}
	for name, signature := range methods {
		mergePromotedRuntimeMethodCandidate(candidates, name, signature, depth)
	}
	base, pointer := typ.PointerElem()
	if !pointer {
		base = typ
	}
	base = m.resolvedRuntimeType(base).Underlying()
	fields, _ := base.StructFields()
	for _, field := range fields {
		identity := methodIdentity(field.PackagePath, field.Name)
		mergePromotedRuntimeMethodCandidate(candidates, identity, "", depth)
		if field.Embedded {
			embedded := m.resolvedRuntimeType(runtimeTypeWithTable(field.Type, base.table()))
			if pointer && embedded.ShapeKind() != types.Pointer && !m.isInterfaceType(embedded) {
				embedded = m.resolvedRuntimeType("Ptr<" + embedded.String() + ">")
			}
			m.collectMethodSetCandidates(embedded, depth+1, seen, candidates)
		}
	}
}

func (m *moduleInstance) promotedMethodFunction(value vmValue, method string) (vmValue, *moduleInstance, string, string, error) {
	candidate := promotedRuntimeMethodFunctionCandidate{}
	m.collectPromotedMethodFunctionCandidates(value, method, 1, map[string]struct{}{}, &candidate)
	if candidate.count != 1 {
		return vmValue{}, nil, "", "", fmt.Errorf("%s does not implement method %s", value.Type, method)
	}
	if candidate.fault != nil {
		return vmValue{}, nil, "", "", candidate.fault
	}
	projected, err := projectMethodReceiver(candidate.receiver, candidate.module, candidate.receiverTyp)
	if err != nil {
		return vmValue{}, nil, "", "", err
	}
	return projected, candidate.module, candidate.functionID, candidate.signature, nil
}

func mergePromotedRuntimeMethodFunctionCandidate(candidate *promotedRuntimeMethodFunctionCandidate, depth int, receiver vmValue, module *moduleInstance, functionID, signature, receiverType string) {
	if candidate == nil || depth <= 0 || module == nil || strings.TrimSpace(functionID) == "" || strings.TrimSpace(signature) == "" {
		return
	}
	if candidate.count == 0 || depth < candidate.depth {
		*candidate = promotedRuntimeMethodFunctionCandidate{
			depth:       depth,
			receiver:    receiver,
			module:      module,
			functionID:  functionID,
			signature:   signature,
			receiverTyp: receiverType,
			count:       1,
		}
		return
	}
	if depth == candidate.depth {
		candidate.count++
	}
}

func (m *moduleInstance) collectPromotedMethodFunctionCandidates(value vmValue, method string, depth int, seen map[string]struct{}, candidate *promotedRuntimeMethodFunctionCandidate) {
	key := m.resolvedRuntimeType(value.Type).String()
	if _, recursive := seen[key]; recursive {
		return
	}
	seen[key] = struct{}{}
	defer delete(seen, key)
	container := value
	if container.Type.ShapeKind() == types.Pointer {
		loaded, err := derefPointer(container)
		if err != nil {
			return
		}
		container = loaded
	}
	if _, ok := container.payload().(*vmStruct); !ok {
		return
	}
	base := m.resolvedRuntimeType(container.Type).Underlying()
	fields, _ := base.StructFields()
	for _, field := range fields {
		if !field.Embedded {
			continue
		}
		fieldName := strings.TrimSpace(field.Name)
		embedded, err := loadFieldValue(m, container, fieldName)
		if err != nil {
			continue
		}
		embeddedType := m.resolvedRuntimeType(runtimeTypeWithTable(field.Type, base.table()))
		if m.isInterfaceType(embeddedType) {
			var present bool
			embedded, present, err = m.unwrapDynamicInterfaceValue(embedded, embeddedType.String())
			if err != nil {
				return
			}
			if !present {
				signature := m.interfaceMethods(embeddedType, map[string]struct{}{})[methodIdentity(m.modulePath(), method)]
				if signature != "" && (candidate.count == 0 || depth < candidate.depth) {
					*candidate = promotedRuntimeMethodFunctionCandidate{
						depth: depth, count: 1,
						fault: newGuestPanic(fmt.Errorf("nil interface method call: %s.%s", embeddedType, method)),
					}
				}
				continue
			}
		} else if value.Type.ShapeKind() == types.Pointer && embeddedType.ShapeKind() != types.Pointer {
			embedded = embeddedFieldPointer(m, value, fieldName, embeddedType.String())
		}
		methodModule, functionID, signature, receiverType, ok := m.methodFunction(embedded.Type, method)
		if ok {
			mergePromotedRuntimeMethodFunctionCandidate(candidate, depth, embedded, methodModule, functionID, signature, receiverType)
		}
		m.collectPromotedMethodFunctionCandidates(embedded, method, depth+1, seen, candidate)
	}
}

func projectMethodReceiver(value vmValue, methodModule *moduleInstance, receiverType string) (vmValue, error) {
	receiverType = strings.TrimSpace(receiverType)
	if receiverType == "" {
		return vmValue{}, errors.New("missing method receiver type")
	}
	if coerceRuntimeType(receiverType).ShapeKind() == types.Pointer || value.Type.ShapeKind() != types.Pointer {
		return value, nil
	}
	projected, err := derefPointer(value)
	if err != nil {
		return vmValue{}, err
	}
	if methodModule != nil {
		projected.Type = coerceRuntimeType(methodModule.qualifyLocalType(receiverType))
	}
	return projected, nil
}

func (m *moduleInstance) methodSetOwner(valueType any) (*moduleInstance, string, bool, bool) {
	module := m
	typeText := strings.TrimSpace(m.resolvedRuntimeType(valueType).String())
	pointerReceiver := false
	if elem, ok := m.resolvedRuntimeType(valueType).PointerElem(); ok {
		pointerReceiver = true
		typeText = elem.String()
	}
	if target, name, ok := m.qualifiedTypeModule(typeText); ok {
		module = target
		typeText = name
	}
	if module == nil || module.executable == nil {
		return nil, "", false, false
	}
	if _, ok := module.executable.Types[typeText]; !ok {
		return nil, "", false, false
	}
	return module, typeText, pointerReceiver, true
}

func embeddedFieldPointer(module *moduleInstance, container vmValue, fieldName, fieldType string) vmValue {
	identity := ""
	if container.Type.ShapeKind() == types.Pointer {
		identity = fmt.Sprintf("field:%v:%s", referenceComparableIdentity(container.payload()), fieldName)
	}
	return newTargetPointer(&vmPointer{Type: coerceRuntimeType(fieldType), Identity: identity, target: pointerField, module: module, parent: container, field: fieldName})
}
