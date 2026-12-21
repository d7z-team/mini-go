package rpc

import (
	"context"

	"github.com/d7z-team/mini-go/ffi"
)

type ffiWorkKey struct{}

type ffiWork struct {
	size            int
	control, accept bool
}

// The session lock covers admission and release. A parked accept never
// consumes the work permit needed to call or respond to a guest provider.
func (w *ffiWork) admit(b *ffiSession, op string) bool {
	switch op {
	case "respond", "release", "close", "close_provider", "accept_result", "discard_result":
		if b.controls >= b.limits.MaxPendingControls || w.size > b.limits.MaxInFlightBytes-b.controlBytes || !b.budget.acquireControl(w.size) {
			return false
		}
		b.controls++
		b.controlBytes += w.size
		w.control = true
	case "accept":
		if b.accepts >= b.limits.MaxBindings || w.size > b.limits.MaxInFlightBytes-b.workBytes-b.resultBytes || !b.budget.acquire(w.size, 0) {
			return false
		}
		b.accepts++
		b.workBytes += w.size
		w.accept = true
	default:
		if b.activeCalls >= b.limits.MaxPendingCalls || w.size > b.limits.MaxInFlightBytes-b.workBytes-b.resultBytes || !b.budget.acquire(w.size, 1) {
			return false
		}
		b.activeCalls++
		b.workBytes += w.size
	}
	return true
}

func (w *ffiWork) release(b *ffiSession) {
	calls := 0
	switch {
	case w.control:
		b.controls--
		b.controlBytes -= w.size
	case w.accept:
		b.accepts--
		b.workBytes -= w.size
	default:
		b.activeCalls--
		b.workBytes -= w.size
		calls = 1
	}
	b.budget.release(w.size, calls)
}

// The host takes its share first. The VM can shrink the reservation, so
// return any difference before entering the provider.
func (b *ffiSession) reserveReply(ctx context.Context, routes *RouteSet, work *ffiWork, want int) (context.Context, error) {
	size := replySize(ffiResponseHeader, want, b.limits.MaxMessageBytes)
	if work != nil {
		b.mu.Lock()
		size = b.budget.reserveUpTo(min(size, b.limits.MaxInFlightBytes-b.workBytes-b.resultBytes))
		work.size += size
		b.workBytes += size
		b.mu.Unlock()
	}
	grant := ffi.ReserveReply(ctx, size)
	if work != nil && grant < size {
		b.mu.Lock()
		work.size -= size - grant
		b.workBytes -= size - grant
		b.budget.release(size-grant, 0)
		b.mu.Unlock()
	}
	limit := RawCapacity(grant - ffiResponseHeader)
	if limit == 0 {
		return nil, errReplyCapacity
	}
	schema := *routes.schema
	schema.limits = minLimits(schema.limits, b.limits)
	return context.WithValue(ctx, deliveryKey{}, delivery{schema: &schema, bytes: limit, storage: &b.storage}), nil
}
