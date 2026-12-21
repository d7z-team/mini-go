package router

import (
	"context"
	"errors"

	"github.com/d7z-team/mini-go/rpc"
)

// Mount registers a remote Binder behind this Router.
func (g *Router) Mount(binder rpc.Binder, contract rpc.Contract, options RegistrationOptions) (*Registration, error) {
	if g == nil {
		return nil, errors.New("RPC Router is required")
	}
	provider, err := newMountedProvider(binder, contract, g.limits)
	if err != nil {
		return nil, err
	}
	return g.Register(provider, options)
}

func newMountedProvider(binder rpc.Binder, contract rpc.Contract, limits rpc.Limits) (*mountedProvider, error) {
	if binder == nil {
		return nil, errors.New("RPC mount binder is required")
	}
	normalized, err := rpc.NormalizeContract(contract, limits)
	if err != nil {
		return nil, err
	}
	provider := &mountedProvider{binder: binder, contract: normalized, resources: make(map[string]map[string]rpc.Method)}
	for _, method := range normalized.Methods {
		if method.ResourceTypeHash == "" {
			continue
		}
		if provider.resources[method.ResourceTypeHash] == nil {
			provider.resources[method.ResourceTypeHash] = make(map[string]rpc.Method)
		}
		provider.resources[method.ResourceTypeHash][method.Name] = method
	}
	return provider, nil
}

type mountedProvider struct {
	binder    rpc.Binder
	contract  rpc.Contract
	resources map[string]map[string]rpc.Method
}

func (p *mountedProvider) RPCContract() rpc.Contract {
	return rpc.Contract{Protocol: p.contract.Protocol, Methods: append([]rpc.Method(nil), p.contract.Methods...), ValueTypes: append([]string(nil), p.contract.ValueTypes...)}
}

func (p *mountedProvider) BindRPC(ctx context.Context, request rpc.BindRequest) (rpc.ProviderLease, error) {
	if request.Hops <= 0 {
		return nil, rpc.StatusError{Code: rpc.CodeResourceExhausted, Message: "RPC Router hop limit exceeded"}
	}
	methods := append([]rpc.Method(nil), request.Contract.Methods...)
	for _, method := range p.contract.Methods {
		if method.ResourceTypeHash != "" {
			methods = append(methods, method)
		}
	}
	routes, err := p.binder.Bind(ctx, rpc.BindRequest{
		Contract: rpc.Contract{Protocol: rpc.ContractProtocol, Methods: methods, ValueTypes: request.Contract.ValueTypes},
		Options:  request.Options, Peer: clonePeer(request.Peer), Provider: request.Provider, Hops: request.Hops,
	})
	if err != nil {
		return nil, err
	}
	return &mountedProviderLease{routes: routes, resources: p.resources}, nil
}

type mountedProviderLease struct {
	routes    *rpc.RouteSet
	resources map[string]map[string]rpc.Method
}

func (l *mountedProviderLease) DeliveryLimits(method rpc.Method) (int, int) {
	return l.routes.DeliveryLimits(method)
}

func (l *mountedProviderLease) Invoke(ctx context.Context, method rpc.Method, arguments []rpc.Value) (*rpc.ProviderResult, error) {
	return l.invoke(ctx, rpc.Call{Method: method, Arguments: arguments})
}

func (l *mountedProviderLease) InvokeEncoded(ctx context.Context, method rpc.Method, arguments *rpc.EncodedValues) (*rpc.ProviderResult, error) {
	return l.invoke(ctx, rpc.Call{Method: method, Encoded: arguments})
}

func (l *mountedProviderLease) invoke(ctx context.Context, call rpc.Call) (*rpc.ProviderResult, error) {
	result, err := l.forward(ctx, call)
	if err != nil {
		return nil, err
	}
	if call.Method.Final {
		return &rpc.ProviderResult{Values: result.Values, Encoded: result.Encoded}, nil
	}
	decide := func(accept bool) error {
		if accept {
			return result.Accept(context.Background())
		}
		return result.Discard(context.Background())
	}
	if result.Encoded != nil {
		return rpc.NewEncodedProviderResult(result.Encoded, decide), nil
	}
	return rpc.NewProviderResult(result.Values, decide), nil
}

// Both service and resource methods cross the same binding boundary. Map
// argument handles downstream and export each distinct result handle once.
func (l *mountedProviderLease) forward(ctx context.Context, call rpc.Call) (*rpc.Result, error) {
	var err error
	call.Arguments, call.Encoded, err = mapReferences(call.Arguments, call.Encoded, func(ref rpc.ResourceRef) (rpc.ResourceRef, error) {
		resource, err := rpc.Resolve(ctx, ref)
		if err != nil {
			return rpc.ResourceRef{}, err
		}
		mounted, ok := resource.(*mountedResource)
		if !ok || mounted.lease != l {
			return rpc.ResourceRef{}, rpc.StatusError{Code: rpc.CodeInvalidArgument, Message: "RPC resource belongs to another mount"}
		}
		return mounted.ref, nil
	})
	if err != nil {
		return nil, err
	}
	result, err := l.routes.Call(ctx, call)
	if err != nil {
		return nil, err
	}
	if err := rpc.SetResponseMetadata(ctx, result.Metadata, result.Trailers); err != nil {
		_ = result.Discard(context.Background())
		return nil, err
	}
	aliases := make(map[rpc.ResourceRef]rpc.ResourceRef)
	result.Values, result.Encoded, err = mapReferences(result.Values, result.Encoded, func(ref rpc.ResourceRef) (rpc.ResourceRef, error) {
		if local, ok := aliases[ref]; ok {
			return local, nil
		}
		if len(l.resources[ref.TypeHash]) == 0 {
			return rpc.ResourceRef{}, rpc.StatusError{Code: rpc.CodeProtocol, Message: "RPC proxy received an unknown resource type"}
		}
		value, err := rpc.Export(ctx, &mountedResource{lease: l, ref: ref}, ref.TypeHash)
		if err != nil {
			return rpc.ResourceRef{}, err
		}
		aliases[ref] = *value.Resource
		return *value.Resource, nil
	})
	if err != nil {
		_ = result.Discard(context.Background())
		return nil, err
	}
	return result, nil
}

func mapReferences(values []rpc.Value, encoded *rpc.EncodedValues, mapRef func(rpc.ResourceRef) (rpc.ResourceRef, error)) ([]rpc.Value, *rpc.EncodedValues, error) {
	if encoded != nil {
		mapped, err := encoded.MapResources(mapRef)
		return nil, mapped, err
	}
	var mapped []rpc.Value
	for i, value := range values {
		if value.Resource == nil {
			continue
		}
		ref, err := mapRef(*value.Resource)
		if err != nil {
			return nil, nil, err
		}
		if mapped == nil {
			mapped = append([]rpc.Value(nil), values...)
		}
		mapped[i].Resource = &ref
	}
	if mapped == nil {
		mapped = values
	}
	return mapped, nil, nil
}

func (l *mountedProviderLease) Close() error {
	if l == nil || l.routes == nil {
		return nil
	}
	return l.routes.Shutdown(context.Background())
}

type mountedResource struct {
	lease *mountedProviderLease
	ref   rpc.ResourceRef
}

func (r *mountedResource) Invoke(ctx context.Context, name string, arguments []rpc.Value) ([]rpc.Value, error) {
	result, err := r.invoke(ctx, name, rpc.Call{Arguments: arguments})
	if err != nil {
		return nil, err
	}
	return result.Values, nil
}

func (r *mountedResource) InvokeEncoded(ctx context.Context, name string, arguments *rpc.EncodedValues) (*rpc.EncodedValues, error) {
	result, err := r.invoke(ctx, name, rpc.Call{Encoded: arguments})
	if err != nil {
		return nil, err
	}
	return result.Encoded, nil
}

func (r *mountedResource) invoke(ctx context.Context, name string, call rpc.Call) (*rpc.Result, error) {
	method, ok := r.lease.resources[r.ref.TypeHash][name]
	if !ok {
		return nil, rpc.StatusError{Code: rpc.CodeNotFound, Message: "RPC proxy resource method is unavailable"}
	}
	call.Method, call.Receiver = method, &r.ref
	result, err := r.lease.forward(ctx, call)
	if err != nil {
		return nil, err
	}
	if err := result.Accept(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *mountedResource) Close(ctx context.Context) error {
	return r.lease.routes.Drop(ctx, r.ref)
}
