package rpc

import (
	"context"
	"errors"
	"time"
)

func (e *Endpoint) dispatch(ctx context.Context, frame endpointFrame, cancel context.CancelFunc) {
	defer e.dispatchWG.Done()
	defer frame.receipt.release()
	var observed *callObservation
	if e.options.Observer != nil && (frame.Kind == "call" || frame.Kind == "decision") {
		observed = &callObservation{id: frame.ID}
		ctx = context.WithValue(ctx, observationKey{}, observed)
	}
	started := observed.start()
	reserved := frame.Kind == "bind" || frame.Kind == "call"
	finished := false
	finish := func() {
		if finished {
			return
		}
		finished = true
		cancel()
		e.mu.Lock()
		if reserved {
			if frame.Kind == "bind" {
				e.inboundReservations--
			} else {
				e.resultReservations--
			}
		}
		if frame.Kind == "call" || frame.Kind == "bind" {
			e.options.Budget.release(0, 1)
		}
		if active, ok := e.active[frame.ID]; ok {
			delete(e.active, frame.ID)
			if active.control {
				e.activeControls--
			} else {
				e.activeData--
			}
		}
		if frame.Kind != "renew" {
			if _, offered := e.results[frame.ID]; !offered {
				delete(e.inboundOperations, frame.ID)
			}
		}
		e.mu.Unlock()
	}
	defer finish()
	replyKind := "done"
	switch frame.Kind {
	case "call":
		replyKind = "offer"
	case "renew":
		replyKind = frame.Kind
	}
	reply := endpointFrame{Kind: replyKind, Origin: e.origin, Reply: true, TargetID: frame.ID, Binding: frame.Binding}
	reply.observation = observed
	releaseGrant := func() {
		if grant := reply.reservedWrite; grant != nil {
			if *grant > 0 {
				e.releaseQueuedWrite(*grant)
				e.options.Budget.release(*grant, 0)
			}
			reply.reservedWrite = nil
		}
	}
	defer releaseGrant()
	var method Method
	defer func() {
		if observed != nil {
			event := CallEvent{Phase: frame.Kind, Method: method, Side: "server", Duration: time.Since(started), Code: reply.Code, ResponseBytes: len(reply.Values)}
			if frame.Call != nil {
				event.RequestBytes = len(frame.Call.Arguments)
			}
			if frame.Kind == "decision" {
				event.CallID = frame.TargetID
			}
			e.options.Observer(observed.event(event))
		}
	}()
	responseState, _ := ctx.Value(responseMetadataKey{}).(*responseMetadata)
	fail := func(err error) {
		frame.receipt.returnCredit(true)
		finish()
		reply.Values = nil
		releaseGrant()
		if frame.Kind == "call" {
			reply.Kind = "done"
		}
		reply.Code, reply.Message = CodeOf(err)
		status, _ := asStatusError(err)
		reply.Metadata, reply.Trailers = status.Metadata, status.Trailers
		if metaErr := responseState.apply(&reply.Metadata, &reply.Trailers); metaErr != nil {
			reply.Metadata, reply.Trailers = nil, nil
			reply.Code, reply.Message = CodeOf(metaErr)
		}
		if writeErr := e.writeAndWait(reply); writeErr != nil {
			e.fail(writeErr)
		}
	}
	if frame.Kind != "renew" {
		accepted := endpointFrame{Kind: "accepted", Origin: e.origin, Reply: true, TargetID: frame.ID, Binding: frame.Binding}
		if err := e.writeAndWait(accepted); err != nil {
			e.fail(err)
			return
		}
	}
	switch frame.Kind {
	case "bind":
		schema, err := NewSchema(frame.Contract.ValueTypes, e.outboundLimitSnapshot())
		if err != nil {
			fail(err)
			return
		}
		if e.services.Binder == nil {
			fail(StatusError{Code: CodeUnimplemented, Message: "rpc endpoint has no inbound services"})
			return
		}
		routes, err := e.services.Binder.Bind(ctx, BindRequest{
			Contract: cloneContract(*frame.Contract),
			Options: BindOptions{
				AffinityKey: frame.Options.AffinityKey,
				Labels:      cloneLabels(frame.Options.Labels),
			},
			Peer: e.peer,
			Hops: frame.Hops,
		})
		if err != nil {
			fail(err)
			return
		}
		if err := ctx.Err(); err != nil {
			_ = routes.Abort()
			fail(err)
			return
		}
		reply.Values = routes.encodeDelivery(frame.Contract.Methods)
		e.mu.Lock()
		_, active := e.active[frame.ID]
		idExhausted := e.nextBind == ^uint64(0)
		if e.state == endpointOpen && active && ctx.Err() == nil && e.nextBind != ^uint64(0) {
			e.nextBind++
			reply.Binding = e.nextBind
			reply.Epoch = routes.Epoch()
			e.inbound[reply.Binding] = inboundBinding{routes: routes, methods: frame.Contract.Methods, schema: schema}
			lease := e.options.LeaseTTL
			e.inboundLease[reply.Binding] = time.Now().Add(lease)
			reply.LeaseTTL = lease.Nanoseconds()
		}
		e.inboundReservations--
		reserved = false
		e.mu.Unlock()
		if reply.Binding == 0 {
			_ = routes.Abort()
			err := ctx.Err()
			if idExhausted {
				err = StatusError{Code: CodeResourceExhausted, Message: "rpc binding id space exhausted"}
			} else if err == nil {
				err = StatusError{Code: CodeUnavailable, Message: "rpc endpoint closed during bind"}
			}
			fail(err)
			return
		}
	case "call":
		var err error
		method, err = e.dispatchCall(ctx, &frame, &reply)
		if err != nil {
			fail(err)
			return
		}
		// A successful OFFER replaced its reservation with a retained result.
		reserved = method.Final
	case "decision":
		e.mu.Lock()
		entry, ok := e.results[frame.TargetID]
		if ok && entry.binding == frame.Binding && !entry.retiring && time.Now().Before(entry.expiresAt) {
			entry.deciding, entry.accepting = true, frame.Accept
			e.results[frame.TargetID] = entry
		} else {
			ok = false
		}
		e.mu.Unlock()
		if !ok {
			fail(StatusError{Code: CodeNotFound, Message: "rpc result decision is stale"})
			return
		}
		var err error
		method = entry.method
		stage := observed.start()
		if frame.Accept {
			err = entry.result.Accept(context.Background())
		} else {
			err = entry.result.Discard(context.Background())
		}
		observed.add("decision", stage)
		if err == nil {
			e.mu.Lock()
			current, present := e.results[frame.TargetID]
			abandoned := !present || current.retiring || !time.Now().Before(current.expiresAt)
			e.mu.Unlock()
			if frame.Accept && abandoned && entry.result.release != nil {
				err = entry.result.release()
			}
		}
		if err != nil {
			reply.Code, reply.Message = CodeOf(err)
		}
		// A completed decision must free its slot before the peer can
		// observe DONE and issue another call against the same limit.
		e.mu.Lock()
		e.removeResultLocked(frame.TargetID)
		delete(e.inboundOperations, frame.TargetID)
		e.mu.Unlock()
	case "drop":
		routes := e.activeBinding(frame.Binding).routes
		if routes == nil || frame.Ref == nil {
			fail(StatusError{Code: CodeNotFound, Message: "rpc binding is closed"})
			return
		}
		if err := routes.Drop(context.Background(), *frame.Ref); err != nil {
			fail(err)
			return
		}
	case "close":
		e.mu.Lock()
		routes := e.inbound[frame.Binding].routes
		delete(e.inboundLease, frame.Binding)
		var results []*Result
		for resultID, entry := range e.results {
			if entry.binding == frame.Binding {
				delete(e.inboundOperations, resultID)
				entry.retiring = true
				e.results[resultID] = entry
				results = append(results, entry.result)
			}
		}
		e.mu.Unlock()
		var closeErr error
		if routes != nil {
			closeErr = routes.Abort()
		}
		for _, result := range results {
			closeErr = errors.Join(closeErr, result.finishForShutdown())
		}
		e.mu.Lock()
		delete(e.inbound, frame.Binding)
		for id, entry := range e.results {
			if entry.binding == frame.Binding && !entry.deciding {
				e.removeResultLocked(id)
			}
		}
		e.mu.Unlock()
		if closeErr != nil {
			fail(closeErr)
			return
		}
	case "renew":
		reply.Kind = "renew_ack"
		e.mu.Lock()
		reply.LeaseTTL = e.options.LeaseTTL.Nanoseconds()
		e.mu.Unlock()
		var err error
		reply.Values, err = e.renewInboundTargets(frame.Values)
		if err != nil {
			fail(err)
			return
		}
	default:
		fail(StatusError{Code: CodeProtocol, Message: "unknown rpc frame kind"})
		return
	}
	if frame.Kind != "call" {
		if err := responseState.apply(&reply.Metadata, &reply.Trailers); err != nil {
			fail(err)
			return
		}
	}
	// A data reply must not overtake the receive credit in the control queue.
	frame.receipt.returnCredit(true)
	finish()
	if err := e.writeAndWait(reply); err != nil {
		code, _ := CodeOf(err)
		if code != CodeResourceExhausted || reply.Code != "" {
			e.fail(err)
			return
		}
		switch frame.Kind {
		case "bind":
			e.mu.Lock()
			routes := e.inbound[reply.Binding].routes
			delete(e.inbound, reply.Binding)
			delete(e.inboundLease, reply.Binding)
			e.mu.Unlock()
			if routes != nil {
				_ = routes.Abort()
			}
			reply.Binding, reply.Epoch, reply.LeaseTTL = 0, 0, 0
			fail(err)
		case "call":
			e.mu.Lock()
			entry, exists := e.results[frame.ID]
			e.removeResultLocked(frame.ID)
			delete(e.inboundOperations, frame.ID)
			e.mu.Unlock()
			if exists {
				_ = entry.result.Discard(context.Background())
			}
			fail(err)
		default:
			e.fail(err)
		}
	}
}

func (e *Endpoint) activeBinding(id uint64) inboundBinding {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !time.Now().Before(e.inboundLease[id]) {
		return inboundBinding{}
	}
	return e.inbound[id]
}

// dispatchCall charges a reserved Final response before the handler runs. A
// provisional result instead owns its CALL slot until the peer decides.
func (e *Endpoint) dispatchCall(ctx context.Context, frame, reply *endpointFrame) (method Method, err error) {
	plan := e.activeBinding(frame.Binding)
	routes, methods := plan.routes, plan.methods
	if routes == nil || frame.Call == nil {
		return method, StatusError{Code: CodeNotFound, Message: "rpc binding is closed"}
	}
	if frame.Call.Slot >= uint64(len(methods)) {
		return method, StatusError{Code: CodeUnimplemented, Message: "rpc method slot is not bound"}
	}
	method = methods[frame.Call.Slot]
	observed := reply.observation
	stage := observed.start()
	arguments, err := plan.schema.parseOwned(frame.Call.Arguments)
	observed.add("decode", stage)
	if err != nil {
		return method, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
	}
	want := routes.replies[method]
	if (want > 0) != (frame.Call.ReplyBytes > 0) || frame.Call.ReplyBytes > uint64(e.limits.MaxMessageBytes) ||
		want > 0 && (frame.Call.ReplyDepth == 0 || frame.Call.ReplyElements == 0) {
		return method, StatusError{Code: CodeInvalidArgument, Message: "invalid RPC reply grant"}
	}
	if want > 0 {
		reply.Kind = "done"
		header, err := encodeEndpointFrame(*reply, e.outboundLimitSnapshot().MaxMessageBytes)
		if err != nil {
			return method, err
		}
		overhead := len(header) - 1
		want = min(want, int(frame.Call.ReplyBytes))
		e.mu.Lock()
		available := e.outboundLimits.MaxInFlightBytes/2 - e.queuedWriteBytes - e.resultBytes
		grant := e.options.Budget.reserveUpTo(replySize(overhead, want, min(e.outboundLimits.MaxMessageBytes, available)))
		e.queuedWriteBytes += grant
		e.mu.Unlock()
		reply.reservedWrite = &grant
		limit := RawCapacity(grant - overhead)
		if limit == 0 {
			return method, errReplyCapacity
		}
		schema := *plan.schema
		schema.limits.MaxValueDepth = int(min(frame.Call.ReplyDepth, uint64(schema.limits.MaxValueDepth)))
		schema.limits.MaxValueElements = int(min(frame.Call.ReplyElements, uint64(schema.limits.MaxValueElements)))
		ctx = context.WithValue(ctx, deliveryKey{}, delivery{schema: &schema, bytes: limit, storage: &e.storage})
	}
	call := Call{Method: method, Receiver: frame.Call.Receiver, Encoded: arguments}
	stage = observed.start()
	result, err := routes.Call(ctx, call)
	observed.add("handler", stage)
	if err != nil {
		return method, err
	}
	reply.Metadata, reply.Trailers = result.Metadata, result.Trailers
	stage = observed.start()
	values, err := plan.schema.payload(result.Values, result.Encoded)
	observed.add("encode", stage)
	if err != nil {
		_ = result.Discard(context.Background())
		if errors.Is(err, errValueLimit) {
			return method, StatusError{Code: CodeResourceExhausted, Message: err.Error()}
		}
		return method, StatusError{Code: CodeInternal, Message: err.Error()}
	}
	reply.Values = values
	if method.Final {
		reply.Kind = "done"
		return method, nil
	}
	e.mu.Lock()
	_, active := e.active[frame.ID]
	expires, live := e.inboundOperations[frame.ID]
	available := e.outboundLimits.MaxInFlightBytes/2 - e.queuedWriteBytes - e.resultBytes
	offered := e.state == endpointOpen && active && ctx.Err() == nil && e.inbound[frame.Binding].routes == routes &&
		live && time.Now().Before(expires) && len(values) <= available && e.options.Budget.acquire(len(values), 0)
	if offered {
		e.resultReservations--
		e.resultBytes += len(values)
		e.results[frame.ID] = endpointResult{method: method, binding: frame.Binding, result: result, expiresAt: expires, bytes: len(values)}
		reply.LeaseTTL = e.options.LeaseTTL.Nanoseconds()
	}
	e.mu.Unlock()
	if !offered {
		_ = result.Discard(context.Background())
		err := ctx.Err()
		if err == nil {
			err = StatusError{Code: CodeResourceExhausted, Message: "rpc result cannot be retained within its budget"}
		}
		return method, err
	}
	return method, nil
}

func (e *Endpoint) discardReply(reply endpointFrame) {
	if reply.Code != "" {
		return
	}
	var cleanup endpointFrame
	switch reply.Kind {
	case "done":
		if reply.Binding == 0 || reply.Epoch == 0 {
			return
		}
		cleanup = endpointFrame{Kind: "close", Binding: reply.Binding}
	case "offer":
		if reply.TargetID == 0 {
			return
		}
		cleanup = endpointFrame{Kind: "decision", Binding: reply.Binding, TargetID: reply.TargetID}
	default:
		return
	}
	_, err := e.request(context.Background(), cleanup)
	if endpointOutcomeUncertain(err) {
		e.mu.Lock()
		routes := e.outbound[reply.Binding]
		e.mu.Unlock()
		if routes != nil {
			e.invalidateOutbound(reply.Binding, routes)
		}
	}
}
