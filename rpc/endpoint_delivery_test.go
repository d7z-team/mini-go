package rpc

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEndpointFinalCompletesProxyDecisionBeforeDelivery(t *testing.T) {
	method := Method{ID: "delivery::Service.Value", Service: "delivery::Service", Name: "Value", ContractHash: testContractHash, Final: true}
	provider := &delayedCallProvider{method: method, started: make(chan struct{}), release: make(chan struct{}), decision: make(chan bool, 1)}
	close(provider.release)
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, server := openEndpointPair(t, nil, binder, EndpointOptions{})
	routes, err := client.Bind(t.Context(), testBindRequest(method))
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Abort()
	result, err := routes.Call(t.Context(), Call{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case accept := <-provider.decision:
		if !accept {
			t.Fatal("final provider decision discarded")
		}
	default:
		t.Fatal("result arrived before provider decision")
	}
	if err := result.Accept(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	retained := len(server.results)
	bytes := server.resultBytes
	server.mu.Unlock()
	if retained != 0 || bytes != 0 {
		t.Fatalf("final delivery retained %d results / %d bytes", retained, bytes)
	}
}

func TestEndpointFinalRejectsResourceResultAndReleasesIt(t *testing.T) {
	method := Method{ID: "delivery::Service.Value", Service: "delivery::Service", Name: "Value", ContractHash: testContractHash, Final: true}
	resource := &countedResource{}
	provider := newTestProvider(t, method, func(ctx context.Context, args []Value) ([]Value, error) {
		value, err := Export(ctx, resource, testResourceHash)
		if len(args) == 0 {
			return nil, err
		}
		return []Value{value}, err
	})
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, _ := openEndpointPair(t, nil, binder, EndpointOptions{})
	routes, err := client.Bind(t.Context(), testBindRequest(method))
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Abort()
	for i, args := range [][]Value{nil, {{Type: "bool", Data: true}}} {
		if _, err := routes.Call(t.Context(), Call{Method: method, Arguments: args}); codeOf(err) != CodeFailedPrecondition {
			t.Fatalf("final call with exported resource: %v", err)
		}
		if got := resource.closes.Load(); int(got) != i+1 {
			t.Fatalf("resource closed %d times after %d calls", got, i+1)
		}
	}
}

func TestEndpointDiscardsUndecodableOffer(t *testing.T) {
	method := Method{ID: "delivery::Service.Value", Service: "delivery::Service", Name: "Value", ContractHash: testContractHash}
	provider := newTestProvider(t, method, func(context.Context, []Value) ([]Value, error) {
		return []Value{{Type: "string", Data: "value"}}, nil
	})
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, server := openEndpointPair(t, nil, binder, EndpointOptions{})
	request := testBindRequest(method)
	request.Contract.ValueTypes = []string{"string"}
	routes, err := client.Bind(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Abort()
	// Simulate a peer encoding a reply with a different vocabulary.
	routes.schema = testRouteSchema(t)
	if _, err := routes.Call(t.Context(), Call{Method: method}); codeOf(err) != CodeProtocol {
		t.Fatalf("mismatched type table: %v", err)
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.results) != 0 || server.resultBytes != 0 {
		t.Fatalf("retained %d offers / %d bytes", len(server.results), server.resultBytes)
	}
}

func TestEndpointMetadataAndSchemaDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	method := Method{ID: "metadata::Service.Echo", Service: "metadata::Service", Name: "Echo", ContractHash: testContractHash, Final: true}
	provider := newTestProvider(t, method, func(ctx context.Context, values []Value) ([]Value, error) {
		if got := RequestMetadata(ctx); !reflect.DeepEqual(got, Metadata{"trace-id": "original"}) {
			return nil, StatusError{Code: CodeInvalidArgument, Message: "wrong request metadata"}
		}
		if err := SetResponseMetadata(ctx, Metadata{"server": "worker"}, Metadata{"completed": "yes"}); err != nil {
			return nil, err
		}
		if len(values) == 1 && values[0].Type == "int64" && values[0].Data == int64(-1) {
			return nil, StatusError{Code: CodePermissionDenied, Message: "denied", Metadata: Metadata{"server": "status"}}
		}
		return values, nil
	})
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan CallEvent, 2)
	backend, worker := openEndpointPair(t, nil, binder, EndpointOptions{})
	client, server := openEndpointPair(t, nil, backend, EndpointOptions{Observer: func(event CallEvent) { events <- event }})
	client.options.Observer = server.options.Observer
	request := testBindRequest(method)
	request.Contract.ValueTypes = []string{"int64", "[]int64"}
	routes, err := client.Bind(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Abort()
	metadata := Metadata{"trace-id": "original"}
	ctx = WithMetadata(ctx, metadata)
	metadata["trace-id"] = "changed"
	local, err := binder.Bind(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Abort()
	localResult, err := local.Call(ctx, Call{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if localResult.Metadata["server"] != "worker" {
		t.Fatalf("local metadata = %v", localResult.Metadata)
	}
	if err := localResult.Accept(ctx); err != nil {
		t.Fatal(err)
	}
	values := []Value{{Type: "[]int64", Data: []Value{{Type: "int64", Data: int64(42)}}}}
	result, err := routes.Call(ctx, Call{Method: method, Arguments: values})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Values, values) || result.Metadata["server"] != "worker" || result.Trailers["completed"] != "yes" {
		t.Fatalf("delivery = %#v / %v / %v", result.Values, result.Metadata, result.Trailers)
	}
	if err := result.Accept(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case event := <-events:
			if event.Phase != "call" || event.Stages.Encode <= 0 || event.Stages.Decode <= 0 || event.Stages.Queue <= 0 || event.Stages.Write <= 0 || event.SentBytes <= 0 {
				t.Fatalf("missing phase measurements: %#v", event)
			}
			if event.Side == "client" && event.Stages.Wait <= 0 || event.Side == "server" && event.Stages.Handler <= 0 {
				t.Fatalf("missing execution measurement: %#v", event)
			}
			if event.Method != method || event.Code != "" || event.RequestBytes == 0 || event.ResponseBytes == 0 {
				t.Fatalf("observation = %+v", event)
			}
		case <-time.After(time.Second):
			t.Fatal("missing invocation observation")
		}
	}
	for _, owner := range []*RouteSet{local, routes} {
		_, err = owner.Call(ctx, Call{Method: method, Arguments: []Value{{Type: "int64", Data: int64(-1)}}})
		var status StatusError
		if !errors.As(err, &status) || status.Code != CodePermissionDenied || status.Metadata["server"] != "status" || status.Trailers["completed"] != "yes" {
			t.Fatalf("error metadata = %#v / %v", status, err)
		}
	}
	for range 2 {
		select {
		case event := <-events:
			if event.Code != CodePermissionDenied {
				t.Fatalf("error observation = %+v", event)
			}
		case <-time.After(time.Second):
			t.Fatal("missing failed invocation observation")
		}
	}
	// The relay owns its downstream lease even when the caller disconnects.
	if err := client.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := server.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if len(worker.inbound) != 0 {
		t.Fatalf("relay retained %d downstream bindings", len(worker.inbound))
	}
}

func TestEndpointDrainWaitsForAdmittedCall(t *testing.T) {
	method := Method{ID: "drain::Service.Call", Service: "drain::Service", Name: "Call", ContractHash: testContractHash, Final: true}
	started, release := make(chan struct{}), make(chan struct{})
	provider := newTestProvider(t, method, func(context.Context, []Value) ([]Value, error) { close(started); <-release; return nil, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, server := openEndpointPair(t, nil, binder, EndpointOptions{})
	routes, err := client.Bind(t.Context(), testBindRequest(method))
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Abort()
	called := make(chan error, 1)
	go func() {
		result, err := routes.Call(t.Context(), Call{Method: method})
		if err == nil {
			err = result.Accept(t.Context())
		}
		called <- err
	}()
	<-started
	if err := server.BeginDrain(); err != nil {
		t.Fatal(err)
	}
	drained := make(chan error, 1)
	go func() { drained <- server.Drain(t.Context()) }()
	if _, err := routes.Call(t.Context(), Call{Method: method}); codeOf(err) != CodeUnavailable {
		t.Fatalf("call during drain = %v", err)
	}
	select {
	case err := <-drained:
		t.Fatalf("drain passed an active call: %v", err)
	default:
	}
	close(release)
	if err := <-called; err != nil {
		t.Fatal(err)
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
}

func TestEndpointSharedHandlerAdmissionRecovers(t *testing.T) {
	method := Method{ID: "budget::Service.Call", Service: "budget::Service", Name: "Call", ContractHash: testContractHash, Final: true}
	started, unblock := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	binder, err := NewLocalBinder(LocalBinderOptions{}, newTestProvider(t, method, func(_ context.Context, values []Value) ([]Value, error) {
		if len(values) != 0 {
			close(started)
			<-unblock
		}
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	budget, err := NewBudget(1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	first, firstServer := openEndpointPair(t, nil, binder, EndpointOptions{Budget: budget})
	second, secondServer := openEndpointPair(t, nil, binder, EndpointOptions{Budget: budget})
	firstRoutes, err := first.Bind(t.Context(), testBindRequest(method))
	if err != nil {
		t.Fatal(err)
	}
	secondRoutes, err := second.Bind(t.Context(), testBindRequest(method))
	if err != nil {
		t.Fatal(err)
	}
	called := make(chan error, 1)
	go func() {
		_, err := firstRoutes.Call(t.Context(), Call{Method: method, Arguments: []Value{{Type: "bool", Data: true}}})
		called <- err
	}()
	<-started
	if _, err := secondRoutes.Call(t.Context(), Call{Method: method}); codeOf(err) != CodeResourceExhausted {
		t.Fatalf("shared admission = %v", err)
	}
	if _, err := second.request(t.Context(), endpointFrame{Kind: "renew", Values: encodeLeaseTargetList(nil)}); err != nil {
		t.Fatalf("shared handler saturation blocked control progress: %v", err)
	}
	release()
	if err := <-called; err != nil {
		t.Fatal(err)
	}
	if err := first.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := firstServer.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := secondRoutes.Call(t.Context(), Call{Method: method}); err != nil {
		t.Fatalf("shared handler capacity did not recover: %v", err)
	}
	if err := second.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := secondServer.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if bytes, calls := budget.Usage(); bytes != 0 || calls != 0 {
		t.Fatalf("shared budget retained bytes=%d calls=%d", bytes, calls)
	}
}

func FuzzEndpointDeliveryCleanup(f *testing.F) {
	f.Add([]byte{0, 1, 1, 2, 3, 0})
	f.Add([]byte{1, 1, 1, 3, 2})
	f.Fuzz(func(t *testing.T, operations []byte) {
		if len(operations) > 24 {
			t.Skip()
		}
		method := Method{ID: "chaos::Service.Call", Service: "chaos::Service", Name: "Call", ContractHash: testContractHash}
		finalMethod := method
		finalMethod.ID, finalMethod.Name, finalMethod.Final = "chaos::Service.Final", "Final", true
		budget, err := NewBudget(1<<20, 4)
		if err != nil {
			t.Fatal(err)
		}
		handler := func(context.Context, []Value) ([]Value, error) { return []Value{{Type: "string", Data: "value"}}, nil }
		provider, err := NewProvider(MethodBinding{Method: method, Invoke: handler}, MethodBinding{Method: finalMethod, ReplyBytes: 4096, Invoke: handler})
		if err != nil {
			t.Fatal(err)
		}
		binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
		if err != nil {
			t.Fatal(err)
		}
		client, server := openEndpointPair(t, nil, binder, EndpointOptions{Limits: Limits{MaxMessageBytes: 4096, MaxInFlightBytes: 16384, MaxPendingResults: 2}, Budget: budget})
		request := testBindRequest(method)
		request.Contract.Methods = append(request.Contract.Methods, finalMethod)
		routes, err := client.Bind(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		var results []*Result
		for _, operation := range operations {
			switch operation % 4 {
			case 0, 1:
				selected := method
				if operation%4 == 0 {
					selected = finalMethod
				}
				result, err := routes.Call(t.Context(), Call{Method: selected})
				if err != nil {
					if codeOf(err) != CodeResourceExhausted {
						t.Fatal(err)
					}
					continue
				}
				results = append(results, result)
			case 2, 3:
				if len(results) == 0 {
					continue
				}
				result := results[0]
				results = results[1:]
				if operation%4 == 2 {
					err = result.Accept(t.Context())
				} else {
					err = result.Discard(t.Context())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := client.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := server.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if bytes, calls := budget.Usage(); bytes != 0 || calls != 0 {
			t.Fatalf("cleanup retained bytes=%d calls=%d", bytes, calls)
		}
	})
}

func TestCallMetadataRejectedBeforeDispatch(t *testing.T) {
	ctx := t.Context()
	m := Method{ID: "lab::Service.Get", Service: "lab::Service", Name: "Get", ContractHash: testContractHash, Final: true}
	var calls atomic.Int32
	p := newTestProvider(t, m, func(ctx context.Context, _ []Value) ([]Value, error) {
		calls.Add(1)
		return nil, nil
	})
	local, err := NewLocalBinder(LocalBinderOptions{}, p)
	if err != nil {
		t.Fatal(err)
	}
	remote, _ := openEndpointPair(t, nil, local, EndpointOptions{})
	for _, binder := range []Binder{local, remote} {
		first, err := binder.Bind(ctx, testBindRequest(m))
		if err != nil {
			t.Fatal(err)
		}
		defer first.Abort()
		other, err := binder.Bind(ctx, testBindRequest(m))
		if err != nil {
			t.Fatal(err)
		}
		defer other.Abort()
		before := calls.Load()
		for _, tc := range []struct {
			route   *RouteSet
			headers Metadata
			code    Code
		}{
			{first, Metadata{"trace-id": "x"}, ""},
			{first, Metadata{"Trace-ID": "x"}, CodeInvalidArgument},
			{first, Metadata{"trace-id": strings.Repeat("无", 5500)}, CodeResourceExhausted},
			{other, Metadata{"trace-id": "y"}, ""},
			{first, Metadata{"trace-id": "z"}, ""},
		} {
			result, err := tc.route.Call(WithMetadata(ctx, tc.headers), Call{Method: m})
			if code, _ := CodeOf(err); code != tc.code {
				t.Fatalf("%T: got %v want %v", binder, err, tc.code)
			}
			if result != nil {
				if err := result.Accept(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
		if calls.Load()-before != 3 {
			t.Fatal("invalid metadata reached handler")
		}
	}
}

func TestRawCapacityMatchesEncoder(t *testing.T) {
	for _, size := range []int{0, 1, 126, 127, 128, 129, 16382, 16383, 16384, 16385} {
		var w wireEncoder
		w.Raw(make([]byte, size))
		n := len(w.data)
		if replySize(0, size, n+1) != n || RawCapacity(n) != size || size > 0 && RawCapacity(n-1) != size-1 {
			t.Fatalf("raw encoding of %d uses %d", size, n)
		}
	}
}
