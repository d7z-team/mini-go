package rpc

import (
	"context"
	"time"
)

// BeginDrain stops accepting BIND and CALL while decisions, releases and leases continue.
func (e *Endpoint) BeginDrain() error {
	return e.beginDrain(context.Background())
}

func (e *Endpoint) beginDrain(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	if e.draining {
		e.mu.Unlock()
		return nil
	}
	e.draining = true
	last := e.peerID
	e.mu.Unlock()
	if err := e.Ready(ctx); err != nil {
		return err
	}
	return e.writeContext(ctx, endpointFrame{Kind: "drain", Origin: e.origin, TargetID: last})
}

// Drain waits for admitted calls and provisional decisions. On cancellation it
// terminates the connection; Done and Wait track the ensuing owner cleanup.
func (e *Endpoint) Drain(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.beginDrain(ctx); err != nil {
		e.fail(err)
		return err
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		e.mu.Lock()
		complete := e.activeData == 0 && e.inboundReservations == 0 && len(e.results) == 0
		e.mu.Unlock()
		if complete {
			return nil
		}
		select {
		case <-ctx.Done():
			e.fail(ctx.Err())
			return ctx.Err()
		case <-e.stopping:
			return e.endpointError()
		case <-ticker.C:
		}
	}
}
