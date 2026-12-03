package runtime

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	"github.com/d7z-team/mini-go/ffi"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func (machine *executionMachine) executeControl(task *executionTask, current *executionFrame, pc int, inst *preparedInstruction) (taskYield, bool, error) {
	callFrame := current.frame
	yield, handled, err := machine.executeControlBody(task, current, pc, inst)
	callFrame.releasePopValues()
	task.preparingSelection = nil
	return yield, handled, err
}

func (machine *executionMachine) executeControlBody(task *executionTask, current *executionFrame, pc int, inst *preparedInstruction) (taskYield, bool, error) {
	callFrame := current.frame
	switch inst.op {
	case preparedSelect:
		payload := inst.selection
		cases := make([]channelSelectCase, len(payload.Cases))
		for index, selected := range payload.Cases {
			cases[index].channel = callFrame.localCells[callFrame.function.LocalIndexes[selected.Channel]].load()
			if selected.Send != "" {
				cases[index].send = true
				cases[index].value = callFrame.localCells[callFrame.function.LocalIndexes[selected.Send]].load()
			}
		}
		selection, err := machine.vm.prepareChannelSelection(task, callFrame.module, cases)
		if err != nil {
			return taskYield{}, true, err
		}
		if !selection.tryCommit() {
			if payload.Default {
				selection.complete(-1, vmValue{}, false)
			} else {
				selection.register()
				machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "select", selection: selection, selectPayload: payload})
				return taskYield{kind: taskYieldBlocked}, true, nil
			}
		}
		return taskYield{}, true, selection.deliver(callFrame, payload, false)
	case preparedAddressOf:
		payload := inst.address
		module, err := machine.vm.directCallModule(callFrame.module, payload.ModulePath)
		if err != nil {
			return taskYield{}, true, err
		}
		ready := func(_ *executionTask, caller *executionFrame) error {
			export, ok := module.executable.Exports[payload.Export]
			if !ok || export.Kind != "global" {
				return fmt.Errorf("address target %s.%s is not an exported variable", payload.ModulePath, payload.Export)
			}
			value, err := caller.frame.slotAddress(module.state.globals[export.ID], *payload)
			if err != nil {
				return err
			}
			caller.frame.push(value)
			return nil
		}
		if module.state.initState == moduleInitializing && module.state.initTask == task {
			return taskYield{}, true, ready(task, current)
		}
		return taskYield{}, true, machine.initializeModule(task, current, module, ready)
	case preparedLoadExport:
		payload := inst.export
		module, err := machine.vm.directCallModule(callFrame.module, payload.ModulePath)
		if err != nil {
			return taskYield{}, true, err
		}
		ready := func(_ *executionTask, caller *executionFrame) error {
			value, err := loadInitializedExport(module, payload.Export)
			if err != nil {
				return err
			}
			caller.frame.push(value)
			return nil
		}
		if module.state.initState == moduleInitializing && module.state.initTask == task {
			return taskYield{}, true, ready(task, current)
		}
		return taskYield{}, true, machine.initializeModule(task, current, module, ready)
	case preparedInitModule:
		payload := inst.initModule
		module, err := machine.vm.directCallModule(callFrame.module, payload.ModulePath)
		if err != nil {
			return taskYield{}, true, err
		}
		return taskYield{}, true, machine.initializeModule(task, current, module, nil)
	case preparedCallDirect:
		payload := inst.call
		target, function, err := machine.directCallTarget(callFrame, inst)
		if err != nil {
			return taskYield{}, true, err
		}
		if target.state != callFrame.module.state && !target.state.ready.Load() && target.state.initTask != task {
			functionForInitialization := function
			return taskYield{}, true, machine.initializeModule(task, current, target, func(task *executionTask, caller *executionFrame) error {
				args, err := caller.frame.popN(payload.ArgCount)
				if err != nil {
					return err
				}
				callee, err := machine.vm.newPreparedExecutionFrame(target, functionForInitialization, args, nil, task.id, payload.ResultCount, 0, task.allocationBatch)
				caller.frame.releasePopValues()
				if err != nil {
					return err
				}
				task.frames = append(task.frames, callee)
				return nil
			})
		}
		operands, operandErr := callFrame.takeCallOperands(payload.ArgCount)
		if operandErr != nil {
			return taskYield{}, true, operandErr
		}
		callee, err := machine.vm.newPreparedExecutionFrameFromOperands(target, function, callFrame, operands, nil, task.id, payload.ResultCount, task.allocationBatch)
		if err != nil {
			return taskYield{}, true, err
		}
		task.frames = append(task.frames, callee)
		return taskYield{}, true, nil
	case preparedTailCallDirect:
		payload := inst.call
		target, function, err := machine.directCallTarget(callFrame, inst)
		if err != nil {
			return taskYield{}, true, err
		}
		if target.state != callFrame.module.state && !target.state.ready.Load() && target.state.initTask != task {
			err = machine.initializeModule(task, current, target, func(task *executionTask, caller *executionFrame) error {
				return machine.enterDirectTailCall(task, caller, target, function, payload)
			})
			return taskYield{}, true, err
		}
		return taskYield{}, true, machine.enterDirectTailCall(task, current, target, function, payload)
	case preparedCallValue:
		payload := inst.call
		operands, err := callFrame.takeCallOperands(payload.ArgCount + 1)
		if err != nil {
			return taskYield{}, true, err
		}
		value, err := callFrame.readOperand(operands[0])
		if err != nil {
			return taskYield{}, true, err
		}
		if target, ok := value.payload().(reflectMakeFuncTarget); ok {
			args := make([]vmValue, len(operands)-1)
			for i, operand := range operands[1:] {
				args[i], err = callFrame.readOperand(operand)
				if err != nil {
					return taskYield{}, true, err
				}
			}
			request, err := target.callbackRequest(machine.vm, args)
			if err != nil {
				return taskYield{}, true, err
			}
			callee, err := machine.vm.newExecutionFrame(request.module, request.functionID, request.args, request.captureSlots, task.id, request.resultCount, 0, task.allocationBatch)
			if err != nil {
				return taskYield{}, true, err
			}
			callee.resume = machine.reflectCallCompletion(request.result, payload.ResultCount, "reflect MakeFunc returned")
			task.frames = append(task.frames, callee)
			return taskYield{}, true, nil
		}
		target, ref, err := machine.vm.resolveFunctionValue(callFrame.module, value)
		if err != nil {
			if errors.Is(err, errNilFunctionCall) {
				machine.startPanic(task, current, pc, newVMValue("String", errNilFunctionCall.Error()))
				return taskYield{}, true, nil
			}
			return taskYield{}, true, err
		}
		function, ok := target.executable.Functions[ref.FunctionID]
		if !ok {
			return taskYield{}, true, fmt.Errorf("unknown function %q", ref.FunctionID)
		}
		callee, err := machine.vm.newPreparedExecutionFrameFromOperands(target, function, callFrame, operands[1:], ref.captureSlots, task.id, payload.ResultCount, task.allocationBatch)
		if err != nil {
			return taskYield{}, true, err
		}
		task.frames = append(task.frames, callee)
		return taskYield{}, true, nil
	case preparedCallInterface:
		payload := inst.interfaceCall
		operands, err := callFrame.takeCallOperands(payload.ArgCount + 1)
		if err != nil {
			return taskYield{}, true, err
		}
		value, err := callFrame.readOperand(operands[0])
		if err != nil {
			return taskYield{}, true, err
		}
		receiver, target, function, err := callFrame.module.resolveInterfaceCall(value, inst)
		if err != nil {
			return taskYield{}, true, err
		}
		source := &frameArgumentSource{caller: callFrame, operands: operands, receiver: receiver, hasReceiver: true, transfers: inst.arguments, validated: true}
		callee, err := machine.vm.newPreparedExecutionFrameWithSource(target, function, nil, source, nil, task.id, payload.ResultCount, 0, task.allocationBatch)
		if err != nil {
			return taskYield{}, true, err
		}
		task.frames = append(task.frames, callee)
		return taskYield{}, true, nil
	case preparedSpawn:
		payload := inst.call
		values, err := callFrame.popN(payload.ArgCount + 1)
		if err != nil {
			return taskYield{}, true, err
		}
		target, ref, err := machine.vm.resolveFunctionValue(callFrame.module, values[0])
		if err != nil {
			return taskYield{}, true, err
		}
		args := values[1:]
		childID := machine.vm.nextSpawnExecutionContextID()
		// Spawn has no caller result slots; the child's declared return values
		// are discarded when its task completes.
		childFrame, err := machine.vm.newExecutionFrame(target, ref.FunctionID, args, ref.captureSlots, childID, -1, ir.StorageControlRecordBytes)
		if err != nil {
			return taskYield{}, true, err
		}
		child := &executionTask{id: childID, scope: task.scope, execution: task.execution, budget: task.budget, frames: []*executionFrame{childFrame}, debugParents: machine.debugParentSnapshot(task)}
		return taskYield{kind: taskYieldSpawn, child: child}, true, nil
	case preparedWaitableSend, preparedWaitableRecv, preparedWaitableRecvOK:
		selected := channelSelectCase{send: inst.op == preparedWaitableSend}
		var err error
		if selected.send {
			selected.channel, selected.value, err = callFrame.pop2()
		} else {
			selected.channel, err = callFrame.pop()
		}
		if err != nil {
			return taskYield{}, true, err
		}
		resource, err := waitableValueData(callFrame.module, selected.channel)
		if err != nil {
			return taskYield{}, true, err
		}
		ready := waitableRecvReady(resource)
		if selected.send {
			ready = waitableSendReady(resource)
		}
		if ready {
			// Keep the logical control admission of a one-case selection. A
			// ready operation needs no registration or selection host object.
			const logicalBytes = 2*ir.StorageControlRecordBytes + 3*ir.StorageDynamicBytes
			if err := machine.vm.chargeAllocationBytes(logicalBytes, task.allocationBatch); err != nil {
				return taskYield{}, true, err
			}
			defer machine.vm.releaseAllocationBytes(logicalBytes)
			if selected.send {
				_, err := waitableTrySendValue(callFrame.module, selected.channel, selected.value, task.allocationBatch)
				return taskYield{}, true, err
			}
			value, ok, _, err := waitableTryRecvValue(callFrame.module, selected.channel, task.allocationBatch)
			if err == nil {
				callFrame.push(value)
				if inst.op == preparedWaitableRecvOK {
					callFrame.push(newBoolValue(ok))
				}
			}
			return taskYield{}, true, err
		}
		selection, err := machine.vm.prepareChannelSelection(task, callFrame.module, []channelSelectCase{selected})
		if err != nil {
			return taskYield{}, true, err
		}
		if !selection.tryCommit() {
			selection.register()
			machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "select", selection: selection, withOK: inst.op == preparedWaitableRecvOK})
			return taskYield{kind: taskYieldBlocked}, true, nil
		}
		return taskYield{}, true, selection.deliver(callFrame, nil, inst.op == preparedWaitableRecvOK)
	case preparedReadEntropy:
		destination, err := callFrame.pop()
		if err != nil {
			return taskYield{}, true, err
		}
		slice, _ := destination.payload().(*vmSlice)
		if slice == nil || slice.Len == 0 {
			for _, value := range cryptoRandReadResult(0, nil) {
				callFrame.push(value)
			}
			return taskYield{}, true, nil
		}
		size := slice.Len
		vm := machine.vm
		pending, err := vm.startHostOperation(task.scope, size, destination, func(ctx context.Context, done ffi.Completion) (ffi.Call, error) {
			vm.entropyWorkers.Go(func() {
				select {
				case vm.entropyGate <- struct{}{}:
					defer func() { <-vm.entropyGate }()
				case <-ctx.Done():
					return
				}
				if ctx.Err() == nil {
					done(readEntropy(ctx, vm.entropy, size))
				}
			})
			return nil, nil
		})
		if err != nil {
			return taskYield{}, true, err
		}
		machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "ffi", ffi: pending})
		return taskYield{kind: taskYieldBlocked}, true, nil
	case preparedCallFFI:
		arity := 2
		if inst.binding != nil {
			arity = 5
		}
		args, err := callFrame.popN(arity)
		if err != nil {
			return taskYield{}, true, err
		}
		var invocation *ffi.Invocation
		var route string
		if inst.binding != nil {
			route = inst.binding.Route
			invocation = &ffi.Invocation{Import: *inst.binding, Lease: args[0].scalar, Epoch: args[1].scalar, Object: args[2].scalar, TimeoutNanos: int64(args[3].scalar)}
		} else {
			var ok bool
			route, ok = args[0].payload().(string)
			if !ok {
				return taskYield{}, true, fmt.Errorf("FFI route must be a string, got %s", args[0].Type)
			}
		}
		bytes, err := ffiPayloadBytes(callFrame.module, args[arity-1])
		if err != nil {
			return taskYield{}, true, err
		}
		if machine.vm.ffiSession == nil {
			callFrame.push(newByteSliceValue("Slice<Uint8>", ""))
			callFrame.push(newVMValue("String", "FFI route unavailable"))
			callFrame.push(newVMValue("Int", int64(1)))
			return taskYield{}, true, nil
		}
		pending, err := machine.vm.startFFICall(task.scope, route, bytes, invocation)
		if err != nil {
			return taskYield{}, true, err
		}
		machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "ffi", ffi: pending})
		return taskYield{kind: taskYieldBlocked}, true, nil
	case preparedDeferPush:
		value, err := callFrame.pop()
		if err != nil {
			return taskYield{}, true, err
		}
		ownerDepth := 0
		if inst.deferValue != nil {
			ownerDepth = inst.deferValue.OwnerDepth
		}
		if ownerDepth < 0 || ownerDepth >= len(task.frames) {
			return taskYield{}, true, fmt.Errorf("defer owner depth %d exceeds frame stack", ownerDepth)
		}
		_, ref, err := machine.vm.resolveFunctionValue(callFrame.module, value)
		if err != nil {
			return taskYield{}, true, err
		}
		owner := task.frames[len(task.frames)-1-ownerDepth]
		reservation, err := machine.vm.reserveControlBytes(ir.StorageControlRecordBytes, task.allocationBatch)
		if err != nil {
			callFrame.slotInput++
			return taskYield{}, true, err
		}
		if len(owner.frame.defers) == cap(owner.frame.defers) {
			growth := max(1, cap(owner.frame.defers))
			if err := owner.frame.growResident(uint64(growth) * uint64(unsafe.Sizeof(deferredCall{}))); err != nil {
				reservation.abort()
				callFrame.slotInput++
				return taskYield{}, true, err
			}
			defers := make([]deferredCall, len(owner.frame.defers), cap(owner.frame.defers)+growth)
			copy(defers, owner.frame.defers)
			owner.frame.defers = defers
		}
		reservation.commit()
		owner.frame.defers = append(owner.frame.defers, deferredCall{caller: callFrame.module, ref: ref, admittedBytes: ir.StorageControlRecordBytes})
		return taskYield{}, true, nil
	case preparedRecover:
		callFrame.push(machine.recoverValue(task))
		return taskYield{}, true, nil
	case preparedPanic:
		value, err := callFrame.pop()
		if err != nil {
			return taskYield{}, true, err
		}
		machine.startPanic(task, current, pc, value)
		return taskYield{}, true, nil
	case preparedReturn:
		payload := inst.returnValue
		if len(task.frames) > 1 && len(callFrame.defers) == 0 && !callFrame.hasResultLocals() && current.resume == nil && !current.deferred &&
			payload.ResultCount == current.expectedResults && callFrame.returnRegisters(task.frames[len(task.frames)-2].frame, inst.operands.Inputs) {
			current.setCompletion(frameCompletion{forwarded: true})
			return taskYield{}, true, nil
		}
		values, err := callFrame.popN(payload.ResultCount)
		if err != nil {
			return taskYield{}, true, err
		}
		values, err = callFrame.validateReturnValues(values)
		if err != nil {
			return taskYield{}, true, err
		}
		values = callFrame.retainReturnValues(values)
		current.setCompletion(frameCompletion{returnValues: values})
		return taskYield{}, true, nil
	default:
		return taskYield{}, false, nil
	}
}

func (machine *executionMachine) enterDirectTailCall(task *executionTask, current *executionFrame, target *moduleInstance, function *loadedFunction, payload *ir.CallPayload) error {
	callFrame := current.frame
	if payload == nil {
		return errors.New("tail call missing descriptor")
	}
	operands, err := callFrame.takeCallOperands(payload.ArgCount)
	if err != nil {
		return err
	}
	debugging := machine.vm.breakpointsActive.Load() || machine.vm.debugStepActive.Load() || machine.vm.hostPauseRequested.Load()
	if !debugging && len(callFrame.defers) == 0 {
		callee, err := machine.vm.newPreparedExecutionFrameFromOperands(target, function, callFrame, operands, nil, task.id, current.expectedResults, task.allocationBatch)
		if err != nil {
			return err
		}
		callee.resume = current.resume
		callee.abort = current.abort
		callee.deferred = current.deferred
		callee.recoveredPanic = current.recoveredPanic
		if callee.frame.revision == callFrame.revision {
			callee.pinnedRevision = current.pinnedRevision
			current.pinnedRevision = nil
		}
		current.resume = nil
		current.abort = nil
		task.frames[len(task.frames)-1] = callee
		callFrame.recycle()
		return nil
	}
	callee, err := machine.vm.newPreparedExecutionFrameFromOperands(target, function, callFrame, operands, nil, task.id, payload.ResultCount, task.allocationBatch)
	if err != nil {
		return err
	}
	callee.resume = func(_ *executionTask, caller *executionFrame, values []vmValue) error {
		normalized, err := caller.frame.normalizeReturnValues(values)
		if err != nil {
			return err
		}
		// The callee is recycled immediately after resume returns. Preserve
		// values that still occupy the callee stack backing array.
		caller.setCompletion(frameCompletion{returnValues: append([]vmValue(nil), normalized...)})
		return nil
	}
	task.frames = append(task.frames, callee)
	return nil
}
