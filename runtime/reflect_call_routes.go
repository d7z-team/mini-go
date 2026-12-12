package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

type reflectMethodTarget struct {
	Receiver vmValue
	Method   TypeMethodInfo
	Module   *moduleInstance
}

type reflectUnboundMethodTarget struct {
	Method TypeMethodInfo
	Module *moduleInstance
}

func reflectMethodValueAt(ctx intrinsicContext, owner TypeInfo, method TypeMethodInfo, index int) (vmValue, error) {
	module := reflectRelationModule(ctx)
	signatureInfo := reflectTypeInfoForTypeText(module, method.SignatureType.String())
	signatureInfo.Variadic = method.Variadic
	signatureType := reflectTypeRecord(ctx, signatureInfo)
	methodType, methodFunc := signatureType, zeroReflectValueValue()
	if owner.Kind != "interface" {
		target, err := reflectMethodModule(module, method)
		if err != nil {
			return vmValue{}, err
		}
		signature := reflectUnboundMethodSignature(method.ReceiverType.String(), method.SignatureType.String())
		function := newVMValue(signature, reflectUnboundMethodTarget{Method: method, Module: target})
		methodFunc, err = reflectValueSnapshot(ctx, function)
		if err != nil {
			return vmValue{}, err
		}
		methodType, _ = structValueField(methodFunc.payload(), "valueType")
	}
	receiverType := reflectTypeRecord(ctx, reflectTypeInfoForTypeText(module, method.ReceiverType.String()))
	return newRuntimeStructValue(module, "reflect.Method", map[string]vmValue{
		"Name":          newVMValue("String", method.Name),
		"PkgPath":       newVMValue("String", method.PkgPath),
		"Type":          methodType,
		"Func":          methodFunc,
		"Index":         newVMValue("Int", int64(index)),
		"modulePath":    newVMValue("String", method.ModulePath),
		"receiverType":  receiverType,
		"signatureType": signatureType,
		"functionID":    newVMValue("String", method.FunctionID),
		"variadic":      newVMValue("Bool", method.Variadic),
		"exported":      newVMValue("Bool", method.Exported),
	}), nil
}

func reflectUnboundMethodSignature(receiver, signature string) string {
	receiver = strings.TrimSpace(receiver)
	signature = strings.TrimSpace(signature)
	if receiver == "" || !strings.HasPrefix(signature, "function(") {
		return signature
	}
	rest := signature[len("function("):]
	if strings.HasPrefix(rest, ")") {
		return "function(" + receiver + rest
	}
	return "function(" + receiver + ", " + rest
}

func reflectValueMethod(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.value_method expects 2 arguments, got %d", len(args))
	}
	value, err := reflectValuePayload(args[0])
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	receiver, ok, err := reflectCurrentValue(value)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	if !ok {
		return reflectValueError("reflect: Method of invalid Value"), nil
	}
	ctx = reflectTypeContext(ctx, value.get("valueType"))
	method, err := reflectMethodInfoFromValue(ctx, args[1])
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	signature := method.SignatureType.String()
	if strings.TrimSpace(signature) == "" {
		return reflectValueError("reflect: Method with empty signature"), nil
	}
	targetModule, err := reflectMethodModule(reflectRelationModule(ctx), method)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	target := newVMValue(signature, reflectMethodTarget{Receiver: receiver, Method: method, Module: targetModule})
	out, err := reflectValueSnapshot(ctx, target)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	return reflectValueOK(out), nil
}

func reflectValueCall(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("reflect.value_call expects 3 arguments, got %d", len(args))
	}
	value, err := reflectValuePayload(args[0])
	if err != nil {
		return reflectValueCallError(err.Error()), nil
	}
	reflectedArgs, err := reflectValueCallArguments(args[1])
	if err != nil {
		return reflectValueCallError(err.Error()), nil
	}
	callSlice, ok := args[2].boolValue()
	if !ok || !args[2].Type.Primitive(types.PrimitiveBool) {
		return reflectValueCallError("reflect.value_call expects Bool callSlice flag"), nil
	}
	current, ok, err := reflectCurrentValue(value)
	if err != nil {
		return reflectValueCallError(err.Error()), nil
	}
	if !ok {
		return reflectValueCallError("reflect: Call of invalid Value"), nil
	}
	request, err := reflectCallValue(ctx, current, reflectedArgs, callSlice)
	if err != nil {
		return reflectValueCallError(err.Error()), nil
	}
	request.result.reflected = true
	request.result.ctx = ctx
	return nil, request
}

func reflectValueCallResults(ctx intrinsicContext, results []vmValue) ([]vmValue, error) {
	snapshots := make([]vmValue, 0, len(results))
	for _, result := range results {
		snapshot, err := reflectValueSnapshot(ctx, result)
		if err != nil {
			return reflectValueCallError(err.Error()), nil
		}
		snapshots = append(snapshots, snapshot)
	}
	return []vmValue{newSliceValue("Slice<reflect.Value>", snapshots), newVMValue("String", ""), newVMValue("Bool", true)}, nil
}

func reflectCallValue(ctx intrinsicContext, current vmValue, reflectedArgs []vmValue, callSlice bool) (*artifactCallbackRequest, error) {
	if ctx.vm == nil {
		return nil, errors.New("reflect: Call requires VM context")
	}
	var module *moduleInstance
	var ref functionRef
	var receiver *vmValue
	switch target := current.payload().(type) {
	case reflectMakeFuncTarget:
		args, err := reflectPrepareCallArguments(target.handlerModule, target.params, target.variadic, reflectedArgs, callSlice)
		if err != nil {
			return nil, err
		}
		return target.callbackRequest(ctx.vm, args)
	case reflectMethodTarget:
		module, ref.FunctionID = target.Module, target.Method.FunctionID
		receiver = &target.Receiver
	case reflectUnboundMethodTarget:
		// The caller passes the receiver as argument zero.
		module, ref.FunctionID = target.Module, target.Method.FunctionID
	default:
		var err error
		module, ref, err = ctx.vm.resolveFunctionValue(reflectRelationModule(ctx), current)
		if err != nil {
			return nil, errors.New("reflect: Call of non-function Value")
		}
	}
	if module == nil || module.executable == nil {
		return nil, errors.New("reflect: Call target has no defining module")
	}
	fn, ok := module.executable.Functions[ref.FunctionID]
	if !ok {
		return nil, fmt.Errorf("reflect: Call target %s is missing", ref.FunctionID)
	}
	// The captured revision owns the signature, including all structural refs.
	signature := fn.Decl.Signature
	if receiver != nil {
		if len(signature.Params) == 0 {
			return nil, errors.New("reflect: method is missing its receiver")
		}
		signature.Params = signature.Params[1:]
	}
	params := make([]vmType, len(signature.Params))
	for i, param := range signature.Params {
		params[i] = module.runtimeType(param.Type)
	}
	args, err := reflectPrepareCallArguments(module, params, signature.Variadic, reflectedArgs, callSlice)
	if err != nil {
		return nil, err
	}
	if receiver != nil {
		args = append([]vmValue{*receiver}, args...)
	}
	return &artifactCallbackRequest{
		module: module, functionID: ref.FunctionID, args: args,
		captureSlots: ref.captureSlots, resultCount: len(fn.ResultTypes),
		result: reflectCallResult{module: module},
	}, nil
}

func reflectMethodModule(current *moduleInstance, method TypeMethodInfo) (*moduleInstance, error) {
	modulePath := strings.TrimSpace(method.ModulePath)
	if modulePath == "" {
		return nil, fmt.Errorf("reflect: method %s has no module", method.Name)
	}
	if current == nil || modulePath == current.modulePath() {
		if current == nil {
			return nil, fmt.Errorf("reflect: method %s has no module", method.Name)
		}
		return current, nil
	}
	module, ok := current.registry.module(modulePath)
	if !ok {
		return nil, fmt.Errorf("module %q is not loaded", modulePath)
	}
	return module, nil
}

func reflectPrepareCallArguments(target *moduleInstance, params []vmType, variadic bool, reflectedArgs []vmValue, callSlice bool) ([]vmValue, error) {
	if target == nil {
		return nil, errors.New("reflect: Call target has no defining module")
	}
	if callSlice && !variadic {
		return nil, errors.New("reflect: CallSlice of non-variadic function")
	}
	pack := variadic && !callSlice
	fixed := len(params)
	var element vmType
	if pack {
		if fixed == 0 {
			return nil, errors.New("reflect: variadic function missing final slice parameter")
		}
		fixed--
		var ok bool
		element, ok = params[fixed].SliceElem()
		if !ok {
			return nil, errors.New("reflect: variadic parameter is not a slice")
		}
	}
	if len(reflectedArgs) < fixed {
		return nil, errors.New("reflect: Call with too few input arguments")
	}
	if !pack && len(reflectedArgs) > fixed {
		return nil, errors.New("reflect: Call with too many input arguments")
	}
	args := make([]vmValue, 0, len(params))
	var tail []vmValue
	if pack {
		tail = make([]vmValue, 0, len(reflectedArgs)-fixed)
	}
	for i, arg := range reflectedArgs {
		value, err := reflectArgumentRuntimeValue(arg)
		if err != nil {
			return nil, err
		}
		expected := element
		if i < fixed {
			expected = params[i]
		}
		value, err = target.coerceAssignableValue(value, expected)
		if err != nil {
			return nil, fmt.Errorf("reflect: Call argument %d: %w", i, err)
		}
		if i < fixed {
			args = append(args, value)
		} else {
			tail = append(tail, value)
		}
	}
	if pack {
		args = append(args, newSliceHeaderValue(params[fixed], tail, 0, len(tail), cap(tail)))
	}
	return args, nil
}

func reflectArgumentRuntimeValue(value vmValue) (vmValue, error) {
	fields, err := reflectValuePayload(value)
	if err != nil {
		return vmValue{}, err
	}
	current, ok, err := reflectCurrentValue(fields)
	if err != nil {
		return vmValue{}, err
	}
	if !ok {
		return vmValue{}, errors.New("reflect: zero Value argument")
	}
	return current, nil
}

func reflectValueCallArguments(value vmValue) ([]vmValue, error) {
	items, ok := sliceValues(value)
	if !ok {
		return nil, errors.New("reflect.value_call expects Slice<reflect.Value> arguments")
	}
	out := make([]vmValue, 0, len(items))
	for _, item := range items {
		if _, err := reflectValuePayload(item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func reflectValueCallError(message string) []vmValue {
	return []vmValue{newSliceValue("Slice<reflect.Value>", nil), newVMValue("String", message), newVMValue("Bool", false)}
}
