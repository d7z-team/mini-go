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
const IntrinsicSchema = "minigo.intrinsic.v16"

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
	Reflect        ReflectOp
	Extension      string
	BoxedInputs    bool
	Compute        Opcode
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
	{ID: "bytes.find", Extension: "find_byte", Compute: OpFindByte, Signature: "function(String, Int, Int, Uint8) Int", ArgCount: 4, ResultCount: 1},
	{ID: "sha256.compress", Extension: "sha256_compress", Compute: OpSHA256Compress, Signature: "function(Array<8, Uint32>, Slice<Uint8>) Array<8, Uint32>", ArgCount: 2, ResultCount: 1},
	{ID: "host.call_bytes_v1", SourceModule: "ffi", SourceFunction: "runtimeCall", Signature: "function(String, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMayBlock},
	{ID: "reflect.inspect_describe", Reflect: 1, SourceModule: "reflect/inspect", SourceFunction: "runtimeDescribe", Signature: "function(Any, Bool) tuple(Uint, Bool, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.inspect_element_implements", Reflect: 2, SourceModule: "reflect/inspect", SourceFunction: "runtimeElementImplements", Signature: "function(Any, Any) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.inspect_assign", Reflect: 3, SourceModule: "reflect/inspect", SourceFunction: "runtimeAssign", Signature: "function(Any, Any) Bool", ArgCount: 2, ResultCount: 1, Effect: IntrinsicMutatesVM},
	{ID: "host.entropy_read_v1", SourceModule: "crypto/rand", SourceFunction: "runtimeRead", Signature: "function(Slice<Uint8>) tuple(Int, String, Bool)", ArgCount: 1, ResultCount: 3, Effect: IntrinsicMayBlock},
	{ID: "reflect.type_of", Reflect: 4, SourceModule: "reflect", SourceFunction: "runtimeTypeOf", Signature: "function(Any) reflect.Type", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 1},
	{ID: "reflect.type_child", Reflect: 5, SourceModule: "reflect", SourceFunction: "runtimeTypeChild", Signature: "function(reflect.Type, Int, Int) reflect.Type", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 1},
	{ID: "reflect.same_reference", Reflect: 6, SourceModule: "reflect", SourceFunction: "runtimeSameReference", Signature: "function(reflect.Value, reflect.Value) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.type_method", Reflect: 7, SourceModule: "reflect", SourceFunction: "runtimeTypeMethod", Signature: "function(reflect.Type, Int) tuple(reflect.Method, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.array_of", Reflect: 8, SourceModule: "reflect", SourceFunction: "runtimeArrayOf", Signature: "function(Int, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.chan_of", Reflect: 9, SourceModule: "reflect", SourceFunction: "runtimeChanOf", Signature: "function(reflect.ChanDir, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.func_of", Reflect: 10, SourceModule: "reflect", SourceFunction: "runtimeFuncOf", Signature: "function(Slice<reflect.Type>, Slice<reflect.Type>, Bool) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.struct_of", Reflect: 11, SourceModule: "reflect", SourceFunction: "runtimeStructOf", Signature: "function(Slice<reflect.StructField>) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.assignable_to", Reflect: 12, SourceModule: "reflect", SourceFunction: "runtimeAssignableTo", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.convertible_to", Reflect: 13, SourceModule: "reflect", SourceFunction: "runtimeConvertibleTo", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.implements", Reflect: 14, SourceModule: "reflect", SourceFunction: "runtimeImplements", Signature: "function(reflect.Type, reflect.Type) Bool", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.pointer_to", Reflect: 15, SourceModule: "reflect", SourceFunction: "runtimePointerTo", Signature: "function(reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.slice_of", Reflect: 16, SourceModule: "reflect", SourceFunction: "runtimeSliceOf", Signature: "function(reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.map_of", Reflect: 17, SourceModule: "reflect", SourceFunction: "runtimeMapOf", Signature: "function(reflect.Type, reflect.Type) tuple(reflect.Type, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_of", Reflect: 18, SourceModule: "reflect", SourceFunction: "runtimeValueOf", Signature: "function(Any) reflect.Value", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 1},
	{ID: "reflect.value_elem", Reflect: 19, SourceModule: "reflect", SourceFunction: "runtimeValueElem", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_addr", Reflect: 20, SourceModule: "reflect", SourceFunction: "runtimeValueAddr", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_slice", Reflect: 21, SourceModule: "reflect", SourceFunction: "runtimeValueSlice", Signature: "function(reflect.Value, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.value_slice3", Reflect: 22, SourceModule: "reflect", SourceFunction: "runtimeValueSlice3", Signature: "function(reflect.Value, Int, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 4, ResultCount: 3},
	{ID: "reflect.value_current", Reflect: 23, SourceModule: "reflect", SourceFunction: "runtimeValueCurrent", Signature: "function(reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.value_equal", Reflect: 24, SourceModule: "reflect", SourceFunction: "runtimeValueEqual", Signature: "function(reflect.Value, reflect.Value) tuple(Bool, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_convert", Reflect: 25, SourceModule: "reflect", SourceFunction: "runtimeValueConvert", Signature: "function(reflect.Value, reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_append", Reflect: 26, SourceModule: "reflect", SourceFunction: "runtimeValueAppend", Signature: "function(reflect.Value, Slice<reflect.Value>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_append_slice", Reflect: 27, SourceModule: "reflect", SourceFunction: "runtimeValueAppendSlice", Signature: "function(reflect.Value, reflect.Value) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_copy", Reflect: 28, SourceModule: "reflect", SourceFunction: "runtimeValueCopy", Signature: "function(reflect.Value, reflect.Value) tuple(Int, String, Bool)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_len", Reflect: 29, SourceModule: "reflect", SourceFunction: "runtimeValueSetLen", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_cap", Reflect: 30, SourceModule: "reflect", SourceFunction: "runtimeValueSetCap", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_grow", Reflect: 31, SourceModule: "reflect", SourceFunction: "runtimeValueGrow", Signature: "function(reflect.Value, Int) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_field_by_index", Reflect: 32, SourceModule: "reflect", SourceFunction: "runtimeValueFieldByIndex", Signature: "function(reflect.Value, Slice<Int>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_index", Reflect: 33, SourceModule: "reflect", SourceFunction: "runtimeValueIndex", Signature: "function(reflect.Value, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_set", Reflect: 34, SourceModule: "reflect", SourceFunction: "runtimeValueSet", Signature: "function(reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_set_map_index", Reflect: 35, SourceModule: "reflect", SourceFunction: "runtimeValueSetMapIndex", Signature: "function(reflect.Value, reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 3, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_method", Reflect: 36, SourceModule: "reflect", SourceFunction: "runtimeValueMethod", Signature: "function(reflect.Value, reflect.Method) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_call", Reflect: 37, SourceModule: "reflect", SourceFunction: "runtimeValueCall", Signature: "function(reflect.Value, Slice<reflect.Value>, Bool) tuple(Slice<reflect.Value>, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3, Effect: IntrinsicMayCallGuest},
	{ID: "reflect.make_func", Reflect: 38, SourceModule: "reflect", SourceFunction: "runtimeMakeFunc", Signature: "function(reflect.Type, function(Slice<reflect.Value>) Slice<reflect.Value>) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_recv", Reflect: 39, SourceModule: "reflect", SourceFunction: "runtimeValueRecv", Signature: "function(reflect.Value) tuple(reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 4, Effect: IntrinsicMayBlock},
	{ID: "reflect.make_chan", Reflect: 40, SourceModule: "reflect", SourceFunction: "runtimeMakeChan", Signature: "function(reflect.Type, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_send", Reflect: 41, SourceModule: "reflect", SourceFunction: "runtimeValueSend", Signature: "function(reflect.Value, reflect.Value) tuple(String, Bool)", ArgCount: 2, ResultCount: 2, Effect: IntrinsicMayBlock},
	{ID: "reflect.value_try_recv", Reflect: 42, SourceModule: "reflect", SourceFunction: "runtimeValueTryRecv", Signature: "function(reflect.Value) tuple(reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 4, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_try_send", Reflect: 43, SourceModule: "reflect", SourceFunction: "runtimeValueTrySend", Signature: "function(reflect.Value, reflect.Value) tuple(Bool, String, Bool)", ArgCount: 2, ResultCount: 3, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_close", Reflect: 44, SourceModule: "reflect", SourceFunction: "runtimeValueClose", Signature: "function(reflect.Value) tuple(String, Bool)", ArgCount: 1, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.select", Reflect: 45, SourceModule: "reflect", SourceFunction: "runtimeSelect", Signature: "function(Slice<reflect.SelectCase>) tuple(Int, reflect.Value, Bool, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 5, Effect: IntrinsicMayBlock},
	{ID: "reflect.zero", Reflect: 46, SourceModule: "reflect", SourceFunction: "runtimeZero", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.new", Reflect: 47, SourceModule: "reflect", SourceFunction: "runtimeNew", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.make_slice", Reflect: 48, SourceModule: "reflect", SourceFunction: "runtimeMakeSlice", Signature: "function(reflect.Type, Int, Int) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 3, ResultCount: 3},
	{ID: "reflect.make_map", Reflect: 49, SourceModule: "reflect", SourceFunction: "runtimeMakeMap", Signature: "function(reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 1, ResultCount: 3},
	{ID: "reflect.map_lookup", Reflect: 50, BoxedInputs: true, SourceModule: "reflect", SourceFunction: "mapLookup", Signature: "function(Any, Any) tuple(Any, Bool)", ArgCount: 2, ResultCount: 2},
	{ID: "reflect.map_entry_ids", Reflect: 51, BoxedInputs: true, SourceModule: "reflect", SourceFunction: "mapEntryIDs", Signature: "function(Any) Slice<Uint64>", ArgCount: 1, ResultCount: 1},
	{ID: "reflect.map_read_entry", Reflect: 52, BoxedInputs: true, SourceModule: "reflect", SourceFunction: "mapReadEntry", Signature: "function(Any, Uint64) tuple(Any, Any, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.collection_size", Reflect: 53, BoxedInputs: true, SourceModule: "reflect", SourceFunction: "collectionSize", Signature: "function(Any, Bool) Int", ArgCount: 2, ResultCount: 1},
	{ID: "reflect.value_read_bool", Reflect: 54, SourceModule: "reflect", SourceFunction: "runtimeValueReadBool", Signature: "function(reflect.Value, Uint) tuple(Bool, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_write", Reflect: 55, SourceModule: "reflect", SourceFunction: "runtimeValueWrite", Signature: "function(reflect.Value, Any, Uint) tuple(String, Bool)", ArgCount: 3, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "reflect.value_read_int", Reflect: 56, SourceModule: "reflect", SourceFunction: "runtimeValueReadInt", Signature: "function(reflect.Value, Uint) tuple(Int, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_read_int64", Reflect: 57, SourceModule: "reflect", SourceFunction: "runtimeValueReadInt64", Signature: "function(reflect.Value, Uint) tuple(Int64, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_read_uint64", Reflect: 58, SourceModule: "reflect", SourceFunction: "runtimeValueReadUint64", Signature: "function(reflect.Value, Uint) tuple(Uint64, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_read_float64", Reflect: 59, SourceModule: "reflect", SourceFunction: "runtimeValueReadFloat64", Signature: "function(reflect.Value, Uint) tuple(Float64, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_read_complex128", Reflect: 60, SourceModule: "reflect", SourceFunction: "runtimeValueReadComplex128", Signature: "function(reflect.Value, Uint) tuple(Complex128, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_read_string", Reflect: 61, SourceModule: "reflect", SourceFunction: "runtimeValueReadString", Signature: "function(reflect.Value, Uint) tuple(String, String, Bool)", ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_byte_view", Reflect: 62, SourceModule: "reflect", SourceFunction: "runtimeValueByteView", Signature: "function(reflect.Value, reflect.Type) tuple(reflect.Value, String, Bool)", DynamicResult: reflectRuntimeType, ArgCount: 2, ResultCount: 3},
	{ID: "reflect.value_clear", Reflect: 63, SourceModule: "reflect", SourceFunction: "runtimeValueClear", Signature: "function(reflect.Value) tuple(String, Bool)", ArgCount: 1, ResultCount: 2, Effect: IntrinsicMutatesVM},
	{ID: "host.clock_wall_v1", SourceModule: "time", SourceFunction: "runtimeNow", Signature: "function() tuple(Int64, Int64)", ResultCount: 2, Effect: IntrinsicReadsRuntime},
}

// Opcode selects the instruction used for a bound source declaration.
func (d IntrinsicDescriptor) Opcode() Opcode {
	if d.Reflect != 0 {
		return OpReflect
	}
	if d.Compute != OpInvalid {
		return d.Compute
	}
	return OpCallImport
}

// OperationContract resolves a VM instruction after its descriptor has been decoded.
func (inst Instruction) OperationContract() (IntrinsicDescriptor, bool) {
	d, ok := inst.operationContract()
	return d.clone(), ok
}

func (inst Instruction) operationContract() (IntrinsicDescriptor, bool) {
	if inst.Op == OpReflect {
		payload, ok := inst.Payload.(ReflectPayload)
		if !ok {
			return IntrinsicDescriptor{}, false
		}
		d, ok := intrinsics.reflect[payload.Op]
		return d, ok
	}
	d, ok := intrinsics.compute[inst.Op]
	return d, ok
}

// DisplayName preserves the reflection suboperation in disassembly, errors and profiles.
func (inst Instruction) DisplayName() string {
	if inst.Op == OpReflect {
		if d, ok := inst.operationContract(); ok {
			return d.ReflectName()
		}
	}
	return inst.Op.String()
}

// ReflectName is the canonical mnemonic of a reflection suboperation.
func (d IntrinsicDescriptor) ReflectName() string {
	return "reflect " + strings.Replace(strings.TrimPrefix(string(d.ID), "reflect."), "_", ".", 1)
}

type intrinsicIndex struct {
	byID     map[IntrinsicID]IntrinsicDescriptor
	bySource map[string]IntrinsicDescriptor
	compute  map[Opcode]IntrinsicDescriptor
	reflect  map[ReflectOp]IntrinsicDescriptor
}

var intrinsics = func() intrinsicIndex {
	index := intrinsicIndex{
		byID: make(map[IntrinsicID]IntrinsicDescriptor, len(intrinsicDescriptors)), bySource: make(map[string]IntrinsicDescriptor),
		compute: make(map[Opcode]IntrinsicDescriptor), reflect: make(map[ReflectOp]IntrinsicDescriptor),
	}
	for _, descriptor := range intrinsicDescriptors {
		descriptor = withOperandTypes(descriptor)
		index.byID[descriptor.ID] = descriptor
		if descriptor.SourceFunction != "" {
			index.bySource[descriptor.SourceModule+"\x00"+descriptor.SourceFunction] = descriptor
		}
		if descriptor.Compute != OpInvalid {
			index.compute[descriptor.Compute] = descriptor
		}
		if descriptor.Reflect != 0 {
			if _, duplicate := index.reflect[descriptor.Reflect]; duplicate {
				panic("duplicate reflection operation")
			}
			index.reflect[descriptor.Reflect] = descriptor
		}
	}
	return index
}()

func (d IntrinsicDescriptor) clone() IntrinsicDescriptor {
	d.Inputs = slices.Clone(d.Inputs)
	d.Outputs = slices.Clone(d.Outputs)
	return d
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
		out = append(out, intrinsics.byID[declaration.ID].clone())
	}
	return out
}

func Intrinsic(id IntrinsicID) (IntrinsicDescriptor, bool) {
	descriptor, ok := intrinsics.byID[id]
	return descriptor.clone(), ok
}

func IntrinsicForSource(modulePath, function string) (IntrinsicDescriptor, bool) {
	descriptor, ok := intrinsics.bySource[modulePath+"\x00"+function]
	return descriptor.clone(), ok
}

const BoundImportSignature = "function(Uint64, Uint64, Uint64, Int64, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)"

var boundImportContract = withOperandTypes(IntrinsicDescriptor{Signature: BoundImportSignature, ArgCount: 5, ResultCount: 3, Effect: IntrinsicMayBlock})

func (p CallImportPayload) Contract() (IntrinsicDescriptor, bool) {
	d, ok := p.contract()
	return d.clone(), ok
}

func (p CallImportPayload) contract() (IntrinsicDescriptor, bool) {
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
	d, ok := intrinsics.byID[p.Name]
	return d, ok && d.Opcode() == OpCallImport && d.Signature == p.Signature
}
