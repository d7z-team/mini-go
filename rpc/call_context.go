package rpc

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"
)

// Metadata is caller-supplied call context. It never authenticates PeerInfo.
type Metadata map[string]string

type (
	metadataKey         struct{}
	responseMetadataKey struct{}
	responseMetadata    struct {
		mu                sync.Mutex
		headers, trailers Metadata
	}
)

// WithMetadata copies request metadata into ctx.
func WithMetadata(ctx context.Context, metadata Metadata) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, metadataKey{}, Metadata(cloneLabels(metadata)))
}

// RequestMetadata returns an independent copy of the call's request metadata.
func RequestMetadata(ctx context.Context) Metadata {
	if ctx == nil {
		return nil
	}
	metadata, _ := ctx.Value(metadataKey{}).(Metadata)
	return Metadata(cloneLabels(metadata))
}

// SetResponseMetadata replaces response headers and trailers for this invocation.
func SetResponseMetadata(ctx context.Context, headers, trailers Metadata) error {
	if err := validateMetadata(headers); err != nil {
		return err
	}
	if err := validateMetadata(trailers); err != nil {
		return err
	}
	if _, reserved := ctx.Value(deliveryKey{}).(delivery); reserved && (len(headers) > 0 || len(trailers) > 0) {
		return errReplyCapacity
	}
	state, _ := ctx.Value(responseMetadataKey{}).(*responseMetadata)
	if state == nil {
		if len(headers) == 0 && len(trailers) == 0 {
			return nil
		}
		return StatusError{Code: CodeFailedPrecondition, Message: "rpc response context is unavailable"}
	}
	state.mu.Lock()
	state.headers, state.trailers = Metadata(cloneLabels(headers)), Metadata(cloneLabels(trailers))
	state.mu.Unlock()
	return nil
}

// Explicit result or status fields take precedence independently. Context
// metadata was validated and copied when the handler set it.
func (m *responseMetadata) apply(headers, trailers *Metadata) error {
	if err := validateMetadata(*headers); err != nil {
		return err
	}
	if err := validateMetadata(*trailers); err != nil {
		return err
	}
	if m != nil {
		m.mu.Lock()
		if len(*headers) == 0 {
			*headers = cloneLabels(m.headers)
		}
		if len(*trailers) == 0 {
			*trailers = cloneLabels(m.trailers)
		}
		m.mu.Unlock()
	}
	return nil
}

func validateMetadata(metadata Metadata) error {
	bytes := 0
	if len(metadata) > 64 {
		return StatusError{Code: CodeResourceExhausted, Message: "rpc metadata entry limit exceeded"}
	}
	for key, value := range metadata {
		if key == "" || !utf8.ValidString(value) {
			return StatusError{Code: CodeInvalidArgument, Message: "invalid rpc metadata"}
		}
		for _, ch := range key {
			if ch != '-' && ch != '_' && ch != '.' && !(ch >= 'a' && ch <= 'z') && !(ch >= '0' && ch <= '9') {
				return StatusError{Code: CodeInvalidArgument, Message: "invalid rpc metadata key"}
			}
		}
		bytes += len(key) + len(value)
	}
	if bytes > 16<<10 {
		return StatusError{Code: CodeResourceExhausted, Message: "rpc metadata byte limit exceeded"}
	}
	return nil
}

// CallEvent describes one RPC invocation. Observer callbacks may run concurrently.
type CallEvent struct {
	// Phase is call or decision. A provisional result emits its decision separately.
	Phase                       string
	SessionID, CallID, ResultID uint64
	Method                      Method
	Side                        string
	Duration                    time.Duration
	Code                        Code
	RequestBytes, ResponseBytes int
	// SentBytes counts physical MRPC bytes, excluding transport headers.
	SentBytes int
	Stages    CallStages
}

// CallStages contains local measured work. Wait includes peer processing.
type CallStages struct {
	Encode, Queue, Write, Wait, Decode, Handler, Decision time.Duration
}

type (
	observationKey  struct{}
	callObservation struct {
		mu     sync.Mutex
		stages CallStages
		sent   int
		id     uint64
	}
)

func observation(ctx context.Context) *callObservation {
	if ctx == nil {
		return nil
	}
	value, _ := ctx.Value(observationKey{}).(*callObservation)
	return value
}

func (o *callObservation) start() time.Time {
	if o == nil {
		return time.Time{}
	}
	return time.Now()
}

func (o *callObservation) add(phase string, started time.Time) {
	if o == nil || started.IsZero() {
		return
	}
	o.duration(phase, time.Since(started))
}

func (o *callObservation) duration(phase string, duration time.Duration) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch phase {
	case "encode":
		o.stages.Encode += duration
	case "queue":
		o.stages.Queue += duration
	case "write":
		o.stages.Write += duration
	case "wait":
		o.stages.Wait += duration
	case "decode":
		o.stages.Decode += duration
	case "handler":
		o.stages.Handler += duration
	case "decision":
		o.stages.Decision += duration
	}
}

func (o *callObservation) event(event CallEvent) CallEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	event.Stages = o.stages
	event.SentBytes = o.sent
	if event.CallID == 0 {
		event.CallID = o.id
	}
	return event
}

// CallObserver receives completed invocations without a mandatory telemetry dependency.
type CallObserver func(CallEvent)
