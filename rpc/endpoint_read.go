package rpc

import (
	"context"
	"fmt"
	"time"
)

func (e *Endpoint) readLoop() {
	defer close(e.readerDone)
	assembly := endpointAssembly{limit: e.limits.MaxInFlightBytes}
	var previousMessageID uint64
	var dataProgress time.Time
	receiving := make(map[uint64]*endpointReceipt)
	var completedMessage uint64
	for {
		var payload []byte
		var control bool
		for payload == nil {
			deadline := time.Now().Add(e.options.LeaseTTL)
			if assembly.bytes != 0 {
				deadline = dataProgress.Add(e.options.LeaseTTL)
			}
			readCtx, cancel := context.WithDeadline(e.transportCtx, deadline)
			fragmentPayload, err := e.conn.Read(readCtx)
			if err == nil {
				err = readCtx.Err()
			}
			cancel()
			if err != nil {
				e.fail(err)
				return
			}
			fragment, err := decodeEndpointFragment(fragmentPayload, e.limits)
			if err != nil {
				e.fail(StatusError{Code: CodeProtocol, Message: err.Error()})
				return
			}
			control = fragment.messageID == 0
			if !control && fragment.offset == 0 {
				header, _, headerErr := decodeEndpointPrefix(fragment.data, e.limits.MaxMessageBytes)
				if headerErr != nil {
					e.fail(headerErr)
					return
				}
				if header.Kind != "hello" && header.Kind != "ready" {
					e.mu.Lock()
					size := int(fragment.total)
					if size > e.limits.MaxInFlightBytes/2-e.receivedBytes || !e.options.Budget.acquire(size, 0) {
						e.mu.Unlock()
						e.fail(StatusError{Code: CodeResourceExhausted, Message: "rpc receive byte budget exhausted"})
						return
					}
					receipt := &endpointReceipt{owner: e, bytes: size}
					e.receipts[receipt] = struct{}{}
					e.receivedBytes += size
					receiving[fragment.messageID] = receipt
					e.mu.Unlock()
				}
				if !header.Reply && header.Kind != "hello" && header.Kind != "ready" && header.Kind != "decision" && header.Kind != "renew" && header.Kind != "cancel" && header.Kind != "drain" {
					e.mu.Lock()
					valid := header.ID > e.peerID
					if valid {
						e.peerID = header.ID
					}
					e.mu.Unlock()
					if !valid {
						e.fail(StatusError{Code: CodeProtocol, Message: "rpc request id is not strictly increasing"})
						return
					}
				}
			}
			if !control {
				dataProgress = time.Now()
			}
			payload, err = assembly.append(fragment, &previousMessageID)
			completedMessage = fragment.messageID
			if err != nil {
				e.fail(StatusError{Code: CodeProtocol, Message: err.Error()})
				return
			}
		}
		frame, err := decodeEndpointFrame(payload, e.limits)
		if err != nil {
			e.fail(err)
			return
		}
		frame.receipt = receiving[completedMessage]
		delete(receiving, completedMessage)
		if control && !frame.canUseControlLane() {
			e.fail(StatusError{Code: CodeProtocol, Message: "rpc data message used control lane"})
			return
		}
		if frame.Kind == "hello" {
			if frame.Protocol != EndpointProtocol || frame.Origin == "" || frame.Origin == e.origin {
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc endpoint handshake mismatch"})
				return
			}
			e.mu.Lock()
			if e.state != endpointOpen {
				e.mu.Unlock()
				return
			}
			if e.peerOrigin == "" {
				e.peerOrigin = frame.Origin
				e.outboundLimits = minLimits(e.limits, limitsFromWire(*frame.Limits))
				e.peerCredit = e.outboundLimits.MaxInFlightBytes / 2
				e.peerLeaseTTL = time.Duration(frame.LeaseTTL)
				close(e.handshake)
			} else {
				e.mu.Unlock()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc endpoint received a duplicate hello"})
				return
			}
			e.mu.Unlock()
			e.readyOnce.Do(func() {
				if err := e.write(endpointFrame{Kind: "ready", Origin: e.origin}); err != nil {
					e.fail(err)
				}
			})
			continue
		}
		e.mu.Lock()
		peerOrigin := e.peerOrigin
		e.mu.Unlock()
		if peerOrigin == "" {
			e.fail(StatusError{Code: CodeProtocol, Message: "rpc " + frame.Kind + " frame arrived before handshake"})
			return
		}
		if frame.Origin == "" {
			e.fail(StatusError{Code: CodeProtocol, Message: "rpc frame has no origin"})
			return
		}
		if frame.Origin != peerOrigin {
			e.fail(StatusError{Code: CodeProtocol, Message: "rpc frame origin changed"})
			return
		}
		if frame.Reply {
			e.mu.Lock()
			pending, ok := e.pending[frame.TargetID]
			if !ok {
				e.mu.Unlock()
				frame.receipt.release()
				continue
			}
			valid := !pending.terminal
			if frame.Kind == "accepted" {
				valid = valid && !pending.accepted && pending.kind != "renew"
				pending.accepted = true
			} else {
				switch pending.kind {
				case "call":
					valid = valid && (frame.Kind == "offer" || frame.Kind == "done")
				case "renew":
					valid = valid && frame.Kind == "renew_ack"
				default:
					valid = valid && frame.Kind == "done"
				}
				pending.terminal = true
			}
			if pending.binding != 0 && frame.Binding != pending.binding {
				valid = false
			}
			if pending.kind == "bind" && frame.Kind == "done" && frame.Code == "" {
				valid = valid && frame.Binding != 0 && frame.Epoch != 0 && frame.LeaseTTL >= int64(time.Millisecond) && e.outbound[frame.Binding] == nil
			}
			if !valid {
				e.mu.Unlock()
				e.fail(StatusError{Code: CodeProtocol, Message: fmt.Sprintf("rpc %s reply does not match %s %d (accepted=%t terminal=%t)", frame.Kind, pending.kind, frame.TargetID, pending.accepted, pending.terminal)})
				return
			}
			e.pending[frame.TargetID] = pending
			e.mu.Unlock()
			pending.response <- frame
			continue
		}
		if frame.Kind == "drain" {
			frame.receipt.release()
			e.mu.Lock()
			e.peerDraining = true
			e.mu.Unlock()
			continue
		}
		if frame.Kind == "credit" {
			frame.receipt.release()
			e.mu.Lock()
			if frame.Binding > uint64(e.outboundLimits.MaxInFlightBytes/2-e.peerCredit) {
				e.mu.Unlock()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc credit exceeds receive window"})
				return
			}
			e.peerCredit += int(frame.Binding)
			e.mu.Unlock()
			select {
			case e.creditWake <- struct{}{}:
			default:
			}
			continue
		}
		if frame.Kind == "ready" {
			frame.receipt.release()
			e.mu.Lock()
			select {
			case <-e.ready:
				e.mu.Unlock()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc endpoint received a duplicate ready"})
				return
			default:
				close(e.ready)
			}
			e.mu.Unlock()
			e.maintenanceOnce.Do(func() {
				e.maintenanceWG.Add(1)
				go func() {
					defer e.maintenanceWG.Done()
					e.maintainLeases()
				}()
			})
			continue
		}
		if frame.Kind == "cancel" {
			frame.receipt.release()
			e.mu.Lock()
			if entry, ok := e.results[frame.TargetID]; ok && entry.deciding {
				entry.retiring = true
				e.results[frame.TargetID] = entry
			}
			if active, ok := e.active[frame.TargetID]; ok {
				active.cancel()
			}
			e.mu.Unlock()
			continue
		}
		ctx, cancel := e.inboundContext(frame)
		control = endpointControlFrame(frame.Kind)
		e.mu.Lock()
		if e.state != endpointOpen {
			e.mu.Unlock()
			cancel()
			continue
		}
		if e.draining && (frame.Kind == "call" || frame.Kind == "bind") {
			e.mu.Unlock()
			cancel()
			frame.receipt.release()
			if err := e.write(endpointFrame{Kind: "done", Origin: e.origin, Reply: true, TargetID: frame.ID, Binding: frame.Binding, Code: CodeUnavailable, Message: "rpc endpoint is draining"}); err != nil {
				e.fail(err)
				return
			}
			continue
		}
		if frame.Kind == "renew" {
			if frame.ID <= e.peerRenewID {
				e.mu.Unlock()
				cancel()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc renewal id is not strictly increasing"})
				return
			}
			e.peerRenewID = frame.ID
		} else if frame.Kind == "decision" {
			if frame.ID != frame.TargetID || frame.ID > e.peerID {
				e.mu.Unlock()
				cancel()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc decision does not reference an existing operation"})
				return
			}
			if entry, exists := e.results[frame.ID]; exists && entry.deciding {
				e.mu.Unlock()
				cancel()
				if entry.accepting != frame.Accept {
					e.fail(StatusError{Code: CodeProtocol, Message: "rpc result decision changed"})
					return
				}
				continue
			}
			if _, exists := e.active[frame.ID]; exists {
				e.mu.Unlock()
				cancel()
				e.fail(StatusError{Code: CodeProtocol, Message: "rpc operation is already active"})
				return
			}
		}
		if control && e.activeControls >= e.limits.MaxPendingControls || !control && e.activeData >= e.limits.MaxPendingCalls ||
			frame.Kind == "bind" && len(e.inbound)+e.inboundReservations >= e.limits.MaxBindings ||
			frame.Kind == "call" && len(e.results)+e.resultReservations >= e.limits.MaxPendingResults {
			e.mu.Unlock()
			cancel()
			frame.receipt.release()
			kind := "done"
			switch frame.Kind {
			case "renew":
				kind = "renew_ack"
			}
			if err := e.write(endpointFrame{Kind: kind, Binding: frame.Binding, Origin: e.origin, Reply: true, TargetID: frame.ID, Code: CodeResourceExhausted, Message: "rpc endpoint request limit exceeded"}); err != nil {
				e.fail(err)
				return
			}
			continue
		}
		if (frame.Kind == "call" || frame.Kind == "bind") && !e.options.Budget.acquire(0, 1) {
			e.mu.Unlock()
			cancel()
			frame.receipt.release()
			if err := e.write(endpointFrame{Kind: "done", Origin: e.origin, Reply: true, TargetID: frame.ID, Binding: frame.Binding, Code: CodeResourceExhausted, Message: "rpc shared handler budget exhausted"}); err != nil {
				e.fail(err)
				return
			}
			continue
		}
		if frame.Kind == "bind" {
			e.inboundReservations++
		}
		if frame.Kind == "call" {
			e.resultReservations++
		}
		e.active[frame.ID] = endpointActive{cancel: cancel, control: control, binding: frame.Binding}
		if frame.Kind != "renew" && frame.Kind != "decision" {
			e.inboundOperations[frame.ID] = time.Now().Add(e.options.LeaseTTL)
		}
		if control {
			e.activeControls++
		} else {
			e.activeData++
		}
		e.dispatchWG.Add(1)
		e.mu.Unlock()
		go e.dispatch(ctx, frame, cancel)
	}
}

func endpointControlFrame(kind string) bool {
	switch kind {
	case "decision", "drop", "close", "renew", "renew_ack", "accepted", "offer", "done":
		return true
	default:
		return false
	}
}

func (e *Endpoint) removePendingLocked(id uint64) {
	pending, ok := e.pending[id]
	if !ok {
		return
	}
	delete(e.pending, id)
	if pending.control {
		e.pendingControls--
	} else {
		e.pendingData--
	}
}

func (e *Endpoint) inboundContext(frame endpointFrame) (context.Context, context.CancelFunc) {
	base := WithMetadata(context.Background(), frame.Metadata)
	base = context.WithValue(base, responseMetadataKey{}, &responseMetadata{})
	timeout := time.Duration(frame.Timeout)
	if frame.Kind == "call" && e.options.MaxCallDuration > 0 && (timeout <= 0 || e.options.MaxCallDuration < timeout) {
		timeout = e.options.MaxCallDuration
	}
	if timeout > 0 {
		return context.WithTimeout(base, timeout)
	}
	return context.WithCancel(base)
}
