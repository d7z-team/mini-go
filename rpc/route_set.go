package rpc

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Route is one method bound to a RouteSet.
type Route struct {
	set    *RouteSet
	method Method
}

func (r Route) Method() Method { return r.method }

// RouteSet returns the owner of this bound route.
func (r Route) RouteSet() *RouteSet { return r.set }

func (r Route) Call(ctx context.Context, receiver *ResourceRef, arguments []Value) (*Result, error) {
	if r.set == nil {
		return nil, StatusError{Code: CodeUnavailable, Message: "rpc route is not bound"}
	}
	return r.set.Call(ctx, Call{Method: r.method, Receiver: receiver, Arguments: arguments})
}

// RouteSet owns bound methods, calls, and resources for one routing epoch.
type RouteSet struct {
	storage                resourceStorage
	mu                     sync.Mutex
	callContext            context.Context
	cancelCalls            context.CancelFunc
	calls                  sync.WaitGroup
	epoch                  uint64
	limits                 Limits
	schema                 *Schema
	state                  routeSetState
	nextCall               uint64
	nextResource           uint64
	pendingCalls           int
	methods                map[Method]uint64
	argumentBytes          int
	replies                map[Method]int
	services               map[string]ProviderLease
	resources              map[uint64]*providerResource
	handles                map[uint64]*ResourceHandle
	resourceCloses         map[uint64]*resourceClose
	pendingResults         map[*Result]struct{}
	resourceOrder          []uint64
	provisionalResources   map[uint64][]uint64
	remote                 *remoteBinding
	remoteResources        map[uint64]ResourceRef
	pendingRemoteResources map[uint64]ResourceRef
	cleanupDone            chan struct{}
	cleanupErr             error
}

type providerResource struct {
	resource   Resource
	typeHash   string
	active     bool
	borrowed   int
	borrowDone chan struct{}
}

// resourceBorrowScope identifies resources borrowed by one local handler.
// It is attached to the handler context so a resource can reject a
// synchronous Close from its own invocation before waiting on itself.
type resourceBorrowScope struct {
	routes    *RouteSet
	resources map[uint64]struct{}
	active    bool // protected by routes.mu
}

type resourceBorrowScopeKey struct{}

type routeSetState uint8

const (
	routeSetOpen routeSetState = iota
	routeSetDraining
	routeSetCleaning
	routeSetClosed
)

func (state routeSetState) acceptsServiceCalls() bool { return state == routeSetOpen }

func (state routeSetState) acceptsResourceCalls() bool { return state < routeSetCleaning }

func newRouteSet(epoch uint64, schema *Schema, methods []Method, services map[string]ProviderLease) *RouteSet {
	callContext, cancelCalls := context.WithCancel(context.Background())
	limits := schema.limits
	routes := &RouteSet{
		epoch: epoch, limits: limits, schema: schema, callContext: callContext, cancelCalls: cancelCalls,
		methods: make(map[Method]uint64, len(methods)), argumentBytes: limits.MaxMessageBytes, services: services,
		resources: make(map[uint64]*providerResource), provisionalResources: make(map[uint64][]uint64),
		pendingResults:  make(map[*Result]struct{}),
		remoteResources: make(map[uint64]ResourceRef), pendingRemoteResources: make(map[uint64]ResourceRef),
		cleanupDone: make(chan struct{}),
	}
	for slot, method := range methods {
		routes.methods[method] = uint64(slot)
	}
	return routes
}

type remoteBinding struct {
	call  func(context.Context, Call) (*Result, error)
	drop  func(context.Context, ResourceRef) error
	close func() error
}

func newRemoteRouteSet(epoch uint64, schema *Schema, methods []Method, remote *remoteBinding) *RouteSet {
	routes := newRouteSet(epoch, schema, methods, nil)
	routes.remote = remote
	return routes
}

func (s *RouteSet) Epoch() uint64 {
	if s == nil {
		return 0
	}
	return s.epoch
}

// Schema is the immutable vocabulary and limits fixed by this binding.
func (s *RouteSet) Schema() *Schema { return s.schema }

func (s *RouteSet) Route(method Method) (Route, error) {
	if s == nil {
		return Route{}, StatusError{Code: CodeUnavailable, Message: "rpc route set is nil"}
	}
	if err := validateMethod(method); err != nil {
		return Route{}, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
	}
	s.mu.Lock()
	_, ok := s.methods[method]
	available := s.state.acceptsResourceCalls()
	if method.ResourceTypeHash == "" {
		available = s.state.acceptsServiceCalls()
	}
	s.mu.Unlock()
	if !available || !ok {
		return Route{}, StatusError{Code: CodeUnavailable, Message: "rpc method is not bound: " + method.ID}
	}
	return Route{set: s, method: method}, nil
}

func (s *RouteSet) Call(ctx context.Context, call Call) (*Result, error) {
	if s == nil {
		return nil, StatusError{Code: CodeUnavailable, Message: "rpc route set is nil"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, statusError(err)
	}
	if headers, _ := ctx.Value(metadataKey{}).(Metadata); len(headers) > 0 {
		if err := validateMetadata(headers); err != nil {
			return nil, err
		}
	}
	if err := validateCallValues(call.Arguments, call.Encoded, s.limits); err != nil {
		code := CodeInvalidArgument
		if errors.Is(err, errValueLimit) {
			code = CodeResourceExhausted
		}
		return nil, StatusError{Code: code, Message: err.Error()}
	}
	var grant delivery
	if want := s.replies[call.Method]; want > 0 {
		var err error
		grant, err = s.prepareDelivery(ctx, &call, want)
		if err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, deliveryKey{}, grant)
	}
	metadata, _ := ctx.Value(responseMetadataKey{}).(*responseMetadata)
	if metadata == nil {
		metadata = &responseMetadata{}
		ctx = context.WithValue(ctx, responseMetadataKey{}, metadata)
	}
	result, err := s.invoke(ctx, call)
	if err != nil {
		status, ok := asStatusError(err)
		if metaErr := metadata.apply(&status.Metadata, &status.Trailers); metaErr != nil {
			return nil, metaErr
		}
		if len(status.Metadata) == 0 && len(status.Trailers) == 0 {
			return nil, err
		}
		if !ok {
			status.Code, status.Message = CodeOf(err)
		}
		return nil, status
	}
	if err = metadata.apply(&result.Metadata, &result.Trailers); err == nil {
		err = result.prepare(s.schema, call.Encoded != nil, grant)
	}
	if err != nil {
		_ = result.Discard(context.Background())
		return nil, err
	}
	if !call.Method.Final {
		return result, nil
	}
	if result.final {
		if err := ctx.Err(); err != nil {
			return nil, statusError(err)
		}
		return result, nil
	}
	observed := observation(ctx)
	started := observed.start()
	err = result.Accept(ctx)
	observed.add("decision", started)
	if err != nil {
		return nil, err
	}
	return &Result{Values: result.Values, Encoded: result.Encoded, Metadata: result.Metadata, Trailers: result.Trailers, final: true}, nil
}

func (s *RouteSet) invoke(ctx context.Context, call Call) (*Result, error) {
	s.mu.Lock()
	remote := s.remote
	slot, bound := s.methods[call.Method]
	call.slot = slot
	method := call.Method
	available := s.state.acceptsResourceCalls()
	if call.Receiver == nil {
		available = s.state.acceptsServiceCalls()
	}
	if !available || !bound {
		s.mu.Unlock()
		return nil, StatusError{Code: CodeUnavailable, Message: "rpc method is not bound"}
	}
	if (call.Receiver == nil) != (method.ResourceTypeHash == "") {
		s.mu.Unlock()
		return nil, StatusError{Code: CodeInvalidArgument, Message: "rpc method receiver does not match its contract"}
	}
	if s.pendingCalls+len(s.pendingResults) >= s.limits.MaxPendingCalls {
		s.mu.Unlock()
		return nil, StatusError{Code: CodeResourceExhausted, Message: "rpc pending call limit exceeded"}
	}
	if remote != nil {
		return s.callRemote(ctx, call, remote)
	}
	return s.callLocal(ctx, call)
}

// Both paths inherit the binding lock and drop it before invoking user code.
func (s *RouteSet) callRemote(ctx context.Context, call Call, remote *remoteBinding) (*Result, error) {
	method := call.Method
	if call.Receiver != nil {
		if err := validateResourceRef(*call.Receiver); err != nil {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
		}
		known, ok := s.remoteResources[call.Receiver.ObjectID]
		ok = ok && s.resourceCloses[call.Receiver.ObjectID] == nil
		if !ok || known != *call.Receiver || call.Receiver.Epoch != s.epoch || method.ResourceTypeHash != call.Receiver.TypeHash {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: "rpc resource belongs to another route set"}
		}
	}
	for _, ref := range valueReferences(call.Arguments, call.Encoded) {
		known, ok := s.remoteResources[ref.ObjectID]
		ok = ok && s.resourceCloses[ref.ObjectID] == nil
		if !ok || known != ref || ref.Epoch != s.epoch {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: "rpc resource argument belongs to another route set"}
		}
	}
	s.pendingCalls++
	s.calls.Add(1)
	s.mu.Unlock()
	defer s.finishCall()
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.callContext, cancel)
	result, err := remote.call(callCtx, call)
	stop()
	cancel()
	if err != nil || result == nil {
		if code, _ := CodeOf(err); code == CodeCanceled && ctx.Err() == nil && s.callContext.Err() != nil {
			err = StatusError{Code: CodeUnavailable, Message: "rpc binding was revoked"}
		}
		if err == nil {
			err = StatusError{Code: CodeInternal, Message: "rpc endpoint returned a nil result"}
		}
		if result != nil {
			_ = result.Discard(context.Background())
		}
		return nil, err
	}
	if err := validateCallValues(result.Values, result.Encoded, s.limits); err != nil {
		_ = result.Discard(context.Background())
		return nil, StatusError{Code: CodeProtocol, Message: "rpc endpoint returned invalid values: " + err.Error()}
	}
	references := valueReferences(result.Values, result.Encoded)
	if method.Final && len(references) != 0 {
		_ = result.Discard(context.Background())
		return nil, errFinalResources
	}
	var refs []ResourceRef
	s.mu.Lock()
	invalid := ""
	if !s.state.acceptsResourceCalls() {
		invalid = "rpc route set is closed"
	} else if method.Final && result.accept == nil && result.release == nil {
		s.mu.Unlock()
		result.final = true
		return result, nil
	}
	seen := make(map[uint64]ResourceRef)
	for _, ref := range references {
		if ref.Epoch != s.epoch {
			invalid = "rpc endpoint returned a resource for another route set"
			break
		}
		if previous, duplicate := seen[ref.ObjectID]; duplicate {
			if previous != ref {
				invalid = "rpc endpoint returned conflicting resource references"
				break
			}
			continue
		}
		seen[ref.ObjectID] = ref
		if previous, exists := s.remoteResources[ref.ObjectID]; exists {
			if previous != ref || s.resourceCloses[ref.ObjectID] != nil {
				invalid = "rpc endpoint returned an invalid existing resource"
				break
			}
			continue
		}
		if _, exists := s.pendingRemoteResources[ref.ObjectID]; exists {
			invalid = "rpc endpoint reused a pending resource id"
			break
		}
		refs = append(refs, ref)
	}
	if invalid == "" && len(s.remoteResources)+len(s.pendingRemoteResources)+len(refs) > s.limits.MaxResources {
		invalid = "rpc resource limit exceeded"
	}
	if invalid != "" {
		s.mu.Unlock()
		_ = result.Discard(context.Background())
		return nil, StatusError{Code: CodeProtocol, Message: invalid}
	}
	for _, ref := range refs {
		s.pendingRemoteResources[ref.ObjectID] = ref
	}
	decision := result.accept
	result.accept = func(accept bool) error {
		var err error
		if decision != nil {
			err = decision(accept)
		}
		s.mu.Lock()
		for _, ref := range refs {
			delete(s.pendingRemoteResources, ref.ObjectID)
			if err == nil && accept && s.state.acceptsResourceCalls() {
				s.remoteResources[ref.ObjectID] = ref
			} else {
				s.closeHandleLocked(ref.ObjectID)
			}
		}
		delete(s.pendingResults, result)
		s.mu.Unlock()
		_ = s.finalizeIfIdle()
		return err
	}
	if len(refs) != 0 {
		result.release = func() error {
			var cleanupErr error
			for _, ref := range refs {
				err := s.Drop(context.Background(), ref)
				if err != nil {
					s.mu.Lock()
					shutdownOwnsResources := s.state >= routeSetCleaning
					s.mu.Unlock()
					if shutdownOwnsResources {
						return cleanupErr
					}
				}
				cleanupErr = errors.Join(cleanupErr, err)
			}
			return cleanupErr
		}
	}
	s.pendingResults[result] = struct{}{}
	s.mu.Unlock()
	return result, nil
}

func (s *RouteSet) callLocal(ctx context.Context, call Call) (*Result, error) {
	method := call.Method
	var lease ProviderLease
	var resource Resource
	var borrowed []*providerResource
	var borrowScope *resourceBorrowScope
	var borrowIDs map[uint64]struct{}
	for _, ref := range valueReferences(call.Arguments, call.Encoded) {
		entry := s.resources[ref.ObjectID]
		if ref.Epoch != s.epoch || entry == nil || !entry.active || entry.typeHash != ref.TypeHash || s.resourceCloses[ref.ObjectID] != nil {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: "rpc resource argument belongs to another route set"}
		}
		if borrowIDs == nil {
			borrowIDs = make(map[uint64]struct{})
		}
		borrowIDs[ref.ObjectID] = struct{}{}
	}
	if s.nextCall == ^uint64(0) {
		s.mu.Unlock()
		return nil, StatusError{Code: CodeResourceExhausted, Message: "rpc call id space exhausted"}
	}
	if call.Receiver == nil {
		lease = s.services[method.Service]
		if lease == nil {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeUnavailable, Message: "rpc service is not bound"}
		}
	} else {
		if err := validateResourceRef(*call.Receiver); err != nil {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: err.Error()}
		}
		if call.Receiver.Epoch != s.epoch || method.ResourceTypeHash == "" || method.ResourceTypeHash != call.Receiver.TypeHash {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeInvalidArgument, Message: "rpc resource belongs to another route set"}
		}
		entry := s.resources[call.Receiver.ObjectID]
		if entry == nil || !entry.active || entry.typeHash != call.Receiver.TypeHash || s.resourceCloses[call.Receiver.ObjectID] != nil {
			s.mu.Unlock()
			return nil, StatusError{Code: CodeNotFound, Message: "rpc resource is closed"}
		}
		resource = entry.resource
		if borrowIDs == nil {
			borrowIDs = make(map[uint64]struct{}, 1)
		}
		borrowIDs[call.Receiver.ObjectID] = struct{}{}
	}
	s.nextCall++
	callID := s.nextCall
	s.pendingCalls++
	if len(borrowIDs) != 0 {
		borrowScope = &resourceBorrowScope{routes: s, resources: borrowIDs, active: true}
		for id := range borrowIDs {
			entry := s.resources[id]
			if entry.borrowed == 0 {
				entry.borrowDone = make(chan struct{})
			}
			entry.borrowed++
			borrowed = append(borrowed, entry)
		}
	}
	s.calls.Add(1)
	s.mu.Unlock()
	defer s.finishCall()

	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.callContext, cancel)
	if borrowScope != nil {
		callCtx = context.WithValue(callCtx, resourceBorrowScopeKey{}, borrowScope)
	}
	exporter := &routeExporter{routes: s, callID: callID}
	callCtx = context.WithValue(callCtx, callExporterKey{}, Exporter(exporter))
	if borrowScope != nil {
		callCtx = context.WithValue(callCtx, callResolverKey{}, Resolver(borrowScope))
	} else {
		callCtx = context.WithValue(callCtx, callResolverKey{}, Resolver(s))
	}
	providerResult, err := call.invokeProvider(callCtx, lease, resource)
	s.mu.Lock()
	exporter.closed = true
	provisional := s.provisionalResources[callID]
	s.mu.Unlock()
	stop()
	cancel()
	if borrowScope != nil {
		s.releaseResourceBorrows(borrowScope, borrowed)
	}
	if err == nil {
		switch {
		case providerResult == nil:
			err = StatusError{Code: CodeInternal, Message: "rpc provider returned a nil result"}
		case method.Final && (len(provisional) != 0 || len(valueReferences(providerResult.Values, providerResult.Encoded)) != 0):
			err = errFinalResources
		default:
			if invalid := validateCallValues(providerResult.Values, providerResult.Encoded, s.limits); invalid != nil {
				err = StatusError{Code: CodeInternal, Message: "rpc handler returned invalid values: " + invalid.Error()}
			}
		}
	}
	if err != nil {
		_ = providerResult.finish(false)
		_ = s.finishResult(callID, provisional, false)
		return nil, statusError(err)
	}
	result := &Result{Encoded: providerResult.Encoded}
	if result.Encoded == nil {
		result.Values = cloneValues(providerResult.Values)
	}
	if method.Final && providerResult.decide == nil {
		result.final = true
		return result, nil
	}
	if len(provisional) != 0 {
		result.release = func() error {
			s.mu.Lock()
			if s.state >= routeSetCleaning {
				s.mu.Unlock()
				return nil
			}
			s.calls.Add(1)
			s.mu.Unlock()
			err := s.releaseObjects(context.Background(), provisional)
			s.calls.Done()
			return errors.Join(err, s.finalizeIfIdle())
		}
	}
	result.accept = func(accept bool) error {
		defer func() {
			s.mu.Lock()
			delete(s.pendingResults, result)
			s.mu.Unlock()
			_ = s.finalizeIfIdle()
		}()
		err := providerResult.finish(accept)
		return errors.Join(err, s.finishResult(callID, provisional, accept && err == nil))
	}
	s.mu.Lock()
	s.pendingResults[result] = struct{}{}
	s.mu.Unlock()
	return result, nil
}

func (s *RouteSet) finishCall() {
	s.mu.Lock()
	s.pendingCalls--
	s.mu.Unlock()
	s.calls.Done()
	_ = s.finalizeIfIdle()
}

// invokeProvider is the panic boundary for both service and resource handlers.
func (c Call) invokeProvider(ctx context.Context, lease ProviderLease, resource Resource) (result *ProviderResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = StatusError{Code: CodeInternal, Message: fmt.Sprintf("rpc handler panic: %v", recovered)}
		}
	}()
	arguments := c.Arguments
	if c.Encoded != nil {
		if raw, ok := resource.(EncodedResource); ok {
			encoded, err := raw.InvokeEncoded(ctx, c.Method.Name, c.Encoded)
			return &ProviderResult{Encoded: encoded}, err
		}
		if raw, ok := lease.(EncodedProviderLease); ok {
			return raw.InvokeEncoded(ctx, c.Method, c.Encoded)
		}
		arguments, err = c.Encoded.Values()
		if err != nil {
			return nil, err
		}
	}
	if resource != nil {
		values, err := resource.Invoke(ctx, c.Method.Name, append([]Value(nil), arguments...))
		return &ProviderResult{Values: values}, err
	}
	return lease.Invoke(ctx, c.Method, arguments)
}
