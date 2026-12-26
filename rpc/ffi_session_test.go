package rpc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/ffi"
)

func TestFFISessionRepeatedBindingCloseSharesOutcome(t *testing.T) {
	ctx := context.Background()
	wantErr := errors.New("provider cleanup failed")
	lease := &blockingBindingLease{started: make(chan struct{}), release: make(chan struct{}), err: wantErr}
	unblock := sync.OnceFunc(func() { close(lease.release) })
	method := Method{ID: "example::Service.Call", Service: "example::Service", Name: "Call", ContractHash: testContractHash}
	binder, err := NewLocalBinder(LocalBinderOptions{}, localBinderProvider{
		contract: testContract(method),
		bind:     func(context.Context, BindRequest) (ProviderLease, error) { return lease, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: binder})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unblock(); _ = session.Shutdown(ctx) })
	id, err := session.open(ctx, testContract(method), BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := session.beginBindingClose(id, false)
	<-lease.started
	second := session.beginBindingClose(id, false)
	unblock()
	for _, cleanup := range []*ffiLeaseCleanup{first, second} {
		if cleanup == nil {
			t.Fatal("retiring binding lost its pending cleanup")
		}
		<-cleanup.done
		if !errors.Is(cleanup.err, wantErr) {
			t.Fatalf("binding cleanup = %v", cleanup.err)
		}
	}
	if err := session.Shutdown(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("session cleanup = %v", err)
	}
}

func TestFFISessionOwnsLeaseAndCallsBoundRoute(t *testing.T) {
	method := Method{ID: "example.echo::Echo.Call", Service: "example.echo::Echo", Name: "Call", ContractHash: testContractHash, Final: true}
	provider := newTestProvider(t, method, func(_ context.Context, values []Value) ([]Value, error) { return values, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: binder})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	invoke := func(request ffiRequest) ffiResponse { return invokeFFI(context.Background(), t, session, request) }
	opened := invoke(ffiRequest{Operation: "open", Contract: Contract{Protocol: ContractProtocol, Methods: []Method{method}}})
	if opened.Code != "" || opened.Lease == 0 {
		t.Fatalf("open = %#v", opened)
	}
	values, _ := EncodeValues([]Value{{Type: "string", Data: "hello"}}, Limits{})
	called := invoke(ffiRequest{Operation: "call_data", Lease: opened.Lease, Method: method, Payload: values})
	decoded, err := DecodeValues(called.Payload, Limits{})
	if err != nil || len(decoded) != 1 || decoded[0].Data != "hello" {
		t.Fatalf("call = %#v, %v", called, err)
	}
	closed := invoke(ffiRequest{Operation: "close", Lease: opened.Lease})
	if closed.Code != "" {
		t.Fatalf("close = %#v", closed)
	}
	rejected := invoke(ffiRequest{Operation: "call_data", Lease: opened.Lease, Method: method, Payload: values})
	if rejected.Code != CodeUnavailable {
		t.Fatalf("closed call = %#v", rejected)
	}
}

func TestFFISessionRunsUnaryInterceptorsInDeclarationOrder(t *testing.T) {
	method := Method{ID: "example.intercept::Service.Call", Service: "example.intercept::Service", Name: "Call", ContractHash: testContractHash, Final: true}
	provider := newTestProvider(t, method, func(_ context.Context, values []Value) ([]Value, error) { return values, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	interceptor := func(name string) UnaryInterceptor {
		return func(ctx context.Context, call Call, next UnaryInvoker) (*Result, error) {
			order = append(order, name+":before")
			result, err := next(ctx, call)
			order = append(order, name+":after")
			return result, err
		}
	}
	session, err := newFFISession(sessionConfig{Binder: binder, Interceptors: []UnaryInterceptor{interceptor("first"), interceptor("second")}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	opened := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open", Contract: testContract(method)})
	payload, err := EncodeValues([]Value{{Type: "string", Data: "value"}}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	request := ffiRequest{Operation: "call_owned", Lease: opened.Lease, Method: method, Payload: payload}
	if response := invokeFFI(t.Context(), t, session, request); response.Code != CodeInvalidArgument {
		t.Fatalf("mismatched delivery = %#v", response)
	}
	request.Method.Final = false
	if response := invokeFFI(t.Context(), t, session, request); response.Code != CodeUnavailable {
		t.Fatalf("unbound method = %#v", response)
	}
	request.Operation, request.Method = "call_data", method
	response := invokeFFI(t.Context(), t, session, request)
	if response.Code != "" || response.RequestID != 0 {
		t.Fatalf("call response = %#v", response)
	}
	want := []string{"first:before", "second:before", "second:after", "first:after"}
	if len(order) != len(want) {
		t.Fatalf("interceptor order = %#v", order)
	}
	for index := range want {
		if order[index] != want[index] {
			t.Fatalf("interceptor order = %#v", order)
		}
	}
}

func TestFFIReplyGrantAcrossHostAndVM(t *testing.T) {
	ctx := t.Context()
	m := Method{ID: "lab::Stream.Read", Service: "lab::Stream", Name: "Read", ContractHash: testContractHash, Final: true}
	var calls, capacity int
	p, err := NewProvider(MethodBinding{Method: m, ReplyBytes: 4096, Invoke: func(ctx context.Context, args []Value) ([]Value, error) {
		calls++
		capacity = ReplyLimits(ctx).MaxMessageBytes
		return args, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	local, err := NewLocalBinder(LocalBinderOptions{}, p)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := NewBudget(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: local, Budget: budget})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	id, err := session.open(ctx, testContract(m), BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := EncodeValues(nil, Limits{})
	request := ffiRequest{Operation: "call_data", Lease: id, Method: m, Payload: payload}
	for _, room := range []int{0, ffiResponseHeader, ffiResponseHeader + 129, ffiResponseHeader + 130} {
		calls, capacity = 0, 0
		response := invokeFFI(ffi.WithReplyReservation(ctx, func(size int) int { return min(size, room) }), t, session, request)
		if room <= ffiResponseHeader {
			if response.Code != CodeResourceExhausted || calls != 0 {
				t.Fatalf("room %d: calls %d, status %v", room, calls, response.Code)
			}
		} else if response.Code != "" || calls != 1 || capacity != RawCapacity(room-ffiResponseHeader) {
			t.Fatalf("room %d: grant %d, calls %d, status %v", room, capacity, calls, response.Code)
		}
		if n, active := budget.Usage(); n != 0 || active != 0 {
			t.Fatalf("retained %d bytes and %d calls", n, active)
		}
	}
}

func TestFFISessionCloseLeaseReleasesAcceptedResources(t *testing.T) {
	open := Method{ID: "example/files::Files.Open", Service: "example/files::Files", Name: "Open", ContractHash: testContractHash}
	resource := &countedResource{}
	provider, err := NewProvider(MethodBinding{Method: open, Invoke: func(ctx context.Context, _ []Value) ([]Value, error) {
		value, exportErr := Export(ctx, resource, testResourceHash)
		return []Value{value}, exportErr
	}})
	if err != nil {
		t.Fatal(err)
	}
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: binder})
	if err != nil {
		t.Fatal(err)
	}
	contract := Contract{Protocol: ContractProtocol, Methods: []Method{open}}
	opened := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open", Contract: contract})
	empty, err := EncodeValues(nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	called := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "call_owned", Lease: opened.Lease, Method: open, Payload: empty})
	values, err := DecodeValues(called.Payload, Limits{})
	if err != nil || len(values) != 1 || values[0].Resource == nil {
		t.Fatalf("open resource = %#v, %v", called, err)
	}
	if reply := invokeFFI(t.Context(), t, session, ffiRequest{Operation: "accept_result", Lease: opened.Lease, RequestID: called.RequestID}); reply.Code != "" {
		t.Fatal(reply)
	}
	closed := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "close", Lease: opened.Lease})
	if closed.Code != "" || resource.closes.Load() != 1 {
		t.Fatalf("close = %#v, resource closes=%d", closed, resource.closes.Load())
	}
	if err := session.Close(); err != nil || resource.closes.Load() != 1 {
		t.Fatalf("session close = %v, resource closes=%d", err, resource.closes.Load())
	}
}

func TestFFISessionEnforcesSharedLeaseLimit(t *testing.T) {
	method := Method{ID: "example/capacity::Service.Call", Service: "example/capacity::Service", Name: "Call", ContractHash: testContractHash}
	provider := newTestProvider(t, method, func(context.Context, []Value) ([]Value, error) { return nil, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	var publications atomic.Int32
	session, err := newFFISession(sessionConfig{
		Binder: binder,
		Limits: Limits{MaxBindings: 1},
		PublishProvider: func(context.Context, Provider) (func() error, error) {
			publications.Add(1)
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	contract := Contract{Protocol: ContractProtocol, Methods: []Method{method}}
	opened := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open", Contract: contract})
	rejected := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open_provider", Contract: contract})
	if rejected.Code != CodeResourceExhausted || publications.Load() != 0 {
		t.Fatalf("provider over capacity = %#v, publications=%d", rejected, publications.Load())
	}
	if closed := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "close", Lease: opened.Lease}); closed.Code != "" {
		t.Fatalf("close = %#v", closed)
	}
	accepted := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open_provider", Contract: contract})
	if accepted.Code != "" || publications.Load() != 1 {
		t.Fatalf("provider after release = %#v, publications=%d", accepted, publications.Load())
	}
}

func TestFFISessionRequestTimeoutCancelsProviderCall(t *testing.T) {
	method := Method{ID: "example.slow::Slow.Wait", Service: "example.slow::Slow", Name: "Wait", ContractHash: testContractHash, Final: true}
	provider := newTestProvider(t, method, func(ctx context.Context, _ []Value) ([]Value, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: binder})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	contract := Contract{Protocol: ContractProtocol, Methods: []Method{method}}
	opened := invokeFFI(context.Background(), t, session, ffiRequest{Operation: "open", Contract: contract})
	payload, err := EncodeValues(nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	response := invokeFFI(context.Background(), t, session, ffiRequest{
		Operation: "call_data", Lease: opened.Lease, Method: method, Payload: payload, TimeoutNanos: int64(time.Millisecond),
	})
	if response.Code != CodeDeadlineExceeded {
		t.Fatalf("timed call = %#v", response)
	}
}

func TestFFIShutdownWaitsForRetiringBindings(t *testing.T) {
	for _, provider := range []bool{false, true} {
		name := "lease"
		if provider {
			name = "provider"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			method := Method{ID: "example::Service.Call", Service: "example::Service", Name: "Call", ContractHash: testContractHash}
			lease := &blockingBindingLease{started: make(chan struct{}), release: make(chan struct{})}
			defer close(lease.release)
			local, err := NewLocalBinder(LocalBinderOptions{}, localBinderProvider{contract: testContract(method), bind: func(context.Context, BindRequest) (ProviderLease, error) { return lease, nil }})
			if err != nil {
				t.Fatal(err)
			}
			session, err := newFFISession(sessionConfig{Binder: local, Limits: Limits{MaxBindings: 1}, PublishProvider: func(context.Context, Provider) (func() error, error) { return lease.Close, nil }})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := session.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})
			var id uint64
			if provider {
				id, err = session.openProvider(ctx, "service", testContract(method))
			} else {
				id, err = session.open(ctx, testContract(method), BindOptions{})
			}
			if err != nil {
				t.Fatal(err)
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if err := session.closeBinding(canceled, id, provider); !errors.Is(err, context.Canceled) {
				t.Fatalf("close = %v", err)
			}
			<-lease.started
			if err := session.reserveLease(); codeOf(err) != CodeResourceExhausted {
				t.Fatalf("retiring binding quota = %v", err)
			}
			if err := session.Shutdown(canceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("shutdown = %v", err)
			}
			select {
			case <-session.shutdownDone:
				t.Fatal("shutdown completed before resource cleanup")
			default:
			}
		})
	}
}

func TestFFIShutdownWaitsForCompletionDelivery(t *testing.T) {
	ctx := context.Background()
	method := Method{ID: "example::Service.Call", Service: "example::Service", Name: "Call", ContractHash: testContractHash}
	provider := newTestProvider(t, method, func(context.Context, []Value) ([]Value, error) { return nil, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newFFISession(sessionConfig{Binder: binder})
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	t.Cleanup(func() {
		if err := session.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	_, err = session.Start(ctx, ffi.Request{Route: FFIRoute, Payload: encodeFFIRequest(ffiRequest{Version: FFIProtocol, Operation: "open", Contract: testContract(method)})}, func(ffi.Result) { close(started); <-release })
	if err != nil {
		t.Fatal(err)
	}
	<-started
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := session.Shutdown(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown = %v", err)
	}
	select {
	case <-session.shutdownDone:
		t.Fatal("shutdown passed active completion")
	default:
	}
	if _, err := session.Start(ctx, ffi.Request{Route: FFIRoute}, func(ffi.Result) {}); err == nil || errors.Is(err, ffi.ErrRouteUnavailable) {
		t.Fatalf("start on closing session = %v", err)
	}
}

func TestHostSessionAdmissionAndControlReserve(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := Method{ID: "test::Service.Hold", Service: "test::Service", Name: "Hold", ContractHash: testContractHash, Final: true}
	entered := make(chan struct{}, 2)
	resume := make(chan struct{})
	p := newTestProvider(t, m, func(ctx context.Context, _ []Value) ([]Value, error) {
		entered <- struct{}{}
		select {
		case <-resume:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	budget, err := NewBudget(16384, 1)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHost(HostOptions{Limits: Limits{MaxPendingCalls: 1}, Budget: budget, Providers: []Provider{p}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	a, err := h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	open := func(s ffi.Session) uint64 {
		reply := invokeFFI(ctx, t, s.(*ffiSession), ffiRequest{Operation: "open", Contract: testContract(m)})
		if reply.Lease == 0 {
			t.Fatal(reply)
		}
		return reply.Lease
	}
	first, second, other := open(a), open(a), open(b)
	done := make(chan ffi.Result, 1)
	_, err = a.(ffi.ImportSession).StartImport(ctx, ffi.Invocation{Import: ffi.Import{Route: FFIRoute, Name: m.ID, ContractHash: m.ContractHash, Ownership: "data"}, Lease: first, Payload: []byte{0}}, func(r ffi.Result) { done <- r })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, tc := range []struct {
		s     ffi.Session
		lease uint64
	}{{a, second}, {b, other}} {
		reply := invokeFFI(ctx, t, tc.s.(*ffiSession), ffiRequest{Operation: "call_data", Method: m, Lease: tc.lease, Payload: []byte{0}})
		if reply.Code != CodeResourceExhausted {
			t.Fatalf("saturated host: %v", reply)
		}
	}
	if reply := invokeFFI(ctx, t, a.(*ffiSession), ffiRequest{Operation: "close", Lease: second}); reply.Code != "" {
		t.Fatal(reply)
	}
	close(resume)
	select {
	case r := <-done:
		reply, err := decodeFFIResponse(r.Payload)
		if err != nil || reply.Code != "" {
			t.Fatal(reply, err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if bytes, calls := budget.Usage(); bytes != 0 || calls != 0 {
		t.Fatalf("budget still holds %d bytes, %d calls", bytes, calls)
	}
}

func TestHostCallObservationAcrossSessions(t *testing.T) {
	ctx := t.Context()
	m := Method{ID: "test::Service.Get", Service: "test::Service", Name: "Get", ContractHash: testContractHash}
	dataMethod := Method{ID: "test::Service.Read", Service: m.Service, Name: "Read", ContractHash: testContractHash, Final: true}
	handler := func(context.Context, []Value) ([]Value, error) { return nil, nil }
	p, err := NewProvider(MethodBinding{Method: m, Invoke: handler}, MethodBinding{Method: dataMethod, Invoke: handler})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan CallEvent, 8)
	h, err := NewHost(HostOptions{Providers: []Provider{p}, Observer: func(e CallEvent) { events <- e }})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	sessions := map[uint64]bool{}
	for range 2 {
		session, err := h.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s := session.(*ffiSession)
		lease := invokeFFI(ctx, t, s, ffiRequest{Operation: "open", Contract: testContract(m, dataMethod)}).Lease
		request := ffiRequest{Operation: "call_data", Lease: lease, Method: dataMethod, Payload: []byte{0}}
		if reply := invokeFFI(ctx, t, s, request); reply.Code != "" {
			t.Fatal(reply)
		}
		data := <-events
		if data.CallID == 0 || data.SessionID == 0 || sessions[data.SessionID] {
			t.Fatal(data)
		}
		sessions[data.SessionID] = true
		request.Operation, request.Method = "call_owned", m
		owned := invokeFFI(ctx, t, s, request)
		if owned.Code != "" || owned.RequestID == 0 {
			t.Fatal(owned)
		}
		call := <-events
		if reply := invokeFFI(ctx, t, s, ffiRequest{Operation: "discard_result", Lease: lease, RequestID: owned.RequestID}); reply.Code != "" {
			t.Fatal(reply)
		}
		decision := <-events
		if call.SessionID != data.SessionID || decision.SessionID != data.SessionID || call.CallID == 0 || call.CallID == data.CallID || decision.CallID != call.CallID || decision.ResultID != owned.RequestID || decision.Phase != "decision" {
			t.Fatalf("missing correlation: %+v %+v", call, decision)
		}
	}
}
