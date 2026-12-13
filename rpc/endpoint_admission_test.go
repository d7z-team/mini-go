package rpc

import (
	"context"
	"testing"
	"time"
)

func TestEndpointDispatchOrdersAdmissionCreditAndOutcome(t *testing.T) {
	method := Method{ID: "example::Service.Value", Service: "example::Service", Name: "Value", ContractHash: testContractHash}
	provider := newTestProvider(t, method, func(context.Context, []Value) ([]Value, error) { return nil, nil })
	binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	conn, peer := newTestMessagePipe()
	endpoint, err := OpenEndpoint(conn, EndpointServices{Binder: binder}, EndpointOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = endpoint.Shutdown(context.Background())
		_ = peer.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	// Read the local HELLO; this unit drives admitted dispatch directly.
	hello, err := peer.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fragment, err := decodeEndpointFragment(hello, endpoint.limits)
	if err != nil {
		t.Fatal(err)
	}
	contract := testContract(method)
	endpoint.mu.Lock()
	endpoint.peerCredit = endpoint.limits.MaxInFlightBytes / 2
	endpoint.mu.Unlock()
	arguments, err := EncodeValues(nil, endpoint.limits)
	if err != nil {
		t.Fatal(err)
	}
	requests := []endpointFrame{
		{Kind: "bind", ID: 1, Contract: &contract},
		{Kind: "call", ID: 2, Binding: 1, Call: &wireCall{Arguments: arguments}},
		{Kind: "decision", ID: 2, TargetID: 2, Binding: 1},
		{Kind: "close", ID: 3, Binding: 1},
	}
	var assembly endpointAssembly
	previous := fragment.messageID
	for _, request := range requests {
		work, stop := context.WithCancel(ctx)
		endpoint.mu.Lock()
		control := endpointControlFrame(request.Kind)
		endpoint.active[request.ID] = endpointActive{cancel: stop, control: control, binding: request.Binding}
		if control {
			endpoint.activeControls++
		} else {
			endpoint.activeData++
		}
		if request.Kind == "bind" {
			endpoint.inboundReservations++
		} else if request.Kind == "call" {
			endpoint.resultReservations++
		}
		request.receipt = &endpointReceipt{owner: endpoint, bytes: 1}
		endpoint.receipts[request.receipt] = struct{}{}
		endpoint.receivedBytes++
		endpoint.inboundOperations[request.ID] = time.Now().Add(time.Minute)
		endpoint.dispatchWG.Add(1)
		endpoint.mu.Unlock()
		go endpoint.dispatch(work, request, stop)
		outcome := "done"
		if request.Kind == "call" {
			outcome = "offer"
		}
		for _, kind := range []string{"accepted", "credit", outcome} {
			var message []byte
			for message == nil {
				data, err := peer.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				fragment, err := decodeEndpointFragment(data, endpoint.limits)
				if err != nil {
					t.Fatal(err)
				}
				message, err = assembly.append(fragment, &previous)
				if err != nil {
					t.Fatal(err)
				}
			}
			frame, err := decodeEndpointFrame(message, endpoint.limits)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "credit" {
				if frame.Kind != kind || frame.Binding != 1 || frame.Reply {
					t.Fatalf("receive credit = %#v", frame)
				}
				if request.Kind == "decision" {
					endpoint.mu.Lock()
					_, retained := endpoint.results[request.TargetID]
					endpoint.mu.Unlock()
					if retained {
						t.Fatal("decision returned receive credit before releasing result capacity")
					}
				}
				continue
			}
			if frame.Kind != kind || frame.TargetID != request.ID || frame.Code != "" {
				t.Fatalf("dispatch reply = %#v, want %s for operation %d", frame, kind, request.ID)
			}
		}
		endpoint.mu.Lock()
		received := endpoint.receivedBytes
		endpoint.mu.Unlock()
		if received != 0 {
			t.Fatalf("dispatch retained %d receive bytes", received)
		}
	}
}
