package semantic

import "github.com/d7z-team/mini-go/runtime/bytecode"

// Private source declarations lowered directly to a typed instruction.
var instructionsBySource = map[[2]string]bytecode.IntrinsicDescriptor{
	{"reflect", "mapLookup"}:                     {ID: "map_lookup_dynamic", Signature: "function(Any, Any) tuple(Any, Bool)", ResultCount: 2},
	{"reflect", "mapEntryIDs"}:                   {ID: "map_entry_ids", Signature: "function(Any) Slice<Uint64>", ResultCount: 1},
	{"reflect", "mapReadEntry"}:                  {ID: "map_read_entry", Signature: "function(Any, Uint64) tuple(Any, Any, Bool)", ResultCount: 3},
	{"reflect", "collectionSize"}:                {ID: "collection_size", Signature: "function(Any, Bool) Int", ResultCount: 1},
	{"sync", "runtimeMutexLock"}:                 {ID: "mutex_lock", Signature: "function(Ptr<Waitable<Bool>>)", ResultCount: 0},
	{"sync", "runtimeMutexTryLock"}:              {ID: "mutex_try_lock", Signature: "function(Ptr<Waitable<Bool>>) Bool", ResultCount: 1},
	{"sync", "runtimeMutexUnlock"}:               {ID: "mutex_unlock", Signature: "function(Ptr<Waitable<Bool>>)", ResultCount: 0},
	{"math/floatbits", "runtimeFloat64bits"}:     {ID: "reinterpret", Signature: "function(Float64) Uint64", ResultCount: 1},
	{"math/floatbits", "runtimeFloat64frombits"}: {ID: "reinterpret", Signature: "function(Uint64) Float64", ResultCount: 1},
	{"math/floatbits", "runtimeFloat32bits"}:     {ID: "reinterpret", Signature: "function(Float32) Uint32", ResultCount: 1},
	{"math/floatbits", "runtimeFloat32frombits"}: {ID: "reinterpret", Signature: "function(Uint32) Float32", ResultCount: 1},
	{"time", "runtimeTimerStart"}:                {ID: "timer_arm", Signature: "function(Waitable<Bool>, Int64, Int64)", ResultCount: 0},
	{"time", "runtimeTimerStop"}:                 {ID: "timer_disarm", Signature: "function(Waitable<Bool>) Bool", ResultCount: 1},
}

func SourcePrimitive(module, name string) (bytecode.IntrinsicDescriptor, bool) {
	if descriptor, ok := instructionsBySource[[2]string{module, name}]; ok {
		return descriptor, true
	}
	return bytecode.IntrinsicForSource(module, name)
}
