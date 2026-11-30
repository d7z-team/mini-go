package bytecode

import (
	"encoding/hex"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

// IntrinsicID names a compiler primitive or a fixed host import in the shared
// contract. VM primitives lower to the opcode in their descriptor.
type IntrinsicID string

// IntrinsicSchema identifies the descriptor and execution semantics used by
// source primitives, fixed dynamic instructions and typed host imports.
const IntrinsicSchema = "minigo.intrinsic.v10"

// IntrinsicEffect describes how an intrinsic interacts with VM state.
type IntrinsicEffect uint8

const (
	IntrinsicPure IntrinsicEffect = iota
	IntrinsicMutatesVM
	IntrinsicMayCallGuest
	IntrinsicMayBlock
	IntrinsicReadsRuntime
)

// IntrinsicDescriptor is the shared compiler/runtime contract for one
// intrinsic. SourceFunction is matched only in SourceModule.
type IntrinsicDescriptor struct {
	Inputs         []string
	Outputs        []string
	Operation      string
	ID             IntrinsicID
	SourceModule   string
	SourceFunction string
	Signature      string
	DynamicResult  types.TypeKey
	ArgCount       int
	ResultCount    int
	Effect         IntrinsicEffect
}

var reflectRuntimeType = types.TypeKey{ModulePath: "reflect", DeclID: "runtimeType"}

var intrinsicDescriptors = []IntrinsicDescriptor{
	{ID: "bytes.find", Operation: "find_byte", SourceModule: "strings", SourceFunction: "findByte", Signature: "function(String, Int, Int, Uint8) Int", ArgCount: 4, ResultCount: 1},
	{ID: "sha256.compress", Operation: "sha256_compress", SourceModule: "crypto/sha256", SourceFunction: "compressBlock", Signature: "function(Array<8, Uint32>, Slice<Uint8>) Array<8, Uint32>", ArgCount: 2, ResultCount: 1},
	{ID: "host.call_bytes_v1", SourceModule: "ffi", SourceFunction: "runtimeCall", Signature: "function(String, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMayBlock},
	{ID: "reflect.inspect_describe", Operation: "inspect_value_type", SourceModule: "reflect/inspect", SourceFunction: "runtimeDescribe", Signature: "function(Any, Bool) tuple(Uint, Bool, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.inspect_element_implements", Operation: "element_implements", SourceModule: "reflect/inspect", SourceFunction: "runtimeElementImplements", Signature: "function(Any, Any) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.inspect_assign", Operation: "store_assignable", SourceModule: "reflect/inspect", SourceFunction: "runtimeAssign", Signature: "function(Any, Any) Bool", ArgCount: 2, ResultCount: 1, Effect: IntrinsicMutatesVM},
	{ID: "host.entropy_read_v1", SourceModule: "crypto/rand", SourceFunction: "runtimeRead", Signature: "function(Slice<Uint8>) tuple(Int, String, Bool)", ArgCount: 1, ResultCount: 3, Effect: IntrinsicMayBlock},
	{ID: "reflect.type_of", Operation: "dynamic_type", SourceModule: "reflect", SourceFunction: "runtimeTypeOf", Signature: "function(Any) reflect.Type", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 1},
	{ID: "reflect.type_child", Operation: "load_type_child", SourceModule: "reflect", SourceFunction: "runtimeTypeChild", Signature: "function(reflect.Type, Int, Int) reflect.Type", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 1},
	{ID: "reflect.same_reference", Operation: "reference_equal", SourceModule: "reflect", SourceFunction: "runtimeSameReference", Signature: "function(reflect.Value, reflect.Value) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.type_method", Operation: "load_method_record", SourceModule: "reflect", SourceFunction: "runtimeTypeMethod", Signature: "function(reflect.Type, Int) tuple(reflect.Method, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.array_of", Operation: "type_array_of", SourceModule: "reflect", SourceFunction: "runtimeArrayOf", Signature: "function(Int, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.chan_of", Operation: "type_chan_of", SourceModule: "reflect", SourceFunction: "runtimeChanOf", Signature: "function(reflect.ChanDir, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.func_of", Operation: "type_func_of", SourceModule: "reflect", SourceFunction: "runtimeFuncOf", Signature: "function(Slice<reflect.Type>, Slice<reflect.Type>, Bool) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.struct_of", Operation: "type_struct_of", SourceModule: "reflect", SourceFunction: "runtimeStructOf", Signature: "function(Slice<reflect.StructField>) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.assignable_to", Operation: "type_assignable_to", SourceModule: "reflect", SourceFunction: "runtimeAssignableTo", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.convertible_to", Operation: "type_convertible_to", SourceModule: "reflect", SourceFunction: "runtimeConvertibleTo", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.implements", Operation: "type_implements", SourceModule: "reflect", SourceFunction: "runtimeImplements", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.pointer_to", Operation: "type_pointer_to", SourceModule: "reflect", SourceFunction: "runtimePointerTo", Signature: "function(reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.slice_of", Operation: "type_slice_of", SourceModule: "reflect", SourceFunction: "runtimeSliceOf", Signature: "function(reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.map_of", Operation: "type_map_of", SourceModule: "reflect", SourceFunction: "runtimeMapOf", Signature: "function(reflect.Type, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_of", Operation: "dynamic_value", SourceModule: "reflect", SourceFunction: "runtimeValueOf", Signature: "function(Any) reflect.Value", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 1},
	{ID: "reflect.value_elem", Operation: "dynamic_elem", SourceModule: "reflect", SourceFunction: "runtimeValueElem", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_addr", Operation: "dynamic_addr", SourceModule: "reflect", SourceFunction: "runtimeValueAddr", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_slice", Operation: "dynamic_slice", SourceModule: "reflect", SourceFunction: "runtimeValueSlice", Signature: "function(reflect.Value, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.value_slice3", Operation: "dynamic_slice3", SourceModule: "reflect", SourceFunction: "runtimeValueSlice3", Signature: "function(reflect.Value, Int, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 4, ResultCount: 3},
	{ID: "reflect.value_current", Operation: "load_location", SourceModule: "reflect", SourceFunction: "runtimeValueCurrent", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_equal", Operation: "dynamic_equal", SourceModule: "reflect", SourceFunction: "runtimeValueEqual", Signature: "function(reflect.Value, reflect.Value) tuple(Bool, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_convert", Operation: "dynamic_convert", SourceModule: "reflect", SourceFunction: "runtimeValueConvert", Signature: "function(reflect.Value, reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_append", Operation: "dynamic_append", SourceModule: "reflect", SourceFunction: "runtimeValueAppend", Signature: "function(reflect.Value, Slice<reflect.Value>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_append_slice", Operation: "dynamic_append_slice", SourceModule: "reflect", SourceFunction: "runtimeValueAppendSlice", Signature: "function(reflect.Value, reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_copy", Operation: "dynamic_copy", SourceModule: "reflect", SourceFunction: "runtimeValueCopy", Signature: "function(reflect.Value, reflect.Value) tuple(Int, String, Bool)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_len", Operation: "dynamic_set_len", SourceModule: "reflect", SourceFunction: "runtimeValueSetLen", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_cap", Operation: "dynamic_set_cap", SourceModule: "reflect", SourceFunction: "runtimeValueSetCap", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_grow", Operation: "dynamic_grow", SourceModule: "reflect", SourceFunction: "runtimeValueGrow", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_field_by_index", Operation: "dynamic_field_by_index", SourceModule: "reflect", SourceFunction: "runtimeValueFieldByIndex", Signature: "function(reflect.Value, Slice<Int>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_index", Operation: "dynamic_index", SourceModule: "reflect", SourceFunction: "runtimeValueIndex", Signature: "function(reflect.Value, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_set", Operation: "dynamic_set", SourceModule: "reflect", SourceFunction: "runtimeValueSet", Signature: "function(reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_map_index", Operation: "dynamic_set_map_index", SourceModule: "reflect", SourceFunction: "runtimeValueSetMapIndex", Signature: "function(reflect.Value, reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 3, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_method", Operation: "bind_method", SourceModule: "reflect", SourceFunction: "runtimeValueMethod", Signature: "function(reflect.Value, reflect.Method) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_call", Operation: "call_dynamic", SourceModule: "reflect", SourceFunction: "runtimeValueCall", Signature: "function(reflect.Value, Slice<reflect.Value>, Bool) tuple(Slice<reflect.Value>, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3, Effect: IntrinsicMayCallGuest},
	{ID: "reflect.make_func", Operation: "adapt_function", SourceModule: "reflect", SourceFunction: "runtimeMakeFunc", Signature: "function(reflect.Type, function(Slice<reflect.Value>) Slice<reflect.Value>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_recv", Operation: "dynamic_recv", SourceModule: "reflect", SourceFunction: "runtimeValueRecv", Signature: "function(reflect.Value) tuple(reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 4, Effect: IntrinsicMayBlock},
	{ID: "reflect.make_chan", Operation: "type_make_chan", SourceModule: "reflect", SourceFunction: "runtimeMakeChan", Signature: "function(reflect.Type, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_send", Operation: "dynamic_send", SourceModule: "reflect", SourceFunction: "runtimeValueSend", Signature: "function(reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMayBlock},
	{ID: "reflect.value_try_recv", Operation: "dynamic_try_recv", SourceModule: "reflect", SourceFunction: "runtimeValueTryRecv", Signature: "function(reflect.Value) tuple(reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 4, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_try_send", Operation: "dynamic_try_send", SourceModule: "reflect", SourceFunction: "runtimeValueTrySend", Signature: "function(reflect.Value, reflect.Value) tuple(Bool, String, Bool)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_close", Operation: "dynamic_close", SourceModule: "reflect", SourceFunction: "runtimeValueClose", Signature: "function(reflect.Value) tuple(String, Bool)", ArgCount: 1, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.select", Operation: "select_dynamic", SourceModule: "reflect", SourceFunction: "runtimeSelect", Signature: "function(Slice<reflect.SelectCase>) tuple(Int, reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 5, Effect: IntrinsicMayBlock},
	{ID: "reflect.zero", Operation: "type_zero", SourceModule: "reflect", SourceFunction: "runtimeZero", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.new", Operation: "type_new", SourceModule: "reflect", SourceFunction: "runtimeNew", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.make_slice", Operation: "type_make_slice", SourceModule: "reflect", SourceFunction: "runtimeMakeSlice", Signature: "function(reflect.Type, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.make_map", Operation: "type_make_map", SourceModule: "reflect", SourceFunction: "runtimeMakeMap", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "host.clock_wall_v1", SourceModule: "time", SourceFunction: "runtimeNow", Signature: "function() tuple(Int64, Int64)", ResultCount: 2, Effect: IntrinsicReadsRuntime},
}

// DynamicInstruction returns the fixed register contract of a VM operation.
func DynamicInstruction(op Opcode) (IntrinsicDescriptor, bool) {
	descriptor, ok := dynamicByOperation[op.String()]
	return descriptor, ok
}

var dynamicByOperation = func() map[string]IntrinsicDescriptor {
	result := make(map[string]IntrinsicDescriptor)
	for _, d := range intrinsicsByID {
		if d.Operation != "" {
			result[d.Operation] = d
		}
	}
	return result
}()

var intrinsicsByID, intrinsicsBySource = indexIntrinsics()

func indexIntrinsics() (map[IntrinsicID]IntrinsicDescriptor, map[string]IntrinsicDescriptor) {
	byID := make(map[IntrinsicID]IntrinsicDescriptor, len(intrinsicDescriptors))
	bySource := make(map[string]IntrinsicDescriptor, len(intrinsicDescriptors))
	for _, descriptor := range intrinsicDescriptors {
		descriptor = withOperandTypes(descriptor)
		byID[descriptor.ID] = descriptor
		bySource[descriptor.SourceModule+"\x00"+descriptor.SourceFunction] = descriptor
	}
	return byID, bySource
}

// Decode the fixed declarations once. Executable images never supply types to this parser.
func withOperandTypes(d IntrinsicDescriptor) IntrinsicDescriptor {
	table := types.NewTable()
	ref, err := types.NewParser("", table).Parse(d.Signature)
	if err != nil {
		panic(err)
	}
	fn, ok := types.View(table, ref).Function()
	if !ok || len(fn.Params) != d.ArgCount || len(fn.Results) != d.ResultCount {
		panic("invalid primitive declaration: " + string(d.ID))
	}
	for _, p := range fn.Params {
		d.Inputs = append(d.Inputs, types.FormatWithTable(table, p.Type))
	}
	for _, r := range fn.Results {
		d.Outputs = append(d.Outputs, types.FormatWithTable(table, r))
	}
	return d
}

// IntrinsicDescriptors returns an independent snapshot of the instruction and import contracts.
func IntrinsicDescriptors() []IntrinsicDescriptor {
	out := make([]IntrinsicDescriptor, 0, len(intrinsicDescriptors))
	for _, declaration := range intrinsicDescriptors {
		d := intrinsicsByID[declaration.ID]
		d.Inputs = slices.Clone(d.Inputs)
		d.Outputs = slices.Clone(d.Outputs)
		out = append(out, d)
	}
	return out
}

func Intrinsic(id IntrinsicID) (IntrinsicDescriptor, bool) {
	descriptor, ok := intrinsicsByID[id]
	return descriptor, ok
}

func IntrinsicForSource(modulePath, function string) (IntrinsicDescriptor, bool) {
	descriptor, ok := intrinsicsBySource[modulePath+"\x00"+function]
	return descriptor, ok
}

const BoundImportSignature = "function(Uint64, Uint64, Uint64, Int64, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)"

var boundImportContract = withOperandTypes(IntrinsicDescriptor{Signature: BoundImportSignature, ArgCount: 5, ResultCount: 3, Effect: IntrinsicMayBlock})

func (p CallImportPayload) Contract() (IntrinsicDescriptor, bool) {
	if p.Route != "" {
		hash := func(value string) bool {
			if len(value) != 64 || strings.ToLower(value) != value {
				return false
			}
			_, err := hex.DecodeString(value)
			return err == nil
		}
		valid := p.Name != "" && hash(p.ContractHash) && (p.ReceiverHash == "" || hash(p.ReceiverHash)) && (p.Ownership == "data" || p.Ownership == "owned") && p.Signature == BoundImportSignature
		return boundImportContract, valid
	}
	if p.ContractHash != "" || p.ReceiverHash != "" || p.Ownership != "" {
		return IntrinsicDescriptor{}, false
	}
	d, ok := Intrinsic(p.Name)
	return d, ok && d.Operation == "" && d.Signature == p.Signature
}
