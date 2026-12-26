package rpc

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/d7z-team/mini-go/ffi"
)

// FFIRoute identifies the MRPC extension on the generic FFI boundary.
const FFIRoute = "minigo.mrpc/v1"

// PublishProviderFunc makes a guest provider visible to an application-owned
// registry. The returned function removes the publication.
type PublishProviderFunc func(context.Context, Provider) (func() error, error)

// sessionConfig configures the MRPC extension for the generic FFI boundary.
// Binder enables outbound calls and PublishProvider enables guest providers;
// at least one must be set.
type sessionConfig struct {
	Budget          *Budget
	Observer        CallObserver
	Binder          Binder
	Limits          Limits
	PublishProvider PublishProviderFunc
	Interceptors    []UnaryInterceptor
}

// ffiSession exposes one Binder through the opaque VM FFI boundary. The session
// owns RouteSets that it creates, but it does not own the Binder or Providers.
type ffiSession struct {
	budget                         *Budget
	sessionID                      uint64
	nextCall                       atomic.Uint64
	activeCalls, controls, accepts int
	workBytes, controlBytes        int
	observer                       CallObserver
	binder                         Binder
	limits                         Limits

	storage         resourceStorage
	mu              sync.Mutex
	closed          bool
	nextLease       uint64
	reservations    int
	constructors    sync.WaitGroup
	workers         sync.WaitGroup
	cleanups        sync.WaitGroup
	callContext     context.Context
	cancelCalls     context.CancelFunc
	leases          map[uint64]*RouteSet
	providers       map[uint64]*ffiProvider
	retiring        map[uint64]*ffiLeaseCleanup
	publish         PublishProviderFunc
	interceptors    []UnaryInterceptor
	nextResult      uint64
	results         map[uint64]ffiPendingResult
	resultBytes     int
	decidingResults int
	shutdownOnce    sync.Once
	shutdownDone    chan struct{}
	shutdownErr     error
	onShutdown      func(*ffiSession)
}

var sessionIDs atomic.Uint64

// The empty payload contributes one length byte. Result IDs above 127 need
// additional bytes in a provisional response.
var ffiResponseHeader = len(encodeFFIResponse(ffiResponse{Version: FFIProtocol})) - 1

func newFFISession(config sessionConfig) (*ffiSession, error) {
	if config.Binder == nil && config.PublishProvider == nil {
		return nil, errors.New("MRPC FFI session requires a binder or provider publisher")
	}
	callContext, cancelCalls := context.WithCancel(context.Background())
	return &ffiSession{
		storage:  resourceStorage{shared: config.Budget},
		observer: config.Observer, budget: config.Budget, sessionID: sessionIDs.Add(1),
		binder: config.Binder, limits: normalizeLimits(config.Limits), publish: config.PublishProvider,
		interceptors: append([]UnaryInterceptor(nil), config.Interceptors...),
		leases:       make(map[uint64]*RouteSet), providers: make(map[uint64]*ffiProvider),
		shutdownDone: make(chan struct{}),
		retiring:     make(map[uint64]*ffiLeaseCleanup),
		results:      make(map[uint64]ffiPendingResult),
		callContext:  callContext, cancelCalls: cancelCalls,
	}, nil
}

func (b *ffiSession) Start(ctx context.Context, request ffi.Request, complete ffi.Completion) (ffi.Call, error) {
	if request.Route != FFIRoute {
		return nil, fmt.Errorf("%w: %s", ffi.ErrRouteUnavailable, request.Route)
	}
	prefix := newWireDecoder(request.Payload, 64)
	_, _ = prefix.rawView()
	op, _ := prefix.rawView()
	return b.startCall(ctx, string(op), len(request.Route)+len(request.Payload), len(request.Payload), complete, func(ctx context.Context) ffi.Result {
		decoded, err := decodeFFIRequest(request.Payload, b.limits)
		if err != nil {
			return ffi.Result{Err: fmt.Errorf("decode MRPC FFI request: %w", err)}
		}
		return b.handleRequest(ctx, decoded)
	})
}

func (b *ffiSession) StartImport(ctx context.Context, in ffi.Invocation, complete ffi.Completion) (ffi.Call, error) {
	if in.Route != FFIRoute {
		return nil, ffi.ErrRouteUnavailable
	}
	if in.Ownership != "data" && in.Ownership != "owned" {
		return nil, errors.New("invalid MRPC import ownership")
	}
	i := strings.LastIndexByte(in.Name, '.')
	if i <= 0 || i == len(in.Name)-1 {
		return nil, errors.New("invalid MRPC import method")
	}
	method := Method{
		ID: in.Name, Service: in.Name[:i], Name: in.Name[i+1:],
		ContractHash: in.ContractHash, ResourceTypeHash: in.ReceiverHash, Final: in.Ownership == "data",
	}
	if err := validateMethod(method); err != nil {
		return nil, err
	}
	if (in.ReceiverHash == "" && (in.Epoch != 0 || in.Object != 0)) ||
		(in.ReceiverHash != "" && (in.Epoch == 0 || in.Object == 0)) {
		return nil, errors.New("invalid MRPC import receiver")
	}
	var receiver *ResourceRef
	if in.ReceiverHash != "" {
		receiver = &ResourceRef{Epoch: in.Epoch, ObjectID: in.Object, TypeHash: in.ReceiverHash}
	}
	request := ffiRequest{
		Version: FFIProtocol, Operation: "call_" + in.Ownership,
		Lease: in.Lease, TimeoutNanos: in.TimeoutNanos, Payload: in.Payload,
		Method: method, Receiver: receiver,
	}
	return b.startCall(ctx, request.Operation, len(in.Route)+len(in.Payload), len(in.Payload), complete, func(ctx context.Context) ffi.Result {
		return b.handleRequest(ctx, request)
	})
}

func (b *ffiSession) startCall(ctx context.Context, op string, size, payload int, complete ffi.Completion, run func(context.Context) ffi.Result) (ffi.Call, error) {
	if complete == nil {
		return nil, errors.New("MRPC FFI completion is nil")
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errors.New("MRPC FFI session is closed")
	}
	work := &ffiWork{size: size}
	ok := payload <= b.limits.MaxMessageBytes && work.admit(b, op)
	if !ok {
		b.mu.Unlock()
		complete(ffi.Result{Payload: encodeFFIResponse(ffiResponse{Version: FFIProtocol, Code: CodeResourceExhausted, Message: "MRPC host admission limit exceeded"})})
		return nil, nil
	}
	b.workers.Add(1)
	b.mu.Unlock()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(b.callContext, cancel)
	go func() {
		defer b.workers.Done()
		defer stop()
		defer cancel()
		out := run(context.WithValue(callCtx, ffiWorkKey{}, work))
		b.mu.Lock()
		work.release(b)
		b.mu.Unlock()
		complete(out)
	}()
	return ffi.CancelFunc(cancel), nil
}

func (b *ffiSession) handleRequest(ctx context.Context, request ffiRequest) ffi.Result {
	var err error
	if request.Version != FFIProtocol {
		return ffi.Result{Err: errors.New("unsupported MRPC FFI version")}
	}
	if request.TimeoutNanos < 0 {
		return ffi.Result{Err: errors.New("invalid negative MRPC timeout")}
	}
	if request.TimeoutNanos > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(request.TimeoutNanos))
		defer cancel()
	}
	response := ffiResponse{Version: FFIProtocol}
	var release func() error
	switch request.Operation {
	case "open":
		response.Lease, err = b.open(ctx, request.Contract, request.Options)
		if err == nil {
			var routes *RouteSet
			routes, err = b.lookupLease(response.Lease)
			if err == nil {
				var w wireEncoder
				w.Uint(uint64(min(b.limits.MaxMessageBytes, routes.argumentBytes)))
				response.Payload = w.data
			}
		}
	case "call_data", "call_owned":
		if (request.Operation == "call_data") != request.Method.Final {
			err = StatusError{Code: CodeInvalidArgument, Message: "MRPC delivery does not match method"}
			break
		}
		response.Payload, response.RequestID, release, err = b.call(ctx, request)
	case "accept_result", "discard_result":
		release, err = b.decideResult(ctx, request.Lease, request.RequestID, request.Operation == "accept_result")
	case "release":
		if request.Resource == nil {
			err = StatusError{Code: CodeInvalidArgument, Message: "release requires a resource"}
		} else {
			var routes *RouteSet
			routes, err = b.lookupLease(request.Lease)
			if err == nil {
				err = routes.Drop(ctx, *request.Resource)
			}
		}
	case "close":
		err = b.closeLease(ctx, request.Lease)
	case "open_provider":
		response.Lease, err = b.openProvider(ctx, request.Target, request.Contract)
	case "accept":
		var event ffiProviderEvent
		event, err = b.acceptProvider(ctx, request.Lease)
		if err == nil {
			response.Operation = event.kind
			response.RequestID = event.id
			response.Method = event.method
			response.Receiver = event.receiver
			response.Payload = event.payload
		}
	case "respond":
		err = b.respondProvider(request.Lease, request.RequestID, request.Payload, request.Code, request.Message)
	case "close_provider":
		err = b.closeBinding(ctx, request.Lease, true)
	default:
		err = StatusError{Code: CodeInvalidArgument, Message: "unknown MRPC FFI operation"}
	}
	if err != nil {
		response.Code, response.Message = CodeOf(err)
	}
	result := ffi.Result{Payload: encodeFFIResponse(response)}
	if err == nil && release != nil {
		result.Discard = sync.OnceFunc(func() { b.scheduleCleanup(release) })
	}
	if err == nil && response.Lease != 0 {
		// The lease is already session-owned. A dropped open response must not
		// retain it until instance shutdown. Close remains idempotent with Shutdown.
		lease := response.Lease
		provider := request.Operation == "open_provider"
		result.Discard = sync.OnceFunc(func() {
			b.scheduleCleanup(func() error {
				return b.closeBinding(context.Background(), lease, provider)
			})
		})
	}
	if len(result.Payload) > b.limits.MaxMessageBytes {
		if result.Discard != nil {
			result.Discard()
		}
		if request.Operation == "accept" && response.Operation == "call" {
			_ = b.respondProvider(request.Lease, response.RequestID, nil, CodeResourceExhausted, "MRPC guest request exceeds message limit")
		}
		return ffi.Result{Payload: encodeFFIResponse(ffiResponse{Version: FFIProtocol, Code: CodeResourceExhausted, Message: "MRPC response exceeds message limit"})}
	}
	if request.Operation == "accept" && response.Operation == "call" {
		// No guest can respond when the VM drops this handoff. The buffered
		// reply completes the caller unless it already canceled or closed.
		lease, id := request.Lease, response.RequestID
		result.Discard = sync.OnceFunc(func() {
			_ = b.respondProvider(lease, id, nil, CodeCanceled, "MRPC guest request was not delivered")
		})
	}
	return result
}

func (b *ffiSession) open(ctx context.Context, contract Contract, options BindOptions) (uint64, error) {
	if b.binder == nil {
		return 0, StatusError{Code: CodeUnimplemented, Message: "MRPC outbound binder is not configured"}
	}
	if err := b.reserveLease(); err != nil {
		return 0, err
	}
	reserved := true
	defer func() {
		if reserved {
			b.releaseLeaseReservation()
		} else {
			b.constructors.Done()
		}
	}()
	routes, err := b.binder.Bind(ctx, BindRequest{Contract: contract, Options: options})
	if err != nil {
		return 0, err
	}
	if routes == nil {
		return 0, StatusError{Code: CodeInternal, Message: "MRPC binder returned a nil route set"}
	}
	if err := ctx.Err(); err != nil {
		_ = routes.Shutdown(context.Background())
		return 0, statusError(err)
	}
	lease, err := b.commitLease(routes, nil)
	reserved = false
	if err != nil {
		_ = routes.Shutdown(context.Background())
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		_ = b.closeLease(context.Background(), lease)
		return 0, statusError(err)
	}
	return lease, nil
}

func (b *ffiSession) call(ctx context.Context, request ffiRequest) (retPayload []byte, retID uint64, retRelease func() error, retErr error) {
	var callID uint64
	observed := observation(ctx)
	if b.observer != nil {
		callID = b.nextCall.Add(1)
		observed = &callObservation{id: callID}
		ctx = context.WithValue(ctx, observationKey{}, observed)
	}
	started := observed.start()
	defer func() {
		if b.observer != nil {
			code, _ := CodeOf(retErr)
			b.observer(observed.event(CallEvent{
				Phase: "call", Side: "client", SessionID: b.sessionID, CallID: callID, ResultID: retID,
				Method: request.Method, Duration: time.Since(started), Code: code,
				RequestBytes: len(request.Payload), ResponseBytes: len(retPayload),
			}))
		}
	}()
	routes, err := b.lookupLease(request.Lease)
	if err != nil {
		return nil, 0, nil, err
	}
	work, _ := ctx.Value(ffiWorkKey{}).(*ffiWork)
	want := routes.replies[request.Method]
	if want > 0 {
		ctx, err = b.reserveReply(ctx, routes, work, want)
		if err != nil {
			return nil, 0, nil, err
		}
	}
	stage := observed.start()
	arguments, err := routes.schema.parseOwned(request.Payload)
	observed.add("decode", stage)
	if err != nil {
		return nil, 0, nil, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
	}
	call := Call{Method: request.Method, Receiver: request.Receiver, Encoded: arguments}
	invoke := UnaryInvoker(routes.Call)
	if len(b.interceptors) != 0 {
		if _, err := routes.Route(request.Method); err != nil {
			return nil, 0, nil, err
		}
		// An interceptor can outlive its lease while waiting to dispatch.
		invoke = func(ctx context.Context, call Call) (*Result, error) {
			current, err := b.lookupLease(request.Lease)
			if err != nil {
				return nil, err
			}
			return current.Call(ctx, call)
		}
	}
	for index := len(b.interceptors) - 1; index >= 0; index-- {
		interceptor := b.interceptors[index]
		if interceptor == nil {
			continue
		}
		next := invoke
		invoke = func(ctx context.Context, call Call) (*Result, error) {
			return interceptor(ctx, call, next)
		}
	}
	stage = observed.start()
	result, err := invoke(ctx, call)
	observed.add("handler", stage)
	if err != nil {
		return nil, 0, nil, err
	}
	if result == nil {
		return nil, 0, nil, StatusError{Code: CodeInternal, Message: "MRPC interceptor returned a nil result"}
	}
	transferred := false
	defer func() {
		if !transferred {
			_ = result.Discard(context.Background())
		}
	}()
	if request.Method.Final {
		for range valueReferences(result.Values, result.Encoded) {
			return nil, 0, nil, StatusError{Code: CodeProtocol, Message: "data method returned a resource"}
		}
	}
	stage = observed.start()
	encoded, err := routes.schema.payload(result.Values, result.Encoded)
	observed.add("encode", stage)
	if err != nil {
		return nil, 0, nil, StatusError{Code: CodeInternal, Message: err.Error()}
	}
	if len(encoded) > RawCapacity(b.limits.MaxMessageBytes-ffiResponseHeader) {
		return nil, 0, nil, errReplyCapacity
	}
	if !request.Method.Final {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.closed || b.leases[request.Lease] == nil {
			return nil, 0, nil, StatusError{Code: CodeUnavailable, Message: "MRPC FFI lease is closed"}
		}
		idBytes := (bits.Len64(b.nextResult+1) + 6) / 7
		if b.nextResult == ^uint64(0) || len(b.results)+b.decidingResults >= b.limits.MaxPendingResults ||
			len(encoded) > RawCapacity(b.limits.MaxMessageBytes-ffiResponseHeader-idBytes+1) ||
			len(encoded) > b.limits.MaxInFlightBytes-b.resultBytes-b.workBytes || !b.budget.acquire(len(encoded), 0) {
			return nil, 0, nil, StatusError{Code: CodeResourceExhausted, Message: "MRPC FFI pending result limit exceeded"}
		}
		b.nextResult++
		id := b.nextResult
		if b.observer != nil {
			decide := result.accept
			result.accept = func(accept bool) (err error) {
				observed := &callObservation{id: callID}
				started := observed.start()
				defer func() {
					observed.add("decision", started)
					code, _ := CodeOf(err)
					b.observer(observed.event(CallEvent{
						Phase: "decision", Side: "client", SessionID: b.sessionID, ResultID: id,
						Method: request.Method, Duration: time.Since(started), Code: code,
					}))
				}()
				if decide != nil {
					return decide(accept)
				}
				return nil
			}
		}
		b.results[id] = ffiPendingResult{lease: request.Lease, result: result, bytes: len(encoded)}
		b.resultBytes += len(encoded)
		transferred = true
		return encoded, id, func() error { _, err := b.decideResult(context.Background(), request.Lease, id, false); return err }, nil
	}
	if work != nil && want == 0 {
		size := ffiResponseHeader + rawPrefix(len(encoded)) + len(encoded)
		b.mu.Lock()
		ok := size <= b.limits.MaxInFlightBytes-b.workBytes-b.resultBytes && b.budget.acquire(size, 0)
		if ok {
			b.workBytes += size
			work.size += size
		}
		b.mu.Unlock()
		if !ok {
			return nil, 0, nil, errReplyCapacity
		}
	}
	if err := result.Accept(context.Background()); err != nil {
		return nil, 0, nil, err
	}
	return encoded, 0, result.release, nil
}

func (b *ffiSession) lookupLease(id uint64) (*RouteSet, error) {
	b.mu.Lock()
	routes := b.leases[id]
	closed := b.closed
	b.mu.Unlock()
	if closed || routes == nil {
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC FFI lease is closed"}
	}
	return routes, nil
}
