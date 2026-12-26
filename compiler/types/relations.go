package types

import "github.com/d7z-team/mini-go/compiler/token"

type RelationCode string

const (
	RelationOK                        RelationCode = "relation.ok"
	RelationInvalid                   RelationCode = "relation.invalid"
	RelationNotIdentical              RelationCode = "relation.not_identical"
	RelationUnderlyingMismatch        RelationCode = "relation.underlying_mismatch"
	RelationBothTypesNamed            RelationCode = "relation.both_types_named"
	RelationNotAssignable             RelationCode = "relation.not_assignable"
	RelationInterfaceTypeSet          RelationCode = "relation.interface_type_set"
	RelationMissingMethod             RelationCode = "relation.method_missing"
	RelationMethodSignatureMismatch   RelationCode = "relation.method_signature"
	RelationSignatureArityMismatch    RelationCode = "relation.signature_arity"
	RelationSignatureVariadicMismatch RelationCode = "relation.signature_variadic"
	RelationNotNilable                RelationCode = "relation.not_nilable"
	RelationNotComparable             RelationCode = "relation.not_comparable"
	RelationNotStrictlyComparable     RelationCode = "relation.not_strictly_comparable"
	RelationNotOrdered                RelationCode = "relation.not_ordered"
)

type RelationResult struct {
	OK   bool
	Code RelationCode
}

func relationOK() RelationResult {
	return RelationResult{OK: true, Code: RelationOK}
}

func relationFail(code RelationCode) RelationResult {
	return RelationResult{Code: code}
}

type Relations struct {
	Table      *TypeTable
	ignoreTags bool
}

// UnderlyingIdenticalIgnoringTags compares underlying types for explicit Go
// conversions. Named components retain their identity.
func (r Relations) UnderlyingIdenticalIgnoringTags(left, right TypeRef) RelationResult {
	conversion := Relations{Table: r.Table, ignoreTags: true}
	return conversion.UnderlyingIdentical(left, right)
}

func NewRelations(table *TypeTable) Relations {
	return Relations{Table: table}
}

func (r Relations) View(ref TypeRef) TypeView {
	return View(r.Table, ref)
}

func (r Relations) Identical(left, right TypeRef) RelationResult {
	if !left.Valid() || !right.Valid() {
		return relationFail(RelationInvalid)
	}
	if r.identical(left, right, map[typeRefPair]bool{}) {
		return relationOK()
	}
	return relationFail(RelationNotIdentical)
}

func (r Relations) UnderlyingIdentical(left, right TypeRef) RelationResult {
	if !left.Valid() || !right.Valid() {
		return relationFail(RelationInvalid)
	}
	left, right = r.underlying(left), r.underlying(right)
	if left == Builtin(PrimitiveError) || right == Builtin(PrimitiveError) {
		lhs, lok := r.Table.IsInterface(left)
		rhs, rok := r.Table.IsInterface(right)
		if lok && rok && r.identicalInterface(lhs, rhs, make(map[typeRefPair]bool)) {
			return relationOK()
		}
	} else if r.identical(left, right, map[typeRefPair]bool{}) {
		return relationOK()
	}
	return relationFail(RelationUnderlyingMismatch)
}

// ResolveAlias returns the identity denoted by an alias declaration while
// preserving defined types.
func (r Relations) ResolveAlias(ref TypeRef) TypeRef {
	return r.aliasTarget(ref)
}

func (r Relations) Assignable(source, target TypeRef) RelationResult {
	if !source.Valid() || !target.Valid() {
		return relationFail(RelationInvalid)
	}
	if target.Kind == Any || r.Identical(source, target).OK {
		return relationOK()
	}
	if targetNode, ok := r.interfaceNode(target); ok && !targetNode.TypeSet {
		return r.Implements(source, target)
	}
	if _, ok := r.interfaceNode(source); ok {
		return relationFail(RelationNotAssignable)
	}
	if r.UnderlyingIdentical(source, target).OK {
		if !r.isNamed(source) || !r.isNamed(target) {
			return relationOK()
		}
		return relationFail(RelationBothTypesNamed)
	}
	sourceSig, sourceFunction := r.functionSignature(source)
	targetSig, targetFunction := r.functionSignature(target)
	if sourceFunction || targetFunction {
		if sourceFunction && targetFunction && r.SignatureIdentical(sourceSig, targetSig).OK {
			return relationOK()
		}
		return relationFail(RelationNotAssignable)
	}
	sourceWaitable, sourceOK := r.waitableInfo(source)
	targetWaitable, targetOK := r.waitableInfo(target)
	if sourceOK || targetOK {
		if sourceOK && targetOK &&
			sourceWaitable.Direction == ChannelBoth &&
			r.Identical(sourceWaitable.Elem, targetWaitable.Elem).OK &&
			(!r.isNamed(source) || !r.isNamed(target)) {
			return relationOK()
		}
		return relationFail(RelationNotAssignable)
	}
	return relationFail(RelationNotAssignable)
}

// Convertible reports whether an explicit conversion is legal for concrete
// non-constant types. Value-dependent bounds are checked at execution time.
func (r Relations) Convertible(source, target TypeRef) bool {
	source, target = r.ResolveAlias(source), r.ResolveAlias(target)
	if r.Assignable(source, target).OK {
		return true
	}
	if source.Kind == TypeParameter || target.Kind == TypeParameter {
		return false
	}
	if r.UnderlyingIdenticalIgnoringTags(source, target).OK {
		return true
	}
	from, to := r.View(source), r.View(target)
	if source.Kind == Pointer && target.Kind == Pointer {
		left, lok := from.Elem()
		right, rok := to.Elem()
		return lok && rok && left.Kind != TypeParameter && right.Kind != TypeParameter &&
			r.UnderlyingIdenticalIgnoringTags(left, right).OK
	}
	a, aNumber := from.NumericInfo()
	b, bNumber := to.NumericInfo()
	if aNumber && bNumber {
		return (a.Kind == NumericComplex) == (b.Kind == NumericComplex)
	}
	fromPrimitive, _ := from.Primitive()
	toPrimitive, _ := to.Primitive()
	if toPrimitive == PrimitiveString && (a.Kind == NumericSigned || a.Kind == NumericUnsigned) {
		return true
	}
	if fromPrimitive == PrimitiveString && to.Shape() == Slice || toPrimitive == PrimitiveString && from.Shape() == Slice {
		slice := from
		if to.Shape() == Slice {
			slice = to
		}
		elem, _ := slice.Elem()
		kind, _ := r.View(elem).Primitive()
		return kind == PrimitiveUint8 || kind == PrimitiveInt32
	}
	if from.Shape() == Slice {
		if to.Shape() == Pointer {
			elem, _ := to.Elem()
			to = r.View(elem)
		}
		left, ok := from.Elem()
		_, right, array := to.Array()
		return ok && array && r.Identical(left, right).OK
	}
	return false
}

func (r Relations) Implements(source, target TypeRef) RelationResult {
	if !source.Valid() || !target.Valid() {
		return relationFail(RelationInvalid)
	}
	if target.Kind == Any {
		return relationOK()
	}
	targetNode, ok := r.interfaceNode(target)
	if !ok {
		return relationFail(RelationNotAssignable)
	}
	if targetNode.TypeSet {
		return relationFail(RelationInterfaceTypeSet)
	}
	if constraint, ok := r.View(source).Constraint(); ok {
		// An explicit method remains available even when a constraint
		// also contains type terms.
		if _, ok := r.interfaceNode(constraint); ok {
			return r.implementsMethods(constraint, targetNode.Methods)
		}
	}
	if node, ok := r.interfaceNode(source); ok && node.TypeSet {
		return relationFail(RelationInterfaceTypeSet)
	}
	return r.implementsMethods(source, targetNode.Methods)
}

func (r Relations) implementsMethods(source TypeRef, methods []Method) RelationResult {
	if len(methods) == 0 {
		return relationOK()
	}
	available := r.methodSet(source, false)
	for _, method := range methods {
		candidate, exists := available[methodKey(method)]
		if !exists {
			return relationFail(RelationMissingMethod)
		}
		if !r.SignatureIdentical(candidate.Signature, method.Signature).OK {
			return relationFail(RelationMethodSignatureMismatch)
		}
	}
	return relationOK()
}

func (r Relations) SignatureIdentical(left, right FunctionSignature) RelationResult {
	if left.Variadic != right.Variadic {
		return relationFail(RelationSignatureVariadicMismatch)
	}
	if len(left.Params) != len(right.Params) || len(left.Results) != len(right.Results) {
		return relationFail(RelationSignatureArityMismatch)
	}
	for i := range left.Params {
		if !r.Identical(left.Params[i].Type, right.Params[i].Type).OK {
			return relationFail(RelationNotIdentical)
		}
	}
	for i := range left.Results {
		if !r.Identical(left.Results[i], right.Results[i]).OK {
			return relationFail(RelationNotIdentical)
		}
	}
	return relationOK()
}

func (r Relations) NilAssignable(target TypeRef) RelationResult {
	if r.View(target).Nilable() {
		return relationOK()
	}
	return relationFail(RelationNotNilable)
}

func (r Relations) Comparable(ref TypeRef) RelationResult {
	if r.View(ref).Comparable() {
		return relationOK()
	}
	return relationFail(RelationNotComparable)
}

func (r Relations) StrictlyComparable(ref TypeRef) RelationResult {
	if r.View(ref).StrictlyComparable() {
		return relationOK()
	}
	return relationFail(RelationNotStrictlyComparable)
}

func (r Relations) MapKeyAllowed(ref TypeRef) RelationResult {
	return r.Comparable(ref)
}

func (r Relations) Ordered(ref TypeRef) RelationResult {
	if r.View(ref).Ordered() {
		return relationOK()
	}
	return relationFail(RelationNotOrdered)
}

func (r Relations) identical(left, right TypeRef, seen map[typeRefPair]bool) bool {
	left = r.aliasTarget(left)
	right = r.aliasTarget(right)
	if left.Equal(right) {
		return true
	}
	if left.Kind != right.Kind {
		return false
	}
	pair := typeRefPair{Left: left, Right: right}
	if seen[pair] {
		return true
	}
	seen[pair] = true
	defer delete(seen, pair)
	if left.Kind == Named {
		return r.typeKey(left) == r.typeKey(right)
	}
	leftNode, leftOK := r.nodeForRef(left)
	rightNode, rightOK := r.nodeForRef(right)
	if leftOK || rightOK {
		return leftOK && rightOK && r.identicalNode(leftNode, rightNode, seen)
	}
	return left.Equal(right)
}

func (r Relations) identicalNode(left, right TypeNode, seen map[typeRefPair]bool) bool {
	if left.Kind != right.Kind {
		return false
	}
	switch left.Kind {
	case Slice, Pointer:
		return r.identical(left.Elem, right.Elem, seen)
	case Array:
		return left.Length >= 0 && right.Length >= 0 && left.Length == right.Length &&
			r.identical(left.Elem, right.Elem, seen)
	case Map:
		return r.identical(left.Key, right.Key, seen) && r.identical(left.Elem, right.Elem, seen)
	case Waitable:
		return left.Direction == right.Direction && r.identical(left.Elem, right.Elem, seen)
	case Function:
		if left.Signature == nil || right.Signature == nil {
			return left.Signature == nil && right.Signature == nil
		}
		return r.SignatureIdentical(*left.Signature, *right.Signature).OK
	case Tuple, Instance:
		leftItems, rightItems := left.Tuple, right.Tuple
		if left.Kind == Instance {
			if !r.identical(left.Base, right.Base, seen) {
				return false
			}
			leftItems, rightItems = left.TypeArgs, right.TypeArgs
		}
		if len(leftItems) != len(rightItems) {
			return false
		}
		for i := range leftItems {
			if !r.identical(leftItems[i], rightItems[i], seen) {
				return false
			}
		}
		return true
	case Struct:
		return r.identicalFields(left.Fields, right.Fields, seen)
	case Interface:
		return r.identicalInterface(left, right, seen)
	default:
		return false
	}
}

func (r Relations) identicalFields(left, right []Field, seen map[typeRefPair]bool) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i].Name != right[i].Name || left[i].PackagePath != right[i].PackagePath || !r.ignoreTags && left[i].Tag != right[i].Tag || left[i].Embedded != right[i].Embedded {
			return false
		}
		if !r.identical(left[i].Type, right[i].Type, seen) {
			return false
		}
	}
	return true
}

func (r Relations) identicalInterface(left, right TypeNode, seen map[typeRefPair]bool) bool {
	if left.TypeSet != right.TypeSet || len(left.Methods) != len(right.Methods) {
		return false
	}
	for i := range left.Methods {
		if methodKey(left.Methods[i]) != methodKey(right.Methods[i]) {
			return false
		}
		if !r.SignatureIdentical(left.Methods[i].Signature, right.Methods[i].Signature).OK {
			return false
		}
	}
	if !left.TypeSet {
		return true
	}
	if len(left.Terms) != len(right.Terms) {
		return false
	}
	for i := range left.Terms {
		if left.Terms[i].Approx != right.Terms[i].Approx || left.Terms[i].Union != right.Terms[i].Union {
			return false
		}
		if !r.identical(left.Terms[i].Type, right.Terms[i].Type, seen) {
			return false
		}
	}
	return true
}

func (r Relations) aliasTarget(ref TypeRef) TypeRef {
	start := ref
	seen := map[TypeID]struct{}{}
	for {
		node, ok := r.nodeForRef(ref)
		if !ok || !node.Alias || !node.AliasTarget.Valid() {
			return ref
		}
		if _, duplicate := seen[node.ID]; duplicate {
			return start
		}
		seen[node.ID] = struct{}{}
		ref = node.AliasTarget
	}
}

func (r Relations) underlying(ref TypeRef) TypeRef {
	if r.Table == nil {
		return ref
	}
	return r.Table.Underlying(ref)
}

func (r Relations) isNamed(ref TypeRef) bool {
	switch r.aliasTarget(ref).Kind {
	case Named, Primitive, TypeParameter, Instance:
		return true
	default:
		return false
	}
}

func (r Relations) interfaceNode(ref TypeRef) (TypeNode, bool) {
	return r.Table.IsInterface(ref)
}

func (r Relations) functionSignature(ref TypeRef) (FunctionSignature, bool) {
	if r.Table == nil {
		return FunctionSignature{}, false
	}
	return r.Table.IsFunction(ref)
}

func (r Relations) waitableInfo(ref TypeRef) (waitableInfo, bool) {
	ref = r.underlying(ref)
	if ref.Kind != Waitable || ref.Node == "" {
		return waitableInfo{}, false
	}
	node, ok := r.nodeForRef(ref)
	if !ok {
		return waitableInfo{}, false
	}
	return waitableInfo{Direction: node.Direction, Elem: node.Elem}, true
}

// APIMethodSet includes pointer receivers on concrete types and the
// declared methods of interfaces, matching Go's public API projection.
func (r Relations) APIMethodSet(source TypeRef) map[string]Method {
	if r.aliasTarget(source).Kind == Pointer {
		return nil // The projected receiver would be a pointer to a pointer.
	}
	return r.methodSet(source, true)
}

func (r Relations) methodSet(source TypeRef, includePointer bool) map[string]Method {
	available := map[string]Method{}
	base, pointer := r.methodSetBase(source)
	if shape, ok := r.interfaceNode(base); ok {
		if !pointer {
			for _, method := range shape.Methods {
				available[methodKey(method)] = method
			}
		}
		return available
	}
	type frontierItem struct {
		typ      TypeRef
		pointer  bool
		multiple bool
	}
	frontier := []frontierItem{{typ: base, pointer: pointer || includePointer}}
	type lookupKey struct {
		typ     TypeRef
		pointer bool
	}
	resolved := make(map[string]bool)
	visited := make(map[lookupKey]bool)
	for len(frontier) != 0 {
		candidates := map[string]Method{}
		counts := map[string]int{}
		next := []frontierItem{}
		nextIndex := make(map[lookupKey]int)
		for _, item := range frontier {
			key := lookupKey{typ: item.typ, pointer: item.pointer}
			if visited[key] {
				continue
			}
			visited[key] = true
			node, _ := r.nodeForRef(item.typ)
			methods := node.Methods
			if shape, ok := r.interfaceNode(item.typ); ok {
				methods = shape.Methods
			}
			for _, method := range methods {
				name := methodKey(method)
				if resolved[name] {
					continue
				}
				if method.Receiver.Valid() {
					receiver, indirect := r.methodSetBase(method.Receiver)
					if !r.Identical(receiver, item.typ).OK {
						continue
					}
					// A pointer method still hides deeper declarations when
					// the value method set cannot select it.
					if indirect && !item.pointer {
						counts[name] += 2
						continue
					}
				}
				candidates[name] = method
				counts[name]++
				if item.multiple {
					counts[name]++
				}
			}
			fields, _ := r.View(item.typ).StructFields()
			for _, field := range fields {
				name := field.Name
				if field.PackagePath != "" && !token.IsExportedName(name) {
					name = field.PackagePath + ":" + name
				}
				if !resolved[name] {
					counts[name] += 2
				}
				if !field.Embedded {
					continue
				}
				fieldBase, fieldPointer := r.methodSetBase(field.Type)
				fieldPointer = fieldPointer || item.pointer
				key := lookupKey{typ: fieldBase, pointer: fieldPointer}
				if visited[key] {
					continue
				}
				if index, exists := nextIndex[key]; exists {
					next[index].multiple = true
				} else {
					nextIndex[key] = len(next)
					next = append(next, frontierItem{typ: fieldBase, pointer: fieldPointer, multiple: item.multiple})
				}
			}
		}
		for name, count := range counts {
			resolved[name] = true
			if count == 1 {
				available[name] = candidates[name]
			}
		}
		frontier = next
	}
	return available
}

func (r Relations) methodSetBase(ref TypeRef) (TypeRef, bool) {
	ref = r.aliasTarget(ref)
	pointer := ref.Kind == Pointer
	if pointer {
		if elem, ok := r.View(ref).Elem(); ok {
			ref = r.aliasTarget(elem)
		}
	}
	return ref, pointer
}

func (r Relations) nodeForRef(ref TypeRef) (TypeNode, bool) {
	if r.Table == nil {
		return TypeNode{}, false
	}
	return r.Table.nodeForRef(ref)
}

func (r Relations) typeKey(ref TypeRef) TypeKey {
	if node, ok := r.nodeForRef(ref); ok && !emptyTypeKey(node.Identity) {
		return node.Identity
	}
	return ref.Named
}

type typeRefPair struct {
	Left  TypeRef
	Right TypeRef
}
