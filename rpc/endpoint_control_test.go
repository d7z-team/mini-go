package rpc

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

func TestEndpointShutdownWhileWaitingForCredit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget, err := NewBudget(1<<20, 2)
		if err != nil {
			t.Fatal(err)
		}
		conn, peer := newTestMessagePipe()
		defer peer.Close()
		endpoint, err := OpenEndpoint(conn, EndpointServices{}, EndpointOptions{Budget: budget})
		if err != nil {
			t.Fatal(err)
		}
		// Withhold peer credit so the writer parks with a data reply.
		reply := endpointFrame{Kind: "done", Reply: true, Origin: endpoint.origin, TargetID: 1, Values: []byte{0}}
		if err := endpoint.write(reply); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := endpoint.write(endpointFrame{Kind: "cancel", Origin: endpoint.origin, TargetID: 1}); err != nil {
			t.Fatal(err)
		}
		if err := endpoint.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n, active := budget.Usage(); n != 0 || active != 0 {
			t.Fatalf("writer retained %d bytes and %d calls", n, active)
		}
	})
}

type controlInterleaveConn struct {
	MessageConn
	limits Limits
	resume chan struct{}

	// The single writer records IDs, never the borrowed fragment buffer.
	calls     []uint64
	fragments []uint64
}

func (c *controlInterleaveConn) Write(ctx context.Context, data []byte) error {
	fragment, err := decodeEndpointFragment(data, c.limits)
	if err != nil {
		return err
	}
	if err := c.MessageConn.Write(ctx, data); err != nil {
		return err
	}
	if fragment.messageID != 0 && fragment.offset == 0 {
		header, _, err := decodeEndpointPrefix(fragment.data, c.limits.MaxMessageBytes)
		if err != nil {
			return err
		}
		if header.Kind == "call" {
			c.calls = append(c.calls, fragment.messageID)
		}
	}
	if len(c.calls) == 0 {
		return nil
	}
	c.fragments = append(c.fragments, fragment.messageID)
	if len(c.fragments) == 1 {
		select {
		case <-c.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestEndpointControlInterleavesLargeRequestFragments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		method := Method{ID: "example::Service.Echo", Service: "example::Service", Name: "Echo", ContractHash: testContractHash}
		provider := newTestProvider(t, method, func(_ context.Context, arguments []Value) ([]Value, error) {
			return arguments, nil
		})
		binder, err := NewLocalBinder(LocalBinderOptions{}, provider)
		if err != nil {
			t.Fatal(err)
		}
		limits := normalizeLimits(Limits{MaxFrameBytes: 256})
		a, b := newTestMessagePipe()
		conn := &controlInterleaveConn{MessageConn: a, limits: limits, resume: make(chan struct{})}
		client, err := OpenEndpoint(conn, EndpointServices{}, EndpointOptions{Limits: limits})
		if err != nil {
			t.Fatal(err)
		}
		server, err := OpenEndpoint(b, EndpointServices{Binder: binder}, EndpointOptions{Limits: limits})
		if err != nil {
			_ = client.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = client.Close()
			_ = server.Close()
			_ = client.Shutdown(context.Background())
			_ = server.Shutdown(context.Background())
		})
		routes, err := client.Bind(t.Context(), testBindRequest(method))
		if err != nil {
			t.Fatal(err)
		}
		called := make(chan error, 2)
		echo := func(value string) {
			result, err := routes.Call(t.Context(), Call{Method: method, Arguments: []Value{{Type: "string", Data: value}}})
			if err == nil {
				if len(result.Values) != 1 || result.Values[0].Data != value {
					t.Errorf("echo changed the %d-byte payload", len(value))
				}
				err = result.Accept(t.Context())
			}
			called <- err
		}
		go echo(strings.Repeat("fragment", 4096))
		synctest.Wait()
		if len(conn.calls) == 0 {
			t.Fatal("large call did not reach the transport")
		}
		// Hold the writer after the first fragment until the small CALL is queued.
		go echo("small")
		synctest.Wait()
		if len(client.requestWrites) == 0 {
			t.Fatal("small call did not reach the write queue")
		}
		// The completed BIND operation is a valid historical cancellation target.
		// Its control frame must not disturb the in-progress CALL assembly.
		for range 8 {
			if err := client.writeContext(t.Context(), endpointFrame{Kind: "cancel", Origin: client.origin, TargetID: 1}); err != nil {
				t.Fatal(err)
			}
		}
		close(conn.resume)
		for range 2 {
			if err := <-called; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()

		// The peer dispatches calls concurrently. Compare the final writes on the wire.
		if len(conn.calls) != 2 {
			t.Fatalf("unexpected CALL message IDs: %v", conn.calls)
		}
		var lastLarge, lastSmall, burst, maxBurst int
		for i, id := range conn.fragments {
			if id == 0 {
				burst++
				continue
			}
			maxBurst = max(maxBurst, burst)
			burst = 0
			switch id {
			case conn.calls[0]:
				lastLarge = i
			case conn.calls[1]:
				lastSmall = i
			}
		}
		if lastSmall >= lastLarge {
			t.Fatalf("last fragment positions: small=%d, large=%d", lastSmall, lastLarge)
		}
		if maxBurst == 0 || maxBurst > 4 {
			t.Fatalf("longest control burst between data fragments = %d, want 1..4", maxBurst)
		}
	})
}
