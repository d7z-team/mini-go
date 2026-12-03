package runtime

import (
	"encoding/json"
	"hash/maphash"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/compiler/types"
)

type runtimeNumericEntry struct {
	info types.NumericInfo
	ok   bool
}

var runtimeNumericByPrimitive = func() [types.PrimitiveFunction + 1]runtimeNumericEntry {
	var entries [types.PrimitiveFunction + 1]runtimeNumericEntry
	for primitive := types.PrimitiveInvalid; primitive <= types.PrimitiveFunction; primitive++ {
		entries[primitive].info, entries[primitive].ok = types.NumericTypeInfo(nil, types.TypeRef{
			Kind:      types.Primitive,
			Primitive: primitive,
		})
	}
	return entries
}()

var predeclaredRuntimeTypes = func() map[string]vmType {
	values := map[string]vmType{
		"Void": {descriptor: &runtimeTypeDescriptor{Ref: types.VoidType(), text: "Void"}},
		"Any":  {descriptor: &runtimeTypeDescriptor{Ref: types.AnyType(), text: "Any"}},
	}
	for primitive := types.PrimitiveBool; primitive <= types.PrimitiveFunction; primitive++ {
		name := types.PrimitiveName(primitive)
		values[name] = vmType{descriptor: &runtimeTypeDescriptor{Ref: types.Builtin(primitive), text: name}}
	}
	return values
}()

var boolRuntimeType = predeclaredRuntimeTypes["Bool"]

const (
	parsedRuntimeTypeCacheSlots = 256
	maxCachedRuntimeTypeLength  = 1024
)

type parsedRuntimeTypeEntry struct {
	text string
	typ  vmType
}

var parsedRuntimeTypeCache = struct {
	sync.RWMutex
	seed    maphash.Seed
	entries [parsedRuntimeTypeCacheSlots]parsedRuntimeTypeEntry
}{seed: maphash.MakeSeed()}

func runtimeTypeCacheIndex(text string) int {
	return int(maphash.String(parsedRuntimeTypeCache.seed, text) % parsedRuntimeTypeCacheSlots)
}

func runtimeTypeFromText(text string) vmType {
	text = strings.TrimSpace(text)
	if text == "" {
		return vmType{}
	}
	if runtimeType, ok := predeclaredRuntimeTypes[text]; ok {
		return runtimeType
	}
	cacheIndex := -1
	if len(text) <= maxCachedRuntimeTypeLength {
		cacheIndex = runtimeTypeCacheIndex(text)
		parsedRuntimeTypeCache.RLock()
		entry := parsedRuntimeTypeCache.entries[cacheIndex]
		parsedRuntimeTypeCache.RUnlock()
		if entry.text == text {
			return entry.typ
		}
	}
	table := &types.TypeTable{}
	parser := types.NewParser("runtime", table)
	ref, err := parser.Parse(text)
	var runtimeType vmType
	display := text
	if err != nil {
		runtimeType = namedRuntimeTypeRef("runtime.invalid", text)
	} else {
		runtimeType = runtimeTypeWithTable(ref, table)
		display = types.FormatWithTable(table, ref)
	}
	runtimeType = runtimeType.withDisplay(display, true)
	if cacheIndex < 0 {
		return runtimeType
	}
	parsedRuntimeTypeCache.Lock()
	entry := parsedRuntimeTypeCache.entries[cacheIndex]
	if entry.text == text {
		runtimeType = entry.typ
	} else {
		parsedRuntimeTypeCache.entries[cacheIndex] = parsedRuntimeTypeEntry{text: text, typ: runtimeType}
	}
	parsedRuntimeTypeCache.Unlock()
	return runtimeType
}

func coerceRuntimeType(value any) vmType {
	switch value := value.(type) {
	case vmType:
		return value
	case types.TypeRef:
		return runtimeTypeWithTable(value, nil)
	case string:
		if runtimeType, ok := predeclaredRuntimeTypes[value]; ok {
			return runtimeType
		}
		return runtimeTypeFromText(value)
	default:
		return vmType{}
	}
}

// vmType is the executable view of an artifact TypeRef. The table is
// retained with the reference so structural nodes remain resolvable after a
// value crosses a function or module boundary.
type vmType struct {
	descriptor *runtimeTypeDescriptor
}

type runtimeTypeDescriptor struct {
	Ref           types.TypeRef
	Table         *types.TypeTable
	text          string
	underlyingRef *types.TypeRef
	standalone    bool
	directory     *runtimeTypeDirectory
}

// A directory owns the executable types of one immutable package table. Child
// queries share descriptors instead of allocating a new view on every access.
type runtimeTypeDirectory struct {
	types map[types.TypeRef]vmType
}

func newRuntimeTypeDirectory(table *types.TypeTable) *runtimeTypeDirectory {
	directory := &runtimeTypeDirectory{types: make(map[types.TypeRef]vmType, len(table.Nodes))}
	for _, node := range table.Nodes {
		ref := types.Ref(node)
		typ := runtimeTypeWithTable(ref, table)
		typ.descriptor.directory = directory
		directory.types[ref] = typ
	}
	return directory
}

func runtimeTypeWithTable(ref types.TypeRef, table *types.TypeTable) vmType {
	if ref.Kind == types.Primitive {
		if known, ok := predeclaredRuntimeTypes[types.PrimitiveName(ref.Primitive)]; ok {
			return known
		}
	}
	runtimeType := vmType{descriptor: &runtimeTypeDescriptor{Ref: ref, Table: table}}
	if table != nil && ref.Kind == types.Named {
		underlying := table.Underlying(ref)
		if underlying.Valid() && underlying != ref {
			runtimeType.descriptor.underlyingRef = &underlying
		}
	}
	return runtimeType
}

func (t vmType) ref() types.TypeRef {
	if t.descriptor == nil {
		return types.TypeRef{}
	}
	return t.descriptor.Ref
}

func (t vmType) table() *types.TypeTable {
	if t.descriptor == nil {
		return nil
	}
	return t.descriptor.Table
}

func (t vmType) display() string {
	if t.descriptor == nil {
		return ""
	}
	return t.descriptor.text
}

func (t vmType) underlying() *types.TypeRef {
	if t.descriptor == nil {
		return nil
	}
	return t.descriptor.underlyingRef
}

func (t vmType) isStandalone() bool {
	return t.descriptor != nil && t.descriptor.standalone
}

func (t vmType) withDisplay(text string, standalone bool) vmType {
	if t.display() == text && t.isStandalone() == standalone {
		return t
	}
	var data runtimeTypeDescriptor
	if t.descriptor != nil {
		data = *t.descriptor
	}
	data.text, data.standalone = text, standalone
	return vmType{descriptor: &data}
}

func (t vmType) withTable(table *types.TypeTable) vmType {
	if t.table() == table {
		return t
	}
	result := runtimeTypeWithTable(t.ref(), table)
	return result.withDisplay(t.display(), t.isStandalone())
}

// MarshalJSON is the execution-result presentation boundary. Artifact type
// metadata remains structured; CLI result JSON uses the stable readable type
// spelling.
func (t vmType) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.String())
}

func (t vmType) Valid() bool {
	return t.ref().Valid()
}

func (t vmType) String() string {
	if t.display() != "" {
		return t.display()
	}
	if !t.ref().Valid() {
		return ""
	}
	return types.FormatWithTable(t.table(), t.ref())
}

func (t vmType) Equal(other vmType) bool {
	if t.isStandalone() && other.isStandalone() {
		return t.String() == other.String()
	}
	if t.ref() == other.ref() {
		if t.ref().Node == "" || t.table() == other.table() {
			return true
		}
		return false
	}
	if t.ref().Kind != types.Named || other.ref().Kind != types.Named {
		return false
	}
	return canonicalRuntimeTypeRef(t.ref()) == canonicalRuntimeTypeRef(other.ref())
}

// sameConcreteTypeIdentity compares identities independent of structural node
// indexes. Callers handle interface conformance and function signatures.
func sameConcreteTypeIdentity(left, right vmType) bool {
	source, target := left.ref(), right.ref()
	return source.Kind == types.Primitive && source == target || source.Kind == types.Named && target.Kind == types.Named &&
		source.Named.ModulePath != "" && source.Named == target.Named
}

func (t vmType) derived(ref types.TypeRef) vmType {
	if t.descriptor != nil && t.descriptor.directory != nil {
		if derived, ok := t.descriptor.directory.types[ref]; ok {
			return derived
		}
	}
	derived := runtimeTypeWithTable(ref, t.table())
	if ref.Kind == types.Primitive {
		return derived
	}
	if t.isStandalone() {
		derived = derived.withDisplay(types.FormatWithTable(t.table(), ref), true)
	}
	return derived
}

func (t vmType) Is(kind types.Kind) bool {
	if t.ref().Kind == kind {
		return true
	}
	return t.underlyingTypeRef().Kind == kind
}

func (t vmType) Primitive(kind types.PrimitiveKind) bool {
	ref := t.underlyingTypeRef()
	return ref.Kind == types.Primitive && ref.Primitive == kind
}

func (t vmType) NumericInfo() (types.NumericInfo, bool) {
	ref := t.underlyingTypeRef()
	if ref.Kind == types.Primitive && ref.Primitive <= types.PrimitiveFunction {
		entry := runtimeNumericByPrimitive[ref.Primitive]
		return entry.info, entry.ok
	}
	return types.NumericInfo{}, false
}

type runtimeWaitableInfo struct {
	Direction types.ChannelDir
	Elem      vmType
}

type runtimeFunctionInfo struct {
	Signature types.FunctionSignature
}

type runtimeInterfaceInfo struct {
	Methods []types.Method
	Terms   []types.TypeTerm
	TypeSet bool
}

func (t vmType) WaitableInfo() (runtimeWaitableInfo, bool) {
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Waitable {
		return runtimeWaitableInfo{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Waitable || !node.Elem.Valid() {
		return runtimeWaitableInfo{}, false
	}
	return runtimeWaitableInfo{
		Direction: node.Direction,
		Elem:      underlying.derived(node.Elem),
	}, true
}

func (t vmType) FunctionInfo() (runtimeFunctionInfo, bool) {
	if t.ref().Kind == types.Primitive && t.ref().Primitive == types.PrimitiveFunction {
		return runtimeFunctionInfo{}, true
	}
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Function {
		return runtimeFunctionInfo{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Function || node.Signature == nil {
		return runtimeFunctionInfo{}, false
	}
	return runtimeFunctionInfo{Signature: *node.Signature}, true
}

func (t vmType) InterfaceInfo() (runtimeInterfaceInfo, bool) {
	if t.ref().Kind == types.Named && t.Underlying().ref().Kind == types.Any {
		return runtimeInterfaceInfo{}, true
	}
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Interface {
		return runtimeInterfaceInfo{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Interface {
		return runtimeInterfaceInfo{}, false
	}
	return runtimeInterfaceInfo{
		Methods: node.Methods,
		Terms:   node.Terms,
		TypeSet: node.TypeSet,
	}, true
}

func (t vmType) ShapeKind() types.Kind {
	ref := t.underlyingTypeRef()
	if ref.Kind == types.Any && t.ref().Kind == types.Named || ref.Kind == types.Primitive && ref.Primitive == types.PrimitiveError {
		return types.Interface
	}
	return ref.Kind
}

func (t vmType) PointerElem() (vmType, bool) {
	return runtimeTypeElem(t, types.Pointer)
}

func (t vmType) SliceElem() (vmType, bool) {
	return runtimeTypeElem(t, types.Slice)
}

func (t vmType) ArrayInfo() (uint64, vmType, bool) {
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Array {
		return 0, vmType{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Array || !node.Elem.Valid() {
		return 0, vmType{}, false
	}
	if node.Length < 0 {
		return 0, vmType{}, false
	}
	return uint64(node.Length), underlying.derived(node.Elem), true
}

func (t vmType) MapInfo() (vmType, vmType, bool) {
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Map {
		return vmType{}, vmType{}, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Map || !node.Key.Valid() || !node.Elem.Valid() {
		return vmType{}, vmType{}, false
	}
	return underlying.derived(node.Key), underlying.derived(node.Elem), true
}

func (t vmType) StructFields() ([]types.Field, bool) {
	underlying := t.Underlying()
	if underlying.ref().Kind != types.Struct {
		return nil, false
	}
	node, ok := underlying.Node()
	if !ok || node.Kind != types.Struct {
		return nil, false
	}
	return node.Fields, true
}

// runtimeTypeMayOwnStorage is the prepared storage classification used by
// frame root enumeration. Numeric and boolean lanes are self-contained;
// every other value may carry a backing, a pointer, or a nested reference.
// This deliberately errs toward retaining a root when a type is unfamiliar.
func runtimeTypeMayOwnStorage(t vmType) bool {
	if t.ref().Kind == types.Void {
		return false
	}
	if t.Primitive(types.PrimitiveBool) {
		return false
	}
	_, numeric := t.NumericInfo()
	return !numeric
}

func runtimeTypeReferenceMask(refs []types.TypeRef, table *types.TypeTable) []bool {
	out := make([]bool, len(refs))
	for index, ref := range refs {
		out[index] = runtimeTypeMayOwnStorage(runtimeTypeWithTable(ref, table))
	}
	return out
}

func runtimeStructFieldTypes(runtimeType vmType) ([]structFieldType, bool) {
	fields, ok := runtimeType.StructFields()
	if !ok {
		return nil, false
	}
	out := make([]structFieldType, 0, len(fields))
	for _, field := range fields {
		name := strings.TrimSpace(field.Name)
		fieldType := strings.TrimSpace(types.FormatWithTable(runtimeType.table(), field.Type))
		if name == "" || name == "_" || fieldType == "" {
			continue
		}
		out = append(out, structFieldType{Name: name, Type: fieldType})
	}
	return out, true
}
