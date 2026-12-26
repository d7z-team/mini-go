package rpc

import (
	"context"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/ffi"
)

func TestFFIResourceReplyOwnership(t *testing.T) {
	for _, transport := range []string{"bytes", "import"} {
		for _, remote := range []bool{false, true} {
			for _, disposition := range []string{"consume", "discard", "shutdown"} {
				name := "local"
				if remote {
					name = "remote"
				}
				name = transport + "/" + name + "/" + disposition
				t.Run(name, func(t *testing.T) {
					ctx := context.Background()
					method := Method{ID: "example::Files.Open", Service: "example::Files", Name: "Open", ContractHash: testContractHash}
					resource := &countedResource{}
					provider := newTestProvider(t, method, func(ctx context.Context, _ []Value) ([]Value, error) {
						value, err := Export(ctx, resource, testResourceHash)
						return []Value{value}, err
					})
					local, err := NewLocalBinder(LocalBinderOptions{}, provider)
					if err != nil {
						t.Fatal(err)
					}
					var binder Binder = local
					if remote {
						binder, _ = openEndpointPair(t, nil, local, EndpointOptions{})
					}
					session, err := newFFISession(sessionConfig{Binder: binder})
					if err != nil {
						t.Fatal(err)
					}
					defer session.Shutdown(ctx)
					id, err := session.open(ctx, testContract(method), BindOptions{})
					if err != nil {
						t.Fatal(err)
					}
					payload, err := EncodeValues(nil, Limits{})
					if err != nil {
						t.Fatal(err)
					}
					replies := make(chan ffi.Result, 1)
					complete := func(reply ffi.Result) { replies <- reply }
					var call ffi.Call
					if transport == "import" {
						call, err = session.StartImport(ctx, ffi.Invocation{
							Import: ffi.Import{Route: FFIRoute, Name: method.ID, ContractHash: method.ContractHash, Ownership: "owned"},
							Lease:  id, Payload: payload,
						}, complete)
					} else {
						request := ffiRequest{Version: FFIProtocol, Operation: "call_owned", Lease: id, Method: method, Payload: payload}
						call, err = session.Start(ctx, ffi.Request{Route: FFIRoute, Payload: encodeFFIRequest(request)}, complete)
					}
					if err != nil {
						t.Fatal(err)
					}
					result := <-replies
					call.Cancel()
					response, err := decodeFFIResponse(result.Payload)
					if err != nil || response.Code != "" || response.RequestID == 0 || result.Discard == nil {
						t.Fatalf("call = %#v, %v", response, err)
					}
					if disposition == "shutdown" {
						discarded := make(chan struct{})
						go func() { result.Discard(); close(discarded) }()
						if err := session.Shutdown(ctx); err != nil {
							t.Fatal(err)
						}
						<-discarded
					} else if disposition == "discard" {
						result.Discard()
						result.Discard()
						session.workers.Wait()
					} else {
						accepted := invokeFFI(ctx, t, session, ffiRequest{Operation: "accept_result", Lease: id, RequestID: response.RequestID})
						if accepted.Code != "" {
							t.Fatalf("accept: %+v", accepted)
						}
						if resource.closes.Load() != 0 {
							t.Fatal("consumed result lost its resource")
						}
						values, err := DecodeValues(response.Payload, Limits{})
						if err != nil {
							t.Fatal(err)
						}
						if err := session.leases[id].Drop(ctx, *values[0].Resource); err != nil {
							t.Fatal(err)
						}
					}
					if resource.closes.Load() != 1 {
						t.Fatalf("resource closes = %d", resource.closes.Load())
					}
					if err := session.Shutdown(ctx); err != nil {
						t.Fatal(err)
					}
					if resource.closes.Load() != 1 {
						t.Fatal("shutdown closed the resource twice")
					}
					if len(session.results) != 0 || session.decidingResults != 0 || session.resultBytes != 0 {
						t.Fatalf("pending after shutdown: %d results, %d decisions, %d bytes", len(session.results), session.decidingResults, session.resultBytes)
					}
				})
			}
		}
	}
}

func TestFFIPendingResultsHaveBoundedLeaseOwnership(t *testing.T) {
	for name, limits := range map[string]Limits{"count": {MaxPendingResults: 1}, "bytes": {}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			method := Method{ID: "example::Service.Call", Service: "example::Service", Name: "Call", ContractHash: testContractHash}
			data := Method{ID: "example::Service.Read", Service: method.Service, Name: "Read", ContractHash: testContractHash, Final: true}
			handler := func(context.Context, []Value) ([]Value, error) { return nil, nil }
			provider, err := NewProvider(MethodBinding{Method: method, Invoke: handler}, MethodBinding{Method: data, Invoke: handler})
			if err != nil {
				t.Fatal(err)
			}
			binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
			if err != nil {
				t.Fatal(err)
			}
			session, err := newFFISession(sessionConfig{Binder: binder, Limits: limits})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			first, err := session.open(ctx, testContract(method, data), BindOptions{})
			if err != nil {
				t.Fatal(err)
			}
			second, err := session.open(ctx, testContract(method), BindOptions{})
			if err != nil {
				t.Fatal(err)
			}
			payload, err := EncodeValues(nil, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			request := ffiRequest{Operation: "call_owned", Lease: first, Method: method, Payload: payload}
			if name == "bytes" {
				request.Version = FFIProtocol
				session.limits.MaxInFlightBytes = len(FFIRoute) + len(encodeFFIRequest(request)) + len(payload)
			}
			result := invokeFFI(ctx, t, session, request)
			if result.Code != "" || result.RequestID == 0 {
				t.Fatalf("call: %+v", result)
			}
			if full := invokeFFI(ctx, t, session, request); full.Code != CodeResourceExhausted {
				t.Fatalf("pending limit: %+v", full)
			}
			if name == "count" {
				final := invokeFFI(ctx, t, session, ffiRequest{Operation: "call_data", Lease: first, Method: data, Payload: payload})
				if final.Code != "" || final.RequestID != 0 {
					t.Fatalf("data call with full pending queue: %+v", final)
				}
			}
			foreign := invokeFFI(ctx, t, session, ffiRequest{Operation: "discard_result", Lease: second, RequestID: result.RequestID})
			if foreign.Code != CodeInvalidArgument {
				t.Fatalf("foreign result: %+v", foreign)
			}
			if err := session.closeLease(ctx, first); err != nil {
				t.Fatal(err)
			}
			request.Lease = second
			result = invokeFFI(ctx, t, session, request)
			if result.Code != "" {
				t.Fatalf("closed binding retained result capacity: %+v", result)
			}
			for range 2 {
				if response := invokeFFI(ctx, t, session, ffiRequest{Operation: "discard_result", Lease: second, RequestID: result.RequestID}); response.Code != "" {
					t.Fatalf("discard: %+v", response)
				}
			}
		})
	}
}

func TestFFIDiscardedOpenReleasesCommittedLease(t *testing.T) {
	for _, operation := range []string{"open", "open_provider"} {
		t.Run(operation, func(t *testing.T) {
			method := Method{ID: "example::Service.Call", Service: "example::Service", Name: "Call", ContractHash: testContractHash}
			lease := &notifyingProviderLease{done: make(chan struct{})}
			provider := localBinderProvider{contract: testContract(method), bind: func(context.Context, BindRequest) (ProviderLease, error) { return lease, nil }}
			binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
			if err != nil {
				t.Fatal(err)
			}
			session, err := newFFISession(sessionConfig{Binder: binder, PublishProvider: func(context.Context, Provider) (func() error, error) { return lease.Close, nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Shutdown(context.Background())
			request := ffiRequest{Version: FFIProtocol, Operation: operation, Contract: testContract(method)}
			resultCh := make(chan ffi.Result, 1)
			call, err := session.Start(context.Background(), ffi.Request{Route: FFIRoute, Payload: encodeFFIRequest(request)}, func(result ffi.Result) { resultCh <- result })
			if err != nil {
				t.Fatal(err)
			}
			result := <-resultCh
			call.Cancel()
			response, err := decodeFFIResponse(result.Payload)
			if err != nil || response.Code != "" || response.Lease == 0 || result.Discard == nil {
				t.Fatalf("open = %#v, %v", response, err)
			}
			result.Discard()
			result.Discard()
			select {
			case <-lease.done:
			case <-time.After(time.Second):
				t.Fatal("discarded response retained its committed lease")
			}
			if err := session.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if lease.closes.Load() != 1 || session.reservations != 0 || len(session.leases) != 0 || len(session.providers) != 0 {
				t.Fatal("discard and shutdown did not release binding exactly once")
			}
		})
	}
}
