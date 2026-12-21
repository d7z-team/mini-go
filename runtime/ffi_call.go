package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/ffi"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func ffiPayloadSlice(value vmValue) (*vmSlice, error) {
	elem, ok := value.Type.SliceElem()
	if !ok || !elem.Primitive(types.PrimitiveUint8) {
		return nil, fmt.Errorf("FFI payload must be []byte, got %s", value.Type)
	}
	payload := value.payload()
	if payload == nil {
		return nil, nil
	}
	slice, ok := payload.(*vmSlice)
	if !ok {
		return nil, fmt.Errorf("invalid FFI byte slice %T", payload)
	}
	return slice, nil
}

func copyFFIPayload(module *moduleInstance, slice *vmSlice) ([]byte, error) {
	if slice == nil {
		return nil, nil
	}
	if slice.byteBacked() {
		return slice.bytes(), nil
	}
	items := slice.values()
	out := make([]byte, len(items))
	for i, item := range items {
		item, err := module.coerceAssignableValue(item, "Uint8")
		if err != nil {
			return nil, fmt.Errorf("FFI payload byte %d: %w", i, err)
		}
		n, err := numericAsUint64(item)
		if err != nil || n > 255 {
			return nil, fmt.Errorf("FFI payload byte %d is not uint8", i)
		}
		out[i] = byte(n)
	}
	return out, nil
}

type pendingFFICall struct {
	mu               sync.Mutex
	vm               *vm
	call             ffi.Call
	cancel           context.CancelFunc
	result           ffi.Result
	state            pendingFFIState
	starting         bool
	startUnavailable bool
	entropyTarget    vmValue
	scope            *executionScope
	relay            *ffiCompletionRelay
	boundaryBytes    int64
	reservedReply    int64
	waitOwner        *taskOwnership
	waitTicket       *taskWaitTicket
}

func (call *pendingFFICall) bindWait(owner *taskOwnership, ticket *taskWaitTicket) {
	call.mu.Lock()
	call.waitOwner, call.waitTicket = owner, ticket
	ready := call.state == pendingFFIReady && !call.starting
	call.mu.Unlock()
	if ready {
		owner.notify(ticket)
	}
}

type pendingFFIState uint8

const (
	pendingFFIWaiting pendingFFIState = iota
	pendingFFIReady
	pendingFFIConsumed
	pendingFFICanceled
)

type ffiCompletionRelay struct {
	mu      sync.Mutex
	pending *pendingFFICall
}

func (relay *ffiCompletionRelay) complete(result ffi.Result) {
	relay.mu.Lock()
	pending := relay.pending
	relay.mu.Unlock()
	if pending != nil {
		pending.complete(result)
	} else if result.Discard != nil {
		result.Discard()
	}
}

func (relay *ffiCompletionRelay) detach() {
	if relay == nil {
		return
	}
	relay.mu.Lock()
	relay.pending = nil
	relay.mu.Unlock()
}

func (call *pendingFFICall) reserveReply(size int) int {
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.state != pendingFFIWaiting || call.vm == nil || call.reservedReply != 0 {
		return 0
	}
	vm := call.vm
	for {
		used := vm.pendingBoundaryBytes.Load()
		grant := min(int64(size), (vm.limits.MaxBoundaryBytes-used)/ir.StorageByteBytes)
		if grant <= 0 {
			return 0
		}
		if vm.pendingBoundaryBytes.CompareAndSwap(used, used+grant*ir.StorageByteBytes) {
			call.reservedReply = grant * ir.StorageByteBytes
			call.boundaryBytes += call.reservedReply
			return int(grant)
		}
	}
}

func (call *pendingFFICall) complete(result ffi.Result) {
	call.mu.Lock()
	if call.state != pendingFFIWaiting {
		call.mu.Unlock()
		if result.Discard != nil {
			result.Discard()
		}
		return
	}
	discard := result.Discard
	if call.entropyTarget.Type.Valid() {
		// The entire destination capacity was reserved before the read.
		if int64(len(result.Payload)) > call.boundaryBytes {
			result = ffi.Result{Err: errors.New("invalid entropy read size")}
		}
	} else if result.Err != nil {
		result.Payload = nil
	} else if machine := call.vm; machine != nil {
		if int64(len(result.Payload)) > machine.limits.MaxBoundaryBytes {
			result = ffi.Result{Err: ResourceLimitError{
				Code:    "execution.boundary_limit",
				Message: fmt.Sprintf("FFI response byte limit exceeded: max %d", machine.limits.MaxBoundaryBytes),
			}}
		} else if extra := int64(len(result.Payload))*ir.StorageByteBytes - call.reservedReply; extra <= 0 {
			machine.pendingBoundaryBytes.Add(extra)
			call.boundaryBytes += extra
			call.reservedReply = 0
		} else if err := machine.reserveBoundaryBytes(extra); err != nil {
			result = ffi.Result{Err: err}
		} else {
			call.boundaryBytes += extra
			call.reservedReply = 0
		}
	}
	if result.Err != nil {
		if call.reservedReply != 0 {
			call.vm.pendingBoundaryBytes.Add(-call.reservedReply)
			call.boundaryBytes -= call.reservedReply
			call.reservedReply = 0
		}
		result.Discard = nil
	}
	call.result = result
	call.state = pendingFFIReady
	machine := call.vm
	owner, ticket := call.waitOwner, call.waitTicket
	starting := call.starting
	call.mu.Unlock()
	if owner != nil && !starting {
		owner.notify(ticket)
	}
	if result.Err != nil && discard != nil {
		discard()
	}
	if machine != nil && !starting {
		machine.signalWake()
	}
}

// finishStart commits the host handle before publishing an early reply. A
// failed start owns disposal of that reply even if completion arrived first.
func (call *pendingFFICall) finishStart(hostCall ffi.Call, startErr error) {
	call.mu.Lock()
	call.starting = false
	if call.state == pendingFFICanceled || call.state == pendingFFIConsumed {
		call.mu.Unlock()
		if hostCall != nil {
			hostCall.Cancel()
		}
		return
	}
	var discard func()
	if startErr != nil {
		discard = call.result.Discard
		responseBytes := int64(len(call.result.Payload))*ir.StorageByteBytes + call.reservedReply
		call.reservedReply = 0
		call.boundaryBytes -= responseBytes
		if call.vm != nil {
			call.vm.pendingBoundaryBytes.Add(-responseBytes)
		}
		call.startUnavailable = errors.Is(startErr, ffi.ErrRouteUnavailable)
		call.result = ffi.Result{Err: startErr}
		call.state = pendingFFIReady
	} else {
		call.call = hostCall
	}
	ready := call.state == pendingFFIReady
	machine, owner, ticket := call.vm, call.waitOwner, call.waitTicket
	call.mu.Unlock()
	if startErr != nil && hostCall != nil {
		hostCall.Cancel()
	}
	if discard != nil {
		discard()
	}
	if ready {
		if owner != nil {
			owner.notify(ticket)
		}
		if machine != nil {
			machine.signalWake()
		}
	}
}

func (vm *vm) startFFICall(scope *executionScope, route string, module *moduleInstance, value vmValue, invocation *ffi.Invocation) (*pendingFFICall, error) {
	slice, err := ffiPayloadSlice(value)
	if err != nil {
		return nil, err
	}
	size := len(route)
	if slice != nil {
		size += slice.Len
	}
	return vm.startHostOperation(scope, size, vmValue{}, func(ctx context.Context, done ffi.Completion) (ffi.Call, error) {
		if vm.ffiSession == nil {
			return nil, ffi.ErrRouteUnavailable
		}
		session, ok := vm.ffiSession.(ffi.ImportSession)
		if invocation != nil && !ok {
			return nil, ffi.ErrRouteUnavailable
		}
		payload, err := copyFFIPayload(module, slice)
		if err != nil {
			return nil, err
		}
		if invocation == nil {
			return vm.ffiSession.Start(ctx, ffi.Request{Route: route, Payload: payload}, done)
		}
		invocation.Payload = payload
		return session.StartImport(ctx, *invocation, done)
	})
}

func (vm *vm) startHostOperation(scope *executionScope, size int, entropyTarget vmValue, start func(context.Context, ffi.Completion) (ffi.Call, error)) (*pendingFFICall, error) {
	if vm == nil || vm.machine == nil {
		return nil, errors.New("FFI call requires an active execution")
	}
	if scope == nil || scope.settled {
		return nil, errors.New("FFI call requires an active execution scope")
	}
	if int64(size) > vm.limits.MaxBoundaryBytes {
		return nil, ResourceLimitError{
			Code:    "execution.boundary_limit",
			Message: fmt.Sprintf("FFI request byte limit exceeded: max %d", vm.limits.MaxBoundaryBytes),
		}
	}
	if err := vm.reservePendingEvent(); err != nil {
		return nil, err
	}
	requestBytes := int64(size) * ir.StorageByteBytes
	if err := vm.reserveBoundaryBytes(requestBytes); err != nil {
		vm.pendingEvents.Add(-1)
		return nil, err
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if scope.deadline != nil {
		ctx, cancel = context.WithDeadline(context.Background(), scope.admittedAt.Add(vm.limits.MaxScopeDuration))
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	pending := &pendingFFICall{
		vm: vm, cancel: cancel, scope: scope, entropyTarget: entropyTarget,
		boundaryBytes: requestBytes, starting: true,
	}
	relay := &ffiCompletionRelay{pending: pending}
	pending.relay = relay
	if vm.ffiCalls == nil {
		vm.ffiCalls = make(map[*pendingFFICall]struct{})
	}
	vm.ffiCalls[pending] = struct{}{}
	vm.machine.addScopeFFI(scope)
	if !entropyTarget.Type.Valid() {
		ctx = ffi.WithReplyReservation(ctx, pending.reserveReply)
	}
	call, err := start(ctx, relay.complete)
	pending.finishStart(call, err)
	return pending, nil
}

// materializeForFrame completes the managed publication before consuming the
// host reply. A later frame push cannot roll back an already-settled call.
func (call *pendingFFICall) materializeForFrame(module *moduleInstance, batch *managedAllocationBatch) ([]vmValue, bool, error) {
	if call == nil || module == nil || module.vm == nil {
		return nil, false, errors.New("FFI continuation has no managed owner")
	}
	call.mu.Lock()
	if call.state != pendingFFIReady || call.starting {
		call.mu.Unlock()
		return nil, false, nil
	}
	machine := call.vm
	message := ""
	status := int64(0)
	if call.result.Err != nil {
		message = call.result.Err.Error()
		status = 2
		if call.startUnavailable {
			status = 1
		}
	}
	var values []vmValue
	if call.entropyTarget.Type.Valid() {
		values = cryptoRandReadResult(len(call.result.Payload), call.result.Err)
	} else {
		values = []vmValue{
			newByteSliceHeaderValue("Slice<Uint8>", call.result.Payload, len(call.result.Payload), len(call.result.Payload)),
			newVMValue("String", message),
			newVMValue("Int", status),
		}
	}
	for index := range 2 {
		published, err := module.importDetachedValueWithBatch(values[index], map[uintptr]guestRef{}, batch)
		if err != nil {
			call.mu.Unlock()
			return nil, false, err
		}
		values[index] = published
	}
	if call.entropyTarget.Type.Valid() && len(call.result.Payload) != 0 {
		dst := call.entropyTarget.payload().(*vmSlice)
		dst.writeBytes(0, call.result.Payload)
	}
	// The call lock remains held across preparation. This prevents cancellation
	// from winning between the final managed write and state consumption.
	relay := call.relay
	scope := call.scope
	boundaryBytes := call.boundaryBytes
	call.result = ffi.Result{}
	call.state = pendingFFIConsumed
	call.cancel()
	call.call, call.vm, call.scope, call.relay = nil, nil, nil, nil
	call.waitOwner, call.waitTicket = nil, nil
	call.boundaryBytes = 0
	call.mu.Unlock()
	if relay != nil {
		relay.detach()
	}
	if machine != nil {
		machine.releasePendingEvent(boundaryBytes)
		delete(machine.ffiCalls, call)
		if machine.machine != nil {
			machine.machine.releaseScopeFFI(scope)
		}
	}
	return values, true, nil
}

func (call *pendingFFICall) settle(next pendingFFIState) (ffi.Result, bool) {
	call.mu.Lock()
	valid := false
	switch next {
	case pendingFFIConsumed:
		valid = call.state == pendingFFIReady && !call.starting
	case pendingFFICanceled:
		valid = call.state != pendingFFIConsumed && call.state != pendingFFICanceled
	}
	if !valid {
		call.mu.Unlock()
		return ffi.Result{}, false
	}
	call.state = next
	call.cancel()
	result := call.result
	call.result = ffi.Result{}
	machine, scope, relay, hostCall, boundaryBytes := call.vm, call.scope, call.relay, call.call, call.boundaryBytes
	call.vm, call.scope, call.relay, call.call = nil, nil, nil, nil
	call.waitOwner, call.waitTicket = nil, nil
	call.boundaryBytes = 0
	call.mu.Unlock()
	relay.detach()
	if machine != nil {
		machine.releasePendingEvent(boundaryBytes)
		delete(machine.ffiCalls, call)
		if machine.machine != nil {
			machine.machine.releaseScopeFFI(scope)
		}
	}
	if next == pendingFFICanceled && hostCall != nil {
		hostCall.Cancel()
	}
	if next == pendingFFICanceled && result.Discard != nil {
		result.Discard()
	}
	return result, true
}

func (call *pendingFFICall) stop() {
	if call == nil {
		return
	}
	_, _ = call.settle(pendingFFICanceled)
}

func (vm *vm) closeFFICalls() {
	if vm == nil {
		return
	}
	for call := range vm.ffiCalls {
		call.stop()
	}
	clear(vm.ffiCalls)
}

func (vm *vm) cancelScopeFFICalls(scopeID int64) {
	for call := range vm.ffiCalls {
		if call != nil && call.scope != nil && call.scope.id == scopeID {
			call.stop()
		}
	}
}

func (vm *vm) cancelScopeResources(scopeID int64) {
	if vm == nil || scopeID == 0 {
		return
	}
	vm.cancelScopeTimers(scopeID)
	vm.cancelScopeFFICalls(scopeID)
}
