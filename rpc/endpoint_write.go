package rpc

import (
	"context"
	"io"
	"slices"
	"time"
)

func (e *Endpoint) write(frame endpointFrame) error {
	return e.writeContext(context.Background(), frame)
}

// writeAndWait sequences dispatch frames across the control and data queues.
// Only enqueue failures can be retried. A transport failure ends the session.
func (e *Endpoint) writeAndWait(frame endpointFrame) error {
	frame.writeDone = make(chan error, 1)
	if err := e.write(frame); err != nil {
		return err
	}
	select {
	case err := <-frame.writeDone:
		if err == nil {
			return nil
		}
		e.fail(err)
	case <-e.stopping:
	}
	return e.endpointError()
}

func (e *Endpoint) writeContext(ctx context.Context, frame endpointFrame) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if frame.observation == nil {
		frame.observation = observation(ctx)
	}
	observed := frame.observation
	stage := observed.start()
	if frame.Timeout > 0 && frame.queuedAt.IsZero() {
		frame.queuedAt = time.Now()
	}
	limits := e.outboundLimitSnapshot()
	payload, err := encodeEndpointFrame(frame, limits.MaxMessageBytes)
	observed.add("encode", stage)
	if err != nil && frame.Reply && frame.Code != "" {
		frame = endpointFrame{
			Kind: frame.Kind, Origin: frame.Origin, Reply: true, TargetID: frame.TargetID,
			Binding: frame.Binding, Code: CodeResourceExhausted, Message: "rpc response exceeds message limit",
			writeDone:   frame.writeDone,
			observation: frame.observation,
		}
		payload, err = encodeEndpointFrame(frame, limits.MaxMessageBytes)
	}
	if err != nil {
		return err
	}
	control := frame.canUseControlLane() && len(payload) <= limits.MaxFrameBytes-maxFragmentHeaderBytes
	if (frame.Kind == "renew" || frame.Kind == "renew_ack") && !control {
		return StatusError{Code: CodeResourceExhausted, Message: "rpc renewal exceeds control frame limit"}
	}
	e.mu.Lock()
	if e.state != endpointOpen {
		e.mu.Unlock()
		return e.endpointError()
	}
	if control {
		budget := limits.MaxInFlightBytes
		if limits.MaxFrameBytes <= budget/endpointReplyQueueCapacity {
			budget = limits.MaxFrameBytes * endpointReplyQueueCapacity
		}
		if e.queuedControlBytes > budget-len(payload) || !e.options.Budget.acquireControl(len(payload)) {
			e.mu.Unlock()
			return StatusError{Code: CodeResourceExhausted, Message: "rpc control byte limit exceeded"}
		}
		e.queuedControlBytes += len(payload)
	} else if frame.reservedWrite != nil {
		delta := *frame.reservedWrite - len(payload)
		if delta < 0 {
			e.mu.Unlock()
			return errReplyCapacity
		}
		e.queuedWriteBytes -= delta
		e.options.Budget.release(delta, 0)
		*frame.reservedWrite = 0
		frame.reservedWrite = nil
	} else {
		if len(payload) > limits.MaxInFlightBytes/2 || e.queuedWriteBytes+e.resultBytes > limits.MaxInFlightBytes/2-len(payload) || !e.options.Budget.acquire(len(payload), 0) {
			e.mu.Unlock()
			return StatusError{Code: CodeResourceExhausted, Message: "rpc endpoint in-flight byte limit exceeded"}
		}
		e.queuedWriteBytes += len(payload)
	}
	e.enqueueWG.Add(1)
	e.mu.Unlock()
	defer e.enqueueWG.Done()
	queue := e.requestWrites
	if frame.Reply || frame.Kind == "hello" || frame.Kind == "ready" {
		queue = e.replyWrites
	}
	if control {
		queue = e.controlWrites
	}
	write := endpointWrite{frame: frame, payload: payload, done: frame.writeDone, control: control, queuedAt: time.Now(), ctx: context.Background()}
	if observed != nil {
		write.observationReady = write.queuedAt
		observed.mu.Lock()
		if observed.id == 0 {
			observed.id = frame.ID
		}
		observed.mu.Unlock()
	}
	if frame.Timeout == 0 {
		write.frame.Call, write.frame.Contract, write.frame.Values = nil, nil, nil
	}
	if write.done != nil {
		write.ctx = ctx
	}
	if err := ctx.Err(); err != nil {
		e.completeWrite(write, err)
		return err
	}
	// Only a saturated queue needs its own deadline.
	select {
	case queue <- write:
		return nil
	default:
	}
	queueCtx := ctx
	if e.options.LeaseTTL > 0 {
		var cancel context.CancelFunc
		queueCtx, cancel = context.WithTimeout(ctx, e.options.LeaseTTL)
		defer cancel()
	}
	select {
	case queue <- write:
		return nil
	case <-queueCtx.Done():
		e.completeWrite(write, queueCtx.Err())
		return queueCtx.Err()
	case <-e.stopping:
		e.completeWrite(write, e.endpointError())
		return e.endpointError()
	}
}

func (e *Endpoint) writeLoop() {
	type sending struct {
		write   endpointWrite
		id      uint64
		offset  int
		payload []byte
		credit  int
	}
	var data []*sending
	var current *sending
	var heldControl *endpointWrite
	defer func() {
		if current != nil {
			e.completeWrite(current.write, io.ErrClosedPipe)
		}
		if heldControl != nil {
			e.completeWrite(*heldControl, io.ErrClosedPipe)
		}
		for _, message := range data {
			e.completeWrite(message.write, io.ErrClosedPipe)
		}
		e.enqueueWG.Wait()
		for {
			select {
			case write := <-e.controlWrites:
				e.completeWrite(write, io.ErrClosedPipe)
			case write := <-e.replyWrites:
				e.completeWrite(write, io.ErrClosedPipe)
			case write := <-e.requestWrites:
				e.completeWrite(write, io.ErrClosedPipe)
			default:
				close(e.writerDone)
				return
			}
		}
	}()
	var nextMessage uint64
	var fragmentBuffer []byte
	var controlBurst int
	for {
		select {
		case <-e.stopping:
			return
		default:
		}
		// Admit at most one new message per quantum, then rotate existing ones.
		select {
		case write := <-e.replyWrites:
			data = append(data, &sending{write: write})
		case write := <-e.requestWrites:
			data = append(data, &sending{write: write})
		default:
		}
		control := heldControl
		heldControl = nil
		if control == nil && (len(data) == 0 || controlBurst < 4) {
			select {
			case write := <-e.controlWrites:
				control = &write
			default:
			}
		}
		if len(data) == 0 && control == nil {
			select {
			case <-e.stopping:
				return
			case write := <-e.controlWrites:
				control = &write
			case write := <-e.replyWrites:
				data = append(data, &sending{write: write})
			case write := <-e.requestWrites:
				data = append(data, &sending{write: write})
			}
		}
		if control != nil {
			current = &sending{write: *control, payload: control.payload}
		} else {
			index := -1
			blockedStart := false
			e.mu.Lock()
			for i, message := range data {
				exempt := message.write.frame.Kind == "hello" || message.write.frame.Kind == "ready"
				if message.id != 0 || exempt {
					index = i
					break
				}
				if !blockedStart && len(message.write.payload) <= e.peerCredit {
					index = i
					break
				}
				blockedStart = true
			}
			if index >= 0 {
				candidate := data[index]
				if candidate.id == 0 && candidate.write.frame.Kind != "hello" && candidate.write.frame.Kind != "ready" {
					candidate.credit = len(candidate.write.payload)
					e.peerCredit -= candidate.credit
				}
			}
			e.mu.Unlock()
			if index < 0 {
				select {
				case <-e.stopping:
					return
				case <-e.creditWake:
					continue
				case write := <-e.controlWrites:
					heldControl = &write
					continue
				case <-data[0].write.ctx.Done():
					e.completeWrite(data[0].write, data[0].write.ctx.Err())
					data = slices.Delete(data, 0, 1)
					continue
				}
			}
			current = data[index]
			data = slices.Delete(data, index, index+1)
		}
		write := &current.write
		limits := e.outboundLimitSnapshot()
		err := write.ctx.Err()
		if err == nil && current.offset == 0 && write.frame.Timeout > 0 {
			write.frame.Timeout -= time.Since(write.frame.queuedAt).Nanoseconds()
			if write.frame.Timeout <= 0 {
				err = context.DeadlineExceeded
			} else if write.control {
				current.payload, err = encodeEndpointFrame(write.frame, limits.MaxMessageBytes)
			}
		}
		if err == nil && current.offset == 0 && time.Since(write.queuedAt) >= e.options.LeaseTTL {
			err = StatusError{Code: CodeUnavailable, Message: "rpc send queue stalled"}
		}
		if err != nil {
			if current.offset == 0 && current.credit != 0 {
				e.mu.Lock()
				e.peerCredit += current.credit
				e.mu.Unlock()
			}
			e.completeWrite(*write, err)
			partial := current.offset != 0
			current = nil
			if partial || write.done == nil {
				e.fail(err)
				return
			}
			continue
		}
		if current.payload == nil {
			current.payload = write.payload
			frame := write.frame
			if frame.Timeout > 0 {
				current.payload, err = encodeEndpointFrame(frame, limits.MaxMessageBytes)
			}
			if current.credit != 0 && len(current.payload) < current.credit {
				e.mu.Lock()
				e.peerCredit += current.credit - len(current.payload)
				e.mu.Unlock()
				current.credit = len(current.payload)
			}
			if nextMessage == ^uint64(0) {
				err = StatusError{Code: CodeResourceExhausted, Message: "rpc transport message id space exhausted"}
			} else {
				nextMessage++
				current.id = nextMessage
			}
		}
		end := min(current.offset+limits.MaxFrameBytes-maxFragmentHeaderBytes, len(current.payload))
		var fragment []byte
		if err == nil {
			fragment, err = encodeEndpointFragmentTo(fragmentBuffer, current.id, len(current.payload), current.offset, current.payload[current.offset:end], limits.MaxFrameBytes)
		}
		if err == nil {
			writeCtx, cancel := context.WithTimeout(e.transportCtx, e.options.LeaseTTL)
			var stop func() bool
			if write.ctx.Done() != nil {
				stop = context.AfterFunc(write.ctx, cancel)
			}
			write.sentAt = time.Now()
			if write.frame.observation != nil {
				write.frame.observation.duration("queue", write.sentAt.Sub(write.observationReady))
			}
			err = e.conn.Write(writeCtx, fragment)
			if observed := write.frame.observation; observed != nil {
				observed.add("write", write.sentAt)
				write.observationReady = time.Now()
				observed.mu.Lock()
				if err == nil {
					observed.sent += len(fragment)
				}
				observed.mu.Unlock()
			}
			if err == nil {
				err = writeCtx.Err()
			}
			if stop != nil {
				stop()
			}
			cancel()
		}
		if err != nil {
			e.completeWrite(*write, err)
			current = nil
			e.fail(err)
			return
		}
		fragmentBuffer = fragment[:0]
		if control != nil {
			controlBurst++
		} else {
			controlBurst = 0
		}
		current.offset = end
		if end == len(current.payload) {
			e.completeWrite(*write, nil)
		} else {
			data = append(data, current)
		}
		current = nil
	}
}

func (e *Endpoint) completeWrite(write endpointWrite, err error) {
	if err == nil && !write.frame.Reply {
		switch write.frame.Kind {
		case "bind", "call", "drop", "close":
			e.mu.Lock()
			if pending, ok := e.pending[write.frame.ID]; ok && !pending.abandoned && e.outboundOperations != nil {
				e.outboundOperations[write.frame.ID] = write.sentAt.Add(e.peerLeaseDurationLocked())
			}
			e.mu.Unlock()
		}
	}
	if write.control {
		e.mu.Lock()
		e.queuedControlBytes -= len(write.payload)
		e.mu.Unlock()
	} else {
		e.releaseQueuedWrite(len(write.payload))
	}
	e.options.Budget.release(len(write.payload), 0)
	if write.done != nil {
		write.done <- err
	}
}

func (e *Endpoint) releaseQueuedWrite(size int) {
	e.mu.Lock()
	e.queuedWriteBytes -= size
	e.mu.Unlock()
}

func (e *Endpoint) outboundLimitSnapshot() Limits {
	e.mu.Lock()
	limits := e.outboundLimits
	e.mu.Unlock()
	return limits
}
