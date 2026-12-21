package rpc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
)

var routeEpoch atomic.Uint64

// LocalBinderOptions configures an immutable in-process provider set.
type LocalBinderOptions struct {
	Limits Limits
}

// LocalBinder binds each service to the unique Provider fixed at construction.
// Each successful Bind transfers ProviderLease ownership to its RouteSet.
// The binder never owns Providers.
type LocalBinder struct {
	limits   Limits
	services map[string]localService
}

type localService struct {
	provider Provider
	methods  []Method
}

// NewLocalBinder validates and fixes a unique provider for every service.
func NewLocalBinder(options LocalBinderOptions, providers ...Provider) (*LocalBinder, error) {
	if err := ValidateLimits(options.Limits); err != nil {
		return nil, err
	}
	limits := normalizeLimits(options.Limits)
	binder := &LocalBinder{
		limits: limits, services: make(map[string]localService),
	}
	for _, provider := range providers {
		if provider == nil {
			return nil, errors.New("local RPC binder contains a nil provider")
		}
		contract, err := normalizeContract(provider.RPCContract(), limits.MaxMethods)
		if err != nil {
			return nil, err
		}
		services := make(map[string]struct{})
		for _, method := range contract.Methods {
			if method.ResourceTypeHash == "" {
				services[method.Service] = struct{}{}
			}
		}
		if len(services) == 0 {
			return nil, errors.New("local RPC provider has no service methods")
		}
		for service := range services {
			if _, duplicate := binder.services[service]; duplicate {
				return nil, fmt.Errorf("local RPC service %q has multiple providers", service)
			}
			binder.services[service] = localService{provider: provider, methods: contract.Methods}
		}
	}
	return binder, nil
}

// Bind fixes the requested contract to one ProviderLease per service.
func (b *LocalBinder) Bind(ctx context.Context, request BindRequest) (*RouteSet, error) {
	if b == nil {
		return nil, errors.New("local RPC binder is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, statusError(err)
	}
	if err := ValidateBindOptions(request.Options, b.limits); err != nil {
		return nil, err
	}
	contract, err := normalizeContract(request.Contract, b.limits.MaxMethods)
	if err != nil {
		return nil, err
	}
	groups := make(map[string][]Method)
	var resources []Method
	for _, method := range contract.Methods {
		if method.ResourceTypeHash == "" {
			groups[method.Service] = append(groups[method.Service], method)
		} else {
			resources = append(resources, method)
		}
	}
	services := slices.Sorted(maps.Keys(groups))
	leases := make(map[string]ProviderLease, len(services))
	committed := false
	defer func() {
		if committed {
			return
		}
		for _, service := range services {
			if lease := leases[service]; lease != nil {
				_ = lease.Close()
			}
		}
	}()
	for _, service := range services {
		implementation, ok := b.services[service]
		if !ok {
			return nil, StatusError{Code: CodeUnimplemented, Message: "RPC service is not implemented: " + service}
		}
		if err := CheckMethodSupport(implementation.methods, groups[service]); err != nil {
			return nil, err
		}
		lease, bindErr := implementation.provider.BindRPC(ctx, BindRequest{
			Limits: b.limits, Contract: Contract{Protocol: ContractProtocol, Methods: groups[service], ValueTypes: contract.ValueTypes},
			Options: request.Options, Peer: request.Peer, Provider: request.Provider, Hops: request.Hops,
		})
		if bindErr != nil {
			if lease != nil {
				_ = lease.Close()
			}
			return nil, statusError(bindErr)
		}
		if lease == nil {
			return nil, StatusError{Code: CodeInternal, Message: "RPC provider returned a nil lease"}
		}
		if err := ctx.Err(); err != nil {
			_ = lease.Close()
			return nil, statusError(err)
		}
		leases[service] = lease
	}
	if len(resources) != 0 {
		var available []Method
		for _, service := range services {
			available = append(available, b.services[service].methods...)
		}
		if err := CheckMethodSupport(available, resources); err != nil {
			return nil, err
		}
	}
	routes, err := newLocalRouteSet(b.limits, contract, leases)
	if err != nil {
		return nil, err
	}
	committed = true
	return routes, nil
}

// NewRouteSet transfers ProviderLease ownership into a route transaction on success.
// On failure the caller retains ownership of every lease.
// Binder implementations use it after selecting and binding every service.
func NewRouteSet(limits Limits, contract Contract, leases map[string]ProviderLease) (*RouteSet, error) {
	if err := ValidateLimits(limits); err != nil {
		return nil, err
	}
	limits = normalizeLimits(limits)
	normalized, err := normalizeContract(contract, limits.MaxMethods)
	if err != nil {
		return nil, err
	}
	return newLocalRouteSet(limits, normalized, maps.Clone(leases))
}

// newLocalRouteSet takes a normalized contract and owns the lease map.
func newLocalRouteSet(limits Limits, contract Contract, leases map[string]ProviderLease) (*RouteSet, error) {
	for service, provider := range leases {
		if service == "" || provider == nil {
			return nil, errors.New("RPC route set contains an invalid service lease")
		}
	}
	for _, method := range contract.Methods {
		if method.ResourceTypeHash == "" && leases[method.Service] == nil {
			return nil, StatusError{Code: CodeUnavailable, Message: "RPC route set is missing service: " + method.Service}
		}
	}
	epoch := routeEpoch.Add(1)
	if epoch == 0 {
		return nil, StatusError{Code: CodeResourceExhausted, Message: "RPC route epoch space exhausted"}
	}
	schema, err := NewSchema(contract.ValueTypes, limits)
	if err != nil {
		return nil, err
	}
	routes := newRouteSet(epoch, schema, contract.Methods, leases)
	for _, lease := range leases {
		policy, ok := lease.(DeliveryPolicy)
		if !ok {
			continue
		}
		for _, method := range contract.Methods {
			args, reply := policy.DeliveryLimits(method)
			if args < 0 {
				return nil, StatusError{Code: CodeInvalidArgument, Message: "invalid RPC argument limit"}
			}
			if args > 0 {
				routes.argumentBytes = min(routes.argumentBytes, args)
			}
			if reply == 0 {
				continue
			}
			if reply < 0 || !method.Final {
				return nil, StatusError{Code: CodeInvalidArgument, Message: "invalid RPC delivery limits"}
			}
			if routes.replies == nil {
				routes.replies = make(map[Method]int)
			}
			if prev := routes.replies[method]; prev > 0 {
				reply = min(reply, prev)
			}
			routes.replies[method] = min(limits.MaxMessageBytes, reply)
		}
	}
	return routes, nil
}
