package runtime

import "fmt"

func reflectMakeChan(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("reflect.make_chan expects 2 arguments, got %d", len(args))
	}
	typ, err := reflectRuntimeTypeFromTypeValue(ctx, args[0])
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	info, err := reflectResolvedTypeInfo(ctx, args[0])
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	if info.Kind != "chan" && info.Kind != "recv_chan" && info.Kind != "send_chan" {
		return reflectValueError("reflect.MakeChan of non-chan type"), nil
	}
	if info.Kind != "chan" {
		return reflectValueError("reflect.MakeChan: unidirectional channel type"), nil
	}
	buffer, err := asInt64(args[1])
	if err != nil || buffer < 0 {
		return reflectValueError("reflect.MakeChan: negative buffer size"), nil
	}
	module := reflectRelationModule(ctx)
	value, err := makeWaitableValueWithBatch(module, typ, newVMValue("Int", buffer), ctx.batch)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	out, err := reflectValueSnapshot(ctx, value)
	if err != nil {
		return reflectValueError(err.Error()), nil
	}
	return reflectValueOK(out), nil
}

func reflectValueSend(try bool) intrinsicFunc {
	op, failure := "Send", reflectChannelStatus
	if try {
		op, failure = "TrySend", reflectTrySendError
	}
	return func(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("reflect.%s expects 2 arguments, got %d", op, len(args))
		}
		channel, ok, message := reflectCurrentValueArg(args[0], op)
		if !ok {
			return failure(message), nil
		}
		value, ok, message := reflectCurrentValueArg(args[1], op)
		if !ok {
			return failure(message), nil
		}
		module := reflectRelationModule(ctx)
		if module == nil || !module.isWaitableTypeName(channel.Type) {
			return failure("reflect: " + op + " of non-chan Value"), nil
		}
		if !try {
			return ctx.reflectWait([]channelSelectCase{{channel: channel, send: true, value: value}}, nil, -1)
		}
		selected, err := waitableTrySendValue(module, channel, value, ctx.batch)
		if err != nil {
			return failure(err.Error()), nil
		}
		return []vmValue{newBoolValue(selected), newVMValue("String", ""), newBoolValue(true)}, nil
	}
}

func reflectValueRecv(try bool) intrinsicFunc {
	op := "Recv"
	if try {
		op = "TryRecv"
	}
	return func(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("reflect.%s expects 1 argument, got %d", op, len(args))
		}
		channel, ok, message := reflectCurrentValueArg(args[0], op)
		if !ok {
			return reflectValueRecvError(message), nil
		}
		module := reflectRelationModule(ctx)
		if module == nil || !module.isWaitableTypeName(channel.Type) {
			return reflectValueRecvError("reflect: " + op + " of non-chan Value"), nil
		}
		value, received, closed, err := waitableTryRecvValue(module, channel, ctx.batch)
		if err != nil {
			return reflectValueRecvError(err.Error()), nil
		}
		if received || closed {
			return reflectRecvResult(ctx, value, received), nil
		}
		if try {
			return []vmValue{zeroReflectValueValue(), newBoolValue(false), newVMValue("String", ""), newBoolValue(true)}, nil
		}
		return ctx.reflectWait([]channelSelectCase{{channel: channel}}, nil, -1)
	}
}

func reflectRecvResult(ctx intrinsicContext, value vmValue, received bool) []vmValue {
	snapshot, err := reflectValueSnapshot(ctx, value)
	if err != nil {
		return reflectValueRecvError(err.Error())
	}
	return []vmValue{snapshot, newBoolValue(received), newVMValue("String", ""), newBoolValue(true)}
}

func reflectValueRecvError(message string) []vmValue {
	return []vmValue{zeroReflectValueValue(), newBoolValue(false), newVMValue("String", message), newBoolValue(false)}
}

func reflectChannelStatus(message string) []vmValue {
	return []vmValue{newVMValue("String", message), newBoolValue(message == "")}
}

func reflectTrySendError(message string) []vmValue {
	return []vmValue{newVMValue("Bool", false), newVMValue("String", message), newVMValue("Bool", false)}
}

func reflectValueClose(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("reflect.value_close expects 1 argument, got %d", len(args))
	}
	channel, ok, message := reflectCurrentValueArg(args[0], "Close")
	if !ok {
		return reflectChannelStatus(message), nil
	}
	module := reflectRelationModule(ctx)
	if module == nil || !module.isWaitableTypeName(channel.Type) {
		return reflectChannelStatus("reflect: Close of non-chan Value"), nil
	}
	if err := waitableCloseValue(module, channel); err != nil {
		return reflectChannelStatus(err.Error()), nil
	}
	return reflectChannelStatus(""), nil
}
