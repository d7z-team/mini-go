// Package streamio bounds the standard stream adapters before any I/O.
package streamio

import (
	"context"
	"strings"

	"github.com/d7z-team/mini-go/rpc"
)

const (
	Chunk           = 256 << 10
	DiagnosticBytes = 64
)

var ErrCapacity = rpc.StatusError{Code: rpc.CodeResourceExhausted, Message: "RPC stream reply does not fit"}

// Capacity measures the actual type table, tuple and worst-case fault. For
// writes the only variable output is the signed count.
func Capacity(ctx context.Context, read bool, fault func(*rpc.ValueEncoder) error) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	schema, err := rpc.CallSchema(ctx)
	if err != nil {
		return 0, err
	}
	w := schema.Encoder(2)
	if read {
		w.Begin("[]uint8", rpc.ValueBytes)
	} else {
		w.Begin("int64", rpc.ValueInt)
		w.Int(1<<63 - 1)
	}
	w.End()
	if fault(w) != nil || w.Err() != nil {
		return 0, ErrCapacity
	}
	left := rpc.ReplyLimits(ctx).MaxMessageBytes - w.EncodedSize()
	if left < 0 || read && left < 2 {
		return 0, ErrCapacity
	}
	return min(Chunk, rpc.RawCapacity(left)), nil
}

// Diagnostic bounds arbitrary backend messages, including non-UTF-8 bytes.
func Diagnostic(message string) string {
	if len(message) <= DiagnosticBytes {
		return message
	}
	return strings.Clone(message[:DiagnosticBytes])
}
