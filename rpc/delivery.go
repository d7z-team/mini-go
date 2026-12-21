package rpc

import (
	"context"
	"math"
	"math/bits"
	"sync"
)

// DeliveryPolicy is fixed at bind time. Zero means no extra limit or reservation.
type DeliveryPolicy interface {
	DeliveryLimits(Method) (argumentBytes, replyBytes int)
}

func (s *RouteSet) DeliveryLimits(m Method) (int, int) { return s.argumentBytes, s.replies[m] }

type (
	deliveryKey struct{}
	delivery    struct {
		schema  *Schema
		bytes   int
		storage *resourceStorage
	}
)

// A forwarded invocation can narrow its parent's grant, but must keep the
// same type table so the encoded length is valid on every hop.
func (s *RouteSet) prepareDelivery(ctx context.Context, call *Call, want int) (delivery, error) {
	grant, inherited := ctx.Value(deliveryKey{}).(delivery)
	schema := s.schema
	if inherited {
		if grant.schema != nil && grant.schema.identity != schema.identity {
			return delivery{}, StatusError{Code: CodeFailedPrecondition, Message: "reserved reply requires the same type table"}
		}
		if grant.schema != nil && grant.schema.limits != schema.limits {
			narrow := *schema
			narrow.limits = minLimits(schema.limits, grant.schema.limits)
			schema = &narrow
		}
		want = min(want, grant.bytes)
	}
	if want <= 0 {
		return delivery{}, errReplyCapacity
	}
	if call.Encoded != nil && call.Encoded.schema != schema {
		converted, err := schema.Convert(call.Encoded)
		if err != nil {
			return delivery{}, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
		}
		call.Encoded = converted
	}
	if grant.storage == nil {
		grant.storage = &s.storage
	}
	grant.schema, grant.bytes = schema, min(want, schema.limits.MaxMessageBytes)
	return grant, nil
}

var errReplyCapacity = StatusError{Code: CodeResourceExhausted, Message: "insufficient RPC reply capacity"}

// Resource lookahead must not consume the window needed to send the page
// that precedes it. All handles on a session share one message of storage.
type resourceStorage struct {
	mu     sync.Mutex
	bytes  int
	shared *Budget
}

// RetainBytes charges data kept by a resource across calls. The resource
// must release the charge on consumption, repositioning or close.
func RetainBytes(ctx context.Context, n int) (func(), error) {
	d, _ := ctx.Value(deliveryKey{}).(delivery)
	storage := d.storage
	if n < 0 {
		return nil, errReplyCapacity
	}
	if storage == nil || n == 0 {
		return func() {}, nil
	}
	storage.mu.Lock()
	defer storage.mu.Unlock()
	if n > d.schema.limits.MaxMessageBytes-storage.bytes || !storage.shared.acquire(n, 0) {
		return nil, errReplyCapacity
	}
	storage.bytes += n
	return sync.OnceFunc(func() {
		storage.mu.Lock()
		storage.bytes -= n
		storage.shared.release(n, 0)
		storage.mu.Unlock()
	}), nil
}

// CallSchema returns the binding vocabulary for dynamic resource adapters.
func CallSchema(ctx context.Context) (*Schema, error) {
	if d, ok := ctx.Value(deliveryKey{}).(delivery); ok && d.schema != nil {
		return d.schema, nil
	}
	if exporter, ok := ctx.Value(callExporterKey{}).(*routeExporter); ok {
		return exporter.routes.schema, nil
	}
	return NewSchema(nil, Limits{})
}

// ReplyLimits reports the usable encoded value budget for this invocation.
func ReplyLimits(ctx context.Context) Limits {
	if d, ok := ctx.Value(deliveryKey{}).(delivery); ok && d.schema != nil {
		l := d.schema.limits
		l.MaxMessageBytes = min(l.MaxMessageBytes, d.bytes)
		return l
	}
	schema, _ := CallSchema(ctx)
	return schema.limits
}

func rawPrefix(n int) int { return (bits.Len(uint(n)|1) + 6) / 7 }

// replySize bounds the envelope before adding the length prefix and value.
func replySize(header, n, limit int) int {
	prefix := rawPrefix(n)
	if n > limit-header-prefix {
		return limit
	}
	return header + prefix + n
}

// RawCapacity returns the largest value that fits with its length prefix.
func RawCapacity(space int) int {
	if space <= 0 {
		return 0
	}
	n := space - 1
	for rawPrefix(n) > space-n {
		n--
	}
	return n
}

func (s *RouteSet) encodeDelivery(methods []Method) []byte {
	var w wireEncoder
	w.Uint(uint64(s.argumentBytes))
	w.Uint(uint64(len(s.replies)))
	for i, m := range methods {
		if n := s.replies[m]; n > 0 {
			w.Uint(uint64(i))
			w.Uint(uint64(n))
		}
	}
	return w.data
}

func (s *RouteSet) decodeDelivery(data []byte, methods []Method) error {
	bad := StatusError{Code: CodeProtocol, Message: "invalid RPC binding delivery limits"}
	r := newWireDecoder(data, len(data))
	args, err := r.Uint()
	if err != nil || args == 0 || args > math.MaxInt {
		return bad
	}
	s.argumentBytes = min(s.argumentBytes, int(args))
	count, err := r.Uint()
	if err != nil || count > uint64(len(methods)) {
		return bad
	}
	if count > 0 {
		s.replies = make(map[Method]int, count)
	}
	for range count {
		slot, err := r.Uint()
		if err != nil || slot >= uint64(len(methods)) {
			return bad
		}
		m := methods[slot]
		n, err := r.Uint()
		if err != nil || n == 0 || n > math.MaxInt || !m.Final || s.replies[m] != 0 {
			return bad
		}
		s.replies[m] = min(int(n), s.schema.limits.MaxMessageBytes)
	}
	if r.Done() != nil {
		return bad
	}
	return nil
}
