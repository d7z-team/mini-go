package runtime

import (
	"errors"
	"strings"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type intrinsicContext struct {
	vm     *vm
	module *moduleInstance
	task   *executionTask
	batch  *managedAllocationBatch
}

type intrinsicFunc func(intrinsicContext, []vmValue) ([]vmValue, error)

var intrinsicImplementations = map[ir.IntrinsicID]intrinsicFunc{
	"sha256.compress": compressSHA256,
	"bytes.find": func(_ intrinsicContext, args []vmValue) ([]vmValue, error) {
		text, _ := args[0].payload().(string)
		start, end := int64(args[1].scalar), int64(args[2].scalar)
		if start < 0 || end < start || end > int64(len(text)) || end-start > 4096 {
			return nil, errors.New("invalid byte search bounds")
		}
		found := strings.IndexByte(text[start:end], byte(args[3].scalar))
		if found >= 0 {
			found += int(start)
		}
		return []vmValue{newVMValue("Int", int64(found))}, nil
	},
	"reflect.inspect_describe":           reflectInspectDescribe,
	"reflect.inspect_element_implements": reflectInspectElementImplements,
	"reflect.inspect_assign":             reflectInspectAssign,
	"reflect.type_of":                    reflectTypeOf,
	"reflect.type_child":                 reflectTypeChild,
	"reflect.assignable_to":              reflectAssignableTo,
	"reflect.same_reference":             reflectSameReference,
	"reflect.type_method":                reflectTypeMethod,
	"reflect.array_of":                   reflectArrayOf,
	"reflect.chan_of":                    reflectChanOf,
	"reflect.func_of":                    reflectFuncOf,
	"reflect.struct_of":                  reflectStructOf,
	"reflect.convertible_to":             reflectConvertibleTo,
	"reflect.implements":                 reflectImplements,
	"reflect.pointer_to":                 reflectTypePointerTo,
	"reflect.slice_of":                   reflectTypeSliceOf,
	"reflect.map_of":                     reflectTypeMapOf,
	"reflect.value_of":                   reflectValueOf,
	"reflect.value_elem":                 reflectValueElem,
	"reflect.value_addr":                 reflectValueAddr,
	"reflect.value_slice":                reflectValueSlice,
	"reflect.value_slice3":               reflectValueSlice3,
	"reflect.value_current":              reflectValueCurrent,
	"reflect.value_read_bool":            reflectValueReader("Bool"),
	"reflect.value_read_int":             reflectValueReader("Int"),
	"reflect.value_read_int64":           reflectValueReader("Int64"),
	"reflect.value_read_uint64":          reflectValueReader("Uint64"),
	"reflect.value_read_float64":         reflectValueReader("Float64"),
	"reflect.value_read_complex128":      reflectValueReader("Complex128"),
	"reflect.value_read_string":          reflectValueReader("String"),
	"reflect.value_write":                reflectValueWrite,
	"reflect.value_convert":              reflectValueConvert(false),
	"reflect.value_byte_view":            reflectValueConvert(true),
	"reflect.value_clear":                reflectValueClear,
	"reflect.value_equal":                reflectValueEqual,
	"reflect.value_append":               reflectValueAppend,
	"reflect.value_append_slice":         reflectValueAppendSlice,
	"reflect.value_copy":                 reflectValueCopy,
	"reflect.value_set_len":              reflectValueSetLen,
	"reflect.value_set_cap":              reflectValueSetCap,
	"reflect.value_grow":                 reflectValueGrow,
	"reflect.value_field_by_index":       reflectValueFieldByIndex,
	"reflect.value_index":                reflectValueIndex,
	"reflect.value_set":                  reflectValueSet,
	"reflect.value_set_map_index":        reflectValueSetMapIndex,
	"reflect.value_method":               reflectValueMethod,
	"reflect.value_call":                 reflectValueCall,
	"reflect.make_func":                  reflectMakeFunc,
	"reflect.value_recv":                 reflectValueRecv,
	"reflect.make_chan":                  reflectMakeChan,
	"reflect.value_send":                 reflectValueSend,
	"reflect.value_try_recv":             reflectValueTryRecv,
	"reflect.value_try_send":             reflectValueTrySend,
	"reflect.value_close":                reflectValueClose,
	"reflect.select":                     reflectSelect,
	"reflect.zero":                       reflectZero,
	"reflect.new":                        reflectNew,
	"reflect.make_slice":                 reflectMakeSlice,
	"reflect.make_map":                   reflectMakeMap,
	"host.clock_wall_v1":                 timeNow,
}
