package rpc

import (
	"context"
	"fmt"
	"io"
	"time"
)

func (e *Endpoint) request(ctx context.Context, frame endpointFrame) (endpointFrame, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	handshakeTimer := time.NewTimer(e.options.LeaseTTL)
	defer handshakeTimer.Stop()
	select {
	case <-e.helloSent:
		if err := e.endpointError(); err != nil {
			return endpointFrame{}, err
		}
	case <-ctx.Done():
		if err := e.endpointError(); err != nil {
			return endpointFrame{}, err
		}
		return endpointFrame{}, statusError(ctx.Err())
	case <-handshakeTimer.C:
		return endpointFrame{}, StatusError{Code: CodeUnavailable, Message: "rpc handshake stalled"}
	}
	frame.writeDone = make(chan error, 1)
	frame, response, err := e.enqueueRequest(ctx, frame)
	if err != nil {
		if endpointErr := e.endpointError(); endpointErr != nil {
			return endpointFrame{}, endpointErr
		}
		return endpointFrame{}, err
	}
	select {
	case err := <-frame.writeDone:
		if err != nil {
			e.mu.Lock()
			e.removePendingLocked(frame.ID)
			delete(e.outboundOperations, frame.ID)
			e.mu.Unlock()
			if ctx.Err() != nil {
				return endpointFrame{}, statusError(ctx.Err())
			}
			return endpointFrame{}, StatusError{Code: CodeUnavailable, Message: err.Error()}
		}
	case <-ctx.Done():
		return e.cancelRequest(ctx.Err(), frame, response, false)
	case <-e.stopping:
		return endpointFrame{}, e.endpointError()
	}
	admission := time.NewTimer(e.options.AdmissionTimeout)
	observed := observation(ctx)
	waitStarted := observed.start()
	defer observed.add("wait", waitStarted)
	defer admission.Stop()
	select {
	case reply := <-response:
		defer reply.receipt.release()
		admission.Stop()
		for reply.Kind == "accepted" {
			select {
			case reply = <-response:
				defer reply.receipt.release()
			case <-ctx.Done():
				return e.cancelRequest(ctx.Err(), frame, response, true)
			}
		}
		e.mu.Lock()
		e.removePendingLocked(frame.ID)
		if frame.Kind != "call" || reply.Kind != "offer" || reply.Code != "" {
			delete(e.outboundOperations, frame.ID)
		}
		e.mu.Unlock()
		if reply.Code != "" {
			return endpointFrame{}, StatusError{Code: reply.Code, Message: reply.Message, Metadata: reply.Metadata, Trailers: reply.Trailers}
		}
		validKind := reply.Kind == frame.Kind
		switch frame.Kind {
		case "call":
			validKind = reply.Kind == "offer" || reply.Kind == "done"
		case "renew":
			validKind = reply.Kind == "renew_ack"
		case "bind", "decision", "drop", "close":
			validKind = reply.Kind == "done"
		}
		if !validKind {
			err := StatusError{Code: CodeProtocol, Message: fmt.Sprintf("rpc response kind %q does not match request %q", reply.Kind, frame.Kind)}
			if e.stopTransport != nil {
				e.fail(err)
			}
			return endpointFrame{}, err
		}
		return reply, nil
	case <-ctx.Done():
		return e.cancelRequest(ctx.Err(), frame, response, true)
	case <-admission.C:
		return e.cancelRequest(StatusError{Code: CodeUnavailable, Message: "rpc request admission was not confirmed"}, frame, response, true)
	}
}

func (e *Endpoint) cancelRequest(reason error, frame endpointFrame, response <-chan endpointFrame, sent bool) (endpointFrame, error) {
	e.mu.Lock()
	delete(e.outboundOperations, frame.ID)
	pending, exists := e.pending[frame.ID]
	if exists {
		pending.abandoned = true
		e.pending[frame.ID] = pending
	}
	owned := exists && e.state == endpointOpen
	if owned {
		e.dispatchWG.Add(1)
	}
	e.mu.Unlock()
	if owned {
		go func() {
			defer e.dispatchWG.Done()
			defer func() { e.mu.Lock(); e.removePendingLocked(frame.ID); e.mu.Unlock() }()
			timer := time.NewTimer(e.options.LeaseTTL)
			defer timer.Stop()
			if !sent {
				select {
				case err := <-frame.writeDone:
					if err != nil {
						return
					}
				case <-timer.C:
					return
				case <-e.stopping:
					return
				}
			}
			controlCtx, cancel := context.WithTimeout(context.Background(), e.options.LeaseTTL)
			defer cancel()
			written := make(chan error, 1)
			if err := e.writeContext(controlCtx, endpointFrame{Kind: "cancel", Origin: e.origin, TargetID: frame.ID, writeDone: written}); err != nil {
				e.fail(err)
				return
			}
			select {
			case err := <-written:
				if err != nil {
					e.fail(err)
					return
				}
			case <-controlCtx.Done():
				e.fail(controlCtx.Err())
				return
			case <-e.stopping:
				return
			}
			for {
				select {
				case reply := <-response:
					reply.receipt.release()
					if reply.Kind == "accepted" {
						continue
					}
					e.mu.Lock()
					e.removePendingLocked(frame.ID)
					e.mu.Unlock()
					e.discardReply(reply)
					return
				case <-timer.C:
					return
				case <-e.stopping:
					return
				}
			}
		}()
	}
	return endpointFrame{}, statusError(reason)
}

// Allocate IDs and enqueue requests in the same order. Waiting for queue space
// must not hold the endpoint state lock or prevent caller cancellation.
func (e *Endpoint) enqueueRequest(ctx context.Context, frame endpointFrame) (endpointFrame, <-chan endpointFrame, error) {
	var stalled <-chan time.Time
	if e.options.LeaseTTL > 0 {
		timer := time.NewTimer(e.options.LeaseTTL)
		defer timer.Stop()
		stalled = timer.C
	}
	select {
	case e.requestGate <- struct{}{}:
		defer func() { <-e.requestGate }()
	case <-ctx.Done():
		return endpointFrame{}, nil, statusError(ctx.Err())
	case <-e.stopping:
		return endpointFrame{}, nil, e.endpointError()
	case <-stalled:
		return endpointFrame{}, nil, StatusError{Code: CodeUnavailable, Message: "rpc request queue stalled before send"}
	}
	if err := ctx.Err(); err != nil {
		return endpointFrame{}, nil, statusError(err)
	}
	e.mu.Lock()
	if e.state != endpointOpen {
		err := e.closeErr
		e.mu.Unlock()
		if err == nil {
			err = io.ErrClosedPipe
		}
		return endpointFrame{}, nil, StatusError{Code: CodeUnavailable, Message: err.Error()}
	}
	control := endpointControlFrame(frame.Kind)
	if e.peerDraining && (frame.Kind == "call" || frame.Kind == "bind") {
		e.mu.Unlock()
		return endpointFrame{}, nil, StatusError{Code: CodeUnavailable, Message: "rpc peer is draining"}
	}
	if frame.Kind == "call" {
		expires, valid := e.outboundLease[frame.Binding]
		if e.outboundLease != nil && (!valid || !time.Now().Before(expires)) {
			e.mu.Unlock()
			return endpointFrame{}, nil, StatusError{Code: CodeUnavailable, Message: "rpc binding lease expired"}
		}
	}
	if control && e.pendingControls >= e.outboundLimits.MaxPendingControls {
		e.mu.Unlock()
		return endpointFrame{}, nil, StatusError{Code: CodeResourceExhausted, Message: "rpc endpoint pending control limit exceeded"}
	}
	if !control && e.pendingData >= e.outboundLimits.MaxPendingCalls {
		e.mu.Unlock()
		return endpointFrame{}, nil, StatusError{Code: CodeResourceExhausted, Message: "rpc endpoint pending call limit exceeded"}
	}
	if deadline, ok := ctx.Deadline(); ok {
		frame.queuedAt = time.Now()
		remaining := deadline.Sub(frame.queuedAt)
		if remaining <= 0 {
			e.mu.Unlock()
			return endpointFrame{}, nil, statusError(context.DeadlineExceeded)
		}
		frame.Timeout = remaining.Nanoseconds()
	}
	if frame.Kind == "decision" {
		// DECIDE is the second phase of the CALL operation and therefore
		// reuses its operation identity instead of allocating a new one.
		if frame.TargetID == 0 {
			e.mu.Unlock()
			return endpointFrame{}, nil, StatusError{Code: CodeInvalidArgument, Message: "rpc decision operation is missing"}
		}
		frame.ID = frame.TargetID
	} else {
		if e.nextID == ^uint64(0) {
			e.mu.Unlock()
			return endpointFrame{}, nil, StatusError{Code: CodeResourceExhausted, Message: "rpc request id space exhausted"}
		}
		e.nextID++
		frame.ID = e.nextID
	}
	frame.Origin = e.origin
	response := make(chan endpointFrame, 2)
	e.pending[frame.ID] = endpointPending{response: response, control: control, kind: frame.Kind, binding: frame.Binding}
	if control {
		e.pendingControls++
	} else {
		e.pendingData++
	}
	e.mu.Unlock()
	if err := e.writeContext(ctx, frame); err != nil {
		e.mu.Lock()
		e.removePendingLocked(frame.ID)
		if frame.Kind == "call" && e.outboundOperations != nil {
			delete(e.outboundOperations, frame.ID)
		}
		e.mu.Unlock()
		if ctx.Err() != nil {
			return endpointFrame{}, nil, statusError(ctx.Err())
		}
		if code, _ := CodeOf(err); code == CodeResourceExhausted || code == CodeInvalidArgument || code == CodeProtocol {
			return endpointFrame{}, nil, err
		}
		e.fail(err)
		return endpointFrame{}, nil, e.endpointError()
	}
	frame.Call, frame.Contract, frame.Values = nil, nil, nil
	return frame, response, nil
}

func (e *Endpoint) invalidateOutbound(binding uint64, routes *RouteSet) {
	e.mu.Lock()
	_, authorized := e.outboundLease[binding]
	owned := e.state == endpointOpen && e.outbound[binding] == routes && authorized
	if owned {
		delete(e.outboundLease, binding)
		e.dispatchWG.Add(1)
	}
	e.mu.Unlock()
	if routes != nil {
		routes.startShutdown(true)
	}
	if owned {
		go func() {
			defer e.dispatchWG.Done()
			err := routes.Shutdown(context.Background())
			e.mu.Lock()
			delete(e.outbound, binding)
			if e.shutdownErr == nil {
				e.shutdownErr = err
			}
			e.mu.Unlock()
		}()
	}
}

func endpointOutcomeUncertain(err error) bool {
	code, _ := CodeOf(err)
	return code == CodeUnavailable || code == CodeCanceled || code == CodeDeadlineExceeded
}
