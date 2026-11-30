package runtime

import "fmt"

func reflectValueAppend(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.value_append expects 2 arguments, got %d", len(args))
	}
	target, ok, message := reflectCurrentValueArg(args[0], "Append")
	if !ok {
		return reflectValueError(message), nil
	}
	valueItems, ok, message := reflectCurrentValueSliceArg(args[1], "Append")
	if !ok {
		return reflectValueError(message), nil
	}
	module := reflectRelationModule(ctx)
	appended, err := appendValue(module, target, valueItems, false)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	out, err := reflectValueSnapshot(ctx, appended)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	return reflectValueOK(out), nil
}

func reflectValueAppendSlice(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.value_append_slice expects 2 arguments, got %d", len(args))
	}
	target, ok, message := reflectCurrentValueArg(args[0], "AppendSlice")
	if !ok {
		return reflectValueError(message), nil
	}
	source, ok, message := reflectCurrentValueArg(args[1], "AppendSlice")
	if !ok {
		return reflectValueError(message), nil
	}
	module := reflectRelationModule(ctx)
	appended, err := appendValue(module, target, []vmValue{source}, true)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	out, err := reflectValueSnapshot(ctx, appended)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	return reflectValueOK(out), nil
}

func reflectValueCopy(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.value_copy expects 2 arguments, got %d", len(args))
	}
	dst, ok, message := reflectCurrentValueArg(args[0], "Copy")
	if !ok {
		return []vmValue{newVMValue("Int", int64(0)), newVMValue("String", message), newVMValue("Bool", false)}, nil
	}
	src, ok, message := reflectCurrentValueArg(args[1], "Copy")
	if !ok {
		return []vmValue{newVMValue("Int", int64(0)), newVMValue("String", message), newVMValue("Bool", false)}, nil
	}
	count, err := copyValue(reflectRelationModule(ctx), dst, src)
	if err != nil {
		return []vmValue{newVMValue("Int", int64(0)), newVMValue("String", err.Error()), newVMValue("Bool", false)}, nil
	}
	return []vmValue{count, newVMValue("String", ""), newVMValue("Bool", true)}, nil
}
