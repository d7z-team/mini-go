package rpc

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/d7z-team/mini-go/ffi"
)

// QueryOptional reads a single parameterless data method through an open
// session during instance setup. A missing binding returns a zero receipt
// time. A failed call is always an error. The caller must shut down the
// session on failure, including when a canceled binding is still in flight.
func QueryOptional(ctx context.Context, session ffi.Session, contract Contract, maxBytes int64) ([]Value, time.Time, error) {
	if len(contract.Methods) != 1 || !contract.Methods[0].Final || contract.Methods[0].ResourceTypeHash != "" {
		return nil, time.Time{}, errors.New("expected a single MRPC data method")
	}
	schema, err := NewSchema(contract.ValueTypes, Limits{})
	if err != nil {
		return nil, time.Time{}, err
	}
	args, err := schema.Encode(nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	binding, err := exchangeFFI(ctx, session, maxBytes, ffiRequest{Operation: "open", Contract: contract})
	if code, _ := CodeOf(err); code == CodeUnimplemented {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	reply, err := exchangeFFI(ctx, session, maxBytes, ffiRequest{Operation: "call_data", Lease: binding.Lease, Method: contract.Methods[0], Payload: args})
	received := time.Now()
	if err != nil {
		return nil, time.Time{}, err
	}
	if _, err = exchangeFFI(ctx, session, maxBytes, ffiRequest{Operation: "close", Lease: binding.Lease}); err != nil {
		return nil, time.Time{}, err
	}
	values, err := schema.Decode(reply.Payload)
	return values, received, err
}

// Start can complete inline. Cancellation competes with the reply, and the
// session must reclaim any result arriving after the waiter has gone.
func exchangeFFI(ctx context.Context, session ffi.Session, maxBytes int64, request ffiRequest) (ffiResponse, error) {
	if err := ctx.Err(); err != nil {
		return ffiResponse{}, err
	}
	request.Version = FFIProtocol
	payload := encodeFFIRequest(request)
	size := int64(len(FFIRoute) + len(payload))
	if size > maxBytes {
		return ffiResponse{}, errReplyCapacity
	}
	ready := make(chan ffi.Result, 1)
	var once sync.Once
	complete := func(result ffi.Result) {
		delivered := false
		once.Do(func() {
			ready <- result
			delivered = true
		})
		if !delivered && result.Discard != nil {
			result.Discard()
		}
	}
	call, err := session.Start(ctx, ffi.Request{Route: FFIRoute, Payload: payload}, complete)
	if err != nil {
		return ffiResponse{}, err
	}
	stop := context.AfterFunc(ctx, func() {
		complete(ffi.Result{Err: ctx.Err()})
		if call != nil {
			call.Cancel()
		}
	})
	result := <-ready
	stop()
	err = result.Err
	if cause := ctx.Err(); cause != nil {
		err = cause
	}
	if err == nil && int64(len(result.Payload)) > maxBytes-size {
		err = errReplyCapacity
	}
	var reply ffiResponse
	if err == nil {
		reply, err = decodeFFIResponse(result.Payload)
	}
	if err == nil && reply.Version != FFIProtocol {
		err = errors.New("invalid MRPC response version")
	}
	if err == nil && reply.Code != "" {
		err = StatusError{Code: reply.Code, Message: reply.Message}
	}
	if err != nil && result.Discard != nil {
		result.Discard()
	}
	return reply, err
}
