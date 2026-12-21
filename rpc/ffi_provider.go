package rpc

import (
	"context"
	"errors"
	"sync"
)

type ffiProviderEvent struct {
	kind     string
	id       uint64
	method   Method
	receiver *ResourceRef
	payload  []byte
}

type ffiProviderOutcome struct {
	values  []Value
	encoded *EncodedValues
	err     error
}

type ffiProviderCall struct {
	result    chan ffiProviderOutcome
	queued    bool
	accepted  bool
	canceled  bool
	responded bool
}

const ffiProviderQueueCapacity = 64

// ffiProvider is a pull-based proxy. Host callers enqueue work and generated
// Mini-Go code receives it through accept/respond FFI operations.
type ffiProvider struct {
	contract Contract
	limits   Limits
	schema   *Schema
	name     string

	mu       sync.Mutex
	closed   bool
	nextCall uint64
	waiters  int
	pending  map[uint64]*ffiProviderCall
	events   chan ffiProviderEvent
	canceled []uint64
	cancel   chan struct{}
	done     chan struct{}
	release  func() error
}

func (b *ffiSession) openProvider(ctx context.Context, name string, contract Contract) (uint64, error) {
	if b.publish == nil {
		return 0, StatusError{Code: CodeUnavailable, Message: "MRPC provider publication is not configured"}
	}
	if err := b.reserveLease(); err != nil {
		return 0, err
	}
	reserved := true
	defer func() {
		if reserved {
			b.releaseLeaseReservation()
		} else {
			b.constructors.Done()
		}
	}()
	normalized, err := normalizeContract(contract, b.limits.MaxMethods)
	if err != nil {
		return 0, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
	}
	provider := &ffiProvider{
		contract: normalized, limits: b.limits, name: name,
		pending: make(map[uint64]*ffiProviderCall),
		events:  make(chan ffiProviderEvent, min(b.limits.MaxPendingCalls, ffiProviderQueueCapacity)),
		cancel:  make(chan struct{}, 1), done: make(chan struct{}),
	}
	provider.schema, err = NewSchema(normalized.ValueTypes, b.limits)
	if err != nil {
		return 0, err
	}
	release, err := b.publish(ctx, provider)
	if err != nil {
		return 0, statusError(err)
	}
	provider.release = release
	if err := ctx.Err(); err != nil {
		_ = provider.close()
		return 0, statusError(err)
	}
	lease, err := b.commitLease(nil, provider)
	reserved = false
	if err != nil {
		_ = provider.close()
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		_ = b.closeBinding(context.Background(), lease, true)
		return 0, statusError(err)
	}
	return lease, nil
}

func (b *ffiSession) acceptProvider(ctx context.Context, lease uint64) (ffiProviderEvent, error) {
	b.mu.Lock()
	provider := b.providers[lease]
	closed := b.closed
	b.mu.Unlock()
	if closed || provider == nil {
		return ffiProviderEvent{}, StatusError{Code: CodeUnavailable, Message: "MRPC provider lease is closed"}
	}
	return provider.accept(ctx)
}

func (b *ffiSession) respondProvider(lease, requestID uint64, payload []byte, code Code, message string) error {
	b.mu.Lock()
	provider := b.providers[lease]
	closed := b.closed
	b.mu.Unlock()
	if closed || provider == nil {
		return StatusError{Code: CodeUnavailable, Message: "MRPC provider lease is closed"}
	}
	return provider.respond(requestID, payload, code, message)
}

func (p *ffiProvider) RPCContract() Contract { return cloneContract(p.contract) }

func (p *ffiProvider) RPCProviderID() string { return p.name }

func (p *ffiProvider) BindRPC(ctx context.Context, request BindRequest) (ProviderLease, error) {
	contract, err := normalizeContract(request.Contract, p.limits.MaxMethods)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
	}
	if err := CheckMethodSupport(p.contract.Methods, contract.Methods); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, statusError(err)
	}
	available := make(map[Method]struct{}, len(contract.Methods))
	for _, method := range contract.Methods {
		available[method] = struct{}{}
	}
	return &ffiProviderLease{provider: p, methods: available}, nil
}

type ffiProviderLease struct {
	mu       sync.Mutex
	provider *ffiProvider
	methods  map[Method]struct{}
}

func (l *ffiProviderLease) Invoke(ctx context.Context, method Method, arguments []Value) (*ProviderResult, error) {
	result, err := l.invoke(ctx, method, arguments, nil)
	if err == nil && result.Encoded != nil {
		result.Values, err = result.Encoded.Values()
		result.Encoded = nil
	}
	return result, err
}

func (l *ffiProviderLease) InvokeEncoded(ctx context.Context, method Method, arguments *EncodedValues) (*ProviderResult, error) {
	return l.invoke(ctx, method, nil, arguments)
}

func (l *ffiProviderLease) invoke(ctx context.Context, method Method, values []Value, encoded *EncodedValues) (*ProviderResult, error) {
	l.mu.Lock()
	provider := l.provider
	_, available := l.methods[method]
	l.mu.Unlock()
	if provider == nil || !available {
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider method is unavailable"}
	}
	return provider.invoke(ctx, method, nil, values, encoded)
}

func (l *ffiProviderLease) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.provider = nil
	l.methods = nil
	l.mu.Unlock()
	return nil
}

func (p *ffiProvider) invoke(ctx context.Context, method Method, receiver *ResourceRef, arguments []Value, encoded *EncodedValues) (*ProviderResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	if encoded == nil {
		encoded, err = p.schema.EncodeValues(arguments)
		if err != nil {
			return nil, err
		}
	}
	encoded, err = encoded.MapResources(func(ref ResourceRef) (ResourceRef, error) {
		resource, err := Resolve(ctx, ref)
		if err != nil {
			return ResourceRef{}, err
		}
		guest, ok := resource.(*guestProviderResource)
		if !ok || guest.provider != p {
			return ResourceRef{}, StatusError{Code: CodeInvalidArgument, Message: "resource belongs to another MRPC provider"}
		}
		return guest.ref, nil
	})
	if err == nil {
		encoded, err = p.schema.Convert(encoded)
	}
	if err != nil {
		return nil, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
	}
	payload := encoded.data
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
	}
	if len(p.pending) >= p.limits.MaxPendingCalls || p.nextCall == ^uint64(0) {
		p.mu.Unlock()
		return nil, StatusError{Code: CodeResourceExhausted, Message: "MRPC guest pending call limit exceeded"}
	}
	p.nextCall++
	id := p.nextCall
	call := &ffiProviderCall{result: make(chan ffiProviderOutcome, 1)}
	p.pending[id] = call
	p.mu.Unlock()
	var receiverCopy *ResourceRef
	if receiver != nil {
		cloned := *receiver
		receiverCopy = &cloned
	}
	event := ffiProviderEvent{kind: "call", id: id, method: method, receiver: receiverCopy, payload: payload}
	select {
	case p.events <- event:
		p.mu.Lock()
		if pending := p.pending[id]; pending != nil {
			pending.queued = true
		}
		p.mu.Unlock()
	case <-p.done:
		p.removePending(id)
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
	case <-ctx.Done():
		p.removePending(id)
		return nil, statusError(ctx.Err())
	}
	select {
	case outcome := <-call.result:
		p.removePending(id)
		return p.providerResult(ctx, outcome)
	case <-p.done:
		p.removePending(id)
		return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
	case <-ctx.Done():
		if p.cancelPending(id) {
			return nil, statusError(ctx.Err())
		}
		select {
		case outcome := <-call.result:
			p.removePending(id)
			return p.providerResult(ctx, outcome)
		case <-p.done:
			p.removePending(id)
			return nil, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
		}
	}
}

func (p *ffiProvider) providerResult(ctx context.Context, outcome ffiProviderOutcome) (*ProviderResult, error) {
	if outcome.err != nil {
		return nil, outcome.err
	}
	refs := valueReferences(outcome.values, outcome.encoded)
	if len(refs) == 0 {
		return &ProviderResult{Values: outcome.values, Encoded: outcome.encoded}, nil
	}
	transferred := make(map[ResourceRef]Value)
	if exporter, ok := ctx.Value(callExporterKey{}).(*routeExporter); ok {
		routes := exporter.routes
		routes.mu.Lock()
		for id, entry := range routes.resources {
			if guest, ok := entry.resource.(*guestProviderResource); ok {
				guest.mu.Lock()
				// Existing ownership includes provisional and closing resources.
				if guest.provider == p {
					transferred[guest.ref] = Value{Type: entry.typeHash, Resource: &ResourceRef{Epoch: routes.epoch, ObjectID: id, TypeHash: entry.typeHash}}
				}
				guest.mu.Unlock()
			}
		}
		routes.mu.Unlock()
	}
	for index, guestRef := range refs {
		if _, ok := transferred[guestRef]; ok {
			continue
		}
		exported, err := Export(ctx, &guestProviderResource{provider: p, ref: guestRef}, guestRef.TypeHash)
		if err != nil {
			for _, ref := range refs[index:] {
				if _, ok := transferred[ref]; ok {
					continue
				}
				transferred[ref] = Value{}
				resource := &guestProviderResource{provider: p, ref: ref}
				err = errors.Join(err, resource.Close(context.Background()))
			}
			return nil, err
		}
		transferred[guestRef] = exported
	}
	if outcome.encoded != nil {
		encoded, err := outcome.encoded.MapResources(func(ref ResourceRef) (ResourceRef, error) { return *transferred[ref].Resource, nil })
		return &ProviderResult{Encoded: encoded}, err
	}
	for index, value := range outcome.values {
		if value.Resource != nil {
			outcome.values[index] = transferred[*value.Resource]
		}
	}
	return &ProviderResult{Values: outcome.values}, nil
}

func (p *ffiProvider) accept(ctx context.Context) (ffiProviderEvent, error) {
	p.mu.Lock()
	if p.waiters >= p.limits.MaxPendingCalls {
		p.mu.Unlock()
		return ffiProviderEvent{}, StatusError{Code: CodeResourceExhausted, Message: "MRPC provider accept limit exceeded"}
	}
	p.waiters++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.waiters--
		p.mu.Unlock()
	}()
	for {
		p.mu.Lock()
		closed := p.closed
		var canceled uint64
		if len(p.canceled) != 0 {
			canceled = p.canceled[0]
			p.canceled[0] = 0
			p.canceled = p.canceled[1:]
			if len(p.canceled) == 0 {
				p.canceled = nil
			}
		}
		call := p.pending[canceled]
		if call != nil && call.canceled {
			delete(p.pending, canceled)
		}
		p.mu.Unlock()
		if closed {
			return ffiProviderEvent{}, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
		}
		if call != nil && call.canceled {
			return ffiProviderEvent{kind: "cancel", id: canceled}, nil
		}
		select {
		case <-p.cancel:
			continue
		case event := <-p.events:
			p.mu.Lock()
			call := p.pending[event.id]
			if event.kind == "call" && call != nil {
				if call.canceled {
					delete(p.pending, event.id)
					event = ffiProviderEvent{kind: "cancel", id: event.id}
				} else {
					call.accepted = true
				}
			}
			closed = p.closed
			p.mu.Unlock()
			if closed {
				return ffiProviderEvent{}, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
			}
			return event, nil
		case <-p.done:
			return ffiProviderEvent{}, StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}
		case <-ctx.Done():
			return ffiProviderEvent{}, statusError(ctx.Err())
		}
	}
}

func (p *ffiProvider) respond(id uint64, payload []byte, code Code, message string) error {
	p.mu.Lock()
	call := p.pending[id]
	if call == nil || call.responded {
		p.mu.Unlock()
		return StatusError{Code: CodeNotFound, Message: "MRPC guest request is no longer pending"}
	}
	if call.canceled {
		p.mu.Unlock()
		return StatusError{Code: CodeCanceled, Message: "MRPC guest request was canceled"}
	}
	call.responded = true
	p.mu.Unlock()
	outcome := ffiProviderOutcome{}
	if code != "" {
		outcome.err = StatusError{Code: code, Message: message}
	} else {
		values, err := p.schema.parseOwned(payload)
		if err != nil {
			outcome.err = StatusError{Code: CodeProtocol, Message: err.Error()}
		} else {
			outcome.encoded = values
		}
	}
	call.result <- outcome
	return nil
}

func (p *ffiProvider) cancelPending(id uint64) bool {
	p.mu.Lock()
	call := p.pending[id]
	if call == nil || call.canceled {
		p.mu.Unlock()
		return false
	}
	if call.responded {
		p.mu.Unlock()
		return false
	}
	call.canceled = true
	if !call.queued {
		delete(p.pending, id)
		p.mu.Unlock()
		return true
	}
	accepted := call.accepted
	if accepted {
		p.canceled = append(p.canceled, id)
	}
	p.mu.Unlock()
	if accepted {
		select {
		case p.cancel <- struct{}{}:
		default:
		}
	}
	return true
}

func (p *ffiProvider) removePending(id uint64) bool {
	p.mu.Lock()
	_, ok := p.pending[id]
	delete(p.pending, id)
	p.mu.Unlock()
	return ok
}

func (p *ffiProvider) close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	close(p.done)
	pending := p.pending
	p.pending = nil
	p.canceled = nil
	release := p.release
	p.release = nil
	p.mu.Unlock()
	closed := ffiProviderOutcome{err: StatusError{Code: CodeUnavailable, Message: "MRPC guest provider is closed"}}
	for _, call := range pending {
		if !call.responded && !call.canceled {
			call.result <- closed
		}
	}
	if release != nil {
		return release()
	}
	return nil
}
