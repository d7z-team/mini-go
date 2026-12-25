package runtime

import (
	"errors"
	"fmt"
)

const (
	reflectSelectSend    = 1
	reflectSelectRecv    = 2
	reflectSelectDefault = 3
)

type reflectSelectRequest struct {
	ctx       intrinsicContext
	selection *channelSelection
	// Select maps eligible cases to their source indexes. Send and Recv
	// have a single case and no index result.
	indexes []int
}

func (request *reflectSelectRequest) Error() string {
	return "reflect select blocked"
}

func reflectSelect(ctx intrinsicContext, args []vmValue) ([]vmValue, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("reflect.select expects 1 argument, got %d", len(args))
	}
	values, ok := sliceValues(args[0])
	if !ok {
		return reflectSelectError("reflect.Select: cases must be []SelectCase"), nil
	}
	module := reflectRelationModule(ctx)
	cases := make([]channelSelectCase, 0, len(values))
	indexes := make([]int, 0, len(values))
	defaultIndex := -1
	for index, value := range values {
		fields, ok := materializeStructValue(value.payload())
		if !ok {
			return reflectSelectError(fmt.Sprintf("reflect.Select: invalid case %d", index)), nil
		}
		direction, err := asInt64(fields["Dir"])
		if err != nil || direction < reflectSelectSend || direction > reflectSelectDefault {
			return reflectSelectError(fmt.Sprintf("reflect.Select: invalid Dir for case %d", index)), nil
		}
		if direction == reflectSelectDefault {
			if defaultIndex >= 0 {
				return reflectSelectError("reflect.Select: multiple default cases"), nil
			}
			defaultIndex = index
			continue
		}
		channel, present, message := reflectCurrentValueArg(fields["Chan"], "Select")
		if !present {
			payload, payloadErr := reflectValuePayload(fields["Chan"])
			if payloadErr == nil && !reflectBoolField(payload.get("valid")) {
				continue
			}
			return reflectSelectError(message), nil
		}
		if module == nil || !module.isWaitableTypeName(channel.Type) {
			return reflectSelectError(fmt.Sprintf("reflect.Select: case %d uses non-chan value", index)), nil
		}
		selected := channelSelectCase{channel: channel, send: direction == reflectSelectSend}
		if selected.send {
			send, present, message := reflectCurrentValueArg(fields["Send"], "Select")
			if !present {
				return reflectSelectError(message), nil
			}
			selected.value = send
		}
		cases = append(cases, selected)
		indexes = append(indexes, index)
	}
	return ctx.reflectWait(cases, indexes, defaultIndex)
}

func (ctx intrinsicContext) reflectWait(cases []channelSelectCase, indexes []int, defaultIndex int) ([]vmValue, error) {
	selection, err := ctx.vm.prepareChannelSelection(ctx.task, reflectRelationModule(ctx), cases)
	if err != nil {
		var limit ResourceLimitError
		if errors.Is(err, errManagedCollection) || errors.As(err, &limit) {
			return nil, err
		}
		return reflectWaitError(cases, indexes, err.Error()), nil
	}
	request := &reflectSelectRequest{ctx: ctx, selection: selection, indexes: indexes}
	if selection.tryCommit() {
		return request.complete()
	}
	if defaultIndex >= 0 {
		selection.complete(-1, vmValue{}, false)
		return reflectSelectResult(defaultIndex, zeroReflectValueValue(), false), nil
	}
	selection.register()
	return nil, request
}

func reflectWaitError(cases []channelSelectCase, indexes []int, message string) []vmValue {
	if indexes != nil {
		return reflectSelectError(message)
	}
	if cases[0].send {
		return reflectChannelStatus(message)
	}
	return reflectValueRecvError(message)
}

func (request *reflectSelectRequest) complete() ([]vmValue, error) {
	selection := request.selection
	if selection.err != nil {
		var fault *guestPanic
		if !errors.As(selection.err, &fault) {
			return nil, selection.err
		}
		return reflectWaitError(selection.cases, request.indexes, fault.Error()), nil
	}
	if request.indexes == nil {
		if selection.cases[0].send {
			return reflectChannelStatus(""), nil
		}
		return reflectRecvResult(request.ctx, selection.value, selection.ok), nil
	}
	index := selection.index
	if index < 0 || index >= len(request.indexes) {
		return nil, fmt.Errorf("reflect.Select: invalid selected index %d", index)
	}
	if selection.cases[index].send {
		return reflectSelectResult(request.indexes[index], zeroReflectValueValue(), false), nil
	}
	snapshot, err := reflectValueSnapshot(request.ctx, selection.value)
	if err != nil {
		return reflectSelectError(err.Error()), nil
	}
	return reflectSelectResult(request.indexes[index], snapshot, selection.ok), nil
}

func reflectSelectResult(index int, value vmValue, received bool) []vmValue {
	return []vmValue{
		newVMValue("Int", int64(index)), value, newVMValue("Bool", received),
		newVMValue("String", ""), newVMValue("Bool", true),
	}
}

func reflectSelectError(message string) []vmValue {
	return []vmValue{
		newVMValue("Int", int64(0)), zeroReflectValueValue(), newVMValue("Bool", false),
		newVMValue("String", message), newVMValue("Bool", false),
	}
}
