package rpc

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type methodHandlers struct {
	dynamic MethodHandler
	encoded EncodedMethodHandler
}

type staticProvider struct {
	contract Contract
	replies  map[Method]int
	handlers map[Method]methodHandlers
	id       string
}

// IdentifiedProvider exposes the stable declaration identity of a provider.
// Gateways use it as the default registration name when the embedding layer
// does not supply deployment-specific routing options.
type IdentifiedProvider interface {
	Provider
	RPCProviderID() string
}

// NewProvider exposes immutable Go method bindings as an RPC provider.
func NewProvider(bindings ...MethodBinding) (Provider, error) {
	provider := &staticProvider{
		contract: Contract{Protocol: ContractProtocol, Methods: make([]Method, 0, len(bindings))},
		handlers: make(map[Method]methodHandlers, len(bindings)),
	}
	for _, binding := range bindings {
		if err := validateMethod(binding.Method); err != nil {
			return nil, err
		}
		if binding.Invoke == nil && binding.InvokeEncoded == nil && binding.Method.ResourceTypeHash == "" {
			return nil, fmt.Errorf("rpc method %q has no handler", binding.Method.ID)
		}
		if _, exists := provider.handlers[binding.Method]; exists {
			return nil, fmt.Errorf("duplicate rpc method %q", binding.Method.ID)
		}
		if binding.ReplyBytes < 0 || (binding.ReplyBytes > 0 && !binding.Method.Final) {
			return nil, errors.New("reserved RPC replies require a Final method")
		}
		if binding.ReplyBytes > 0 {
			if provider.replies == nil {
				provider.replies = make(map[Method]int)
			}
			provider.replies[binding.Method] = binding.ReplyBytes
		}
		method := binding.Method
		provider.contract.Methods = append(provider.contract.Methods, method)
		provider.handlers[method] = methodHandlers{dynamic: binding.Invoke, encoded: binding.InvokeEncoded}
		if method.ResourceTypeHash == "" && (provider.id == "" || method.Service < provider.id) {
			provider.id = method.Service
		}
	}
	if len(bindings) == 0 {
		return nil, errors.New("rpc provider catalog is empty")
	}
	return provider, nil
}

func (p *staticProvider) RPCContract() Contract {
	return cloneContract(p.contract)
}

func (p *staticProvider) RPCProviderID() string { return p.id }

func (p *staticProvider) BindRPC(ctx context.Context, request BindRequest) (ProviderLease, error) {
	contract, err := NormalizeContract(request.Contract, request.Limits)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, statusError(err)
	}
	if err := CheckMethodSupport(p.contract.Methods, contract.Methods); err != nil {
		return nil, err
	}
	handlers := make(map[Method]methodHandlers, len(contract.Methods))
	for _, method := range contract.Methods {
		handlers[method] = p.handlers[method]
	}
	providerID := request.Provider
	if providerID == "" {
		providerID = p.id
	}
	schema, err := NewSchema(contract.ValueTypes, request.Limits)
	if err != nil {
		return nil, err
	}
	return &staticProviderLease{replies: p.replies, handlers: handlers, schema: schema, peer: clonePeerInfo(request.Peer), provider: providerID}, nil
}

func (l *staticProviderLease) DeliveryLimits(method Method) (int, int) {
	return l.schema.limits.MaxMessageBytes, l.replies[method]
}

type staticProviderLease struct {
	replies  map[Method]int
	mu       sync.RWMutex
	handlers map[Method]methodHandlers
	schema   *Schema
	peer     PeerInfo
	provider string
}

func (l *staticProviderLease) Invoke(ctx context.Context, method Method, arguments []Value) (*ProviderResult, error) {
	return l.invoke(ctx, method, arguments, nil)
}

func (l *staticProviderLease) InvokeEncoded(ctx context.Context, method Method, arguments *EncodedValues) (*ProviderResult, error) {
	return l.invoke(ctx, method, nil, arguments)
}

func (l *staticProviderLease) invoke(ctx context.Context, method Method, values []Value, encoded *EncodedValues) (*ProviderResult, error) {
	l.mu.RLock()
	handler := l.handlers[method]
	l.mu.RUnlock()
	if handler.dynamic == nil && handler.encoded == nil {
		return nil, StatusError{Code: CodeUnavailable, Message: "rpc provider method is unavailable"}
	}
	ctx = withCallInfo(ctx, method, l.peer, l.provider)
	var err error
	if handler.dynamic == nil || encoded != nil && handler.encoded != nil {
		dynamic := encoded == nil
		if dynamic {
			encoded, err = l.schema.EncodeValues(values)
			if err != nil {
				return nil, err
			}
		}
		reply, err := handler.encoded(ctx, encoded)
		if err != nil {
			return nil, err
		}
		if dynamic && reply != nil {
			values, err = reply.Values()
			return &ProviderResult{Values: values}, err
		}
		return &ProviderResult{Encoded: reply}, nil
	}
	if encoded != nil {
		values, err = encoded.Values()
		if err != nil {
			return nil, err
		}
	} else {
		values = append([]Value(nil), values...)
	}
	reply, err := handler.dynamic(ctx, values)
	if err != nil {
		return nil, err
	}
	return &ProviderResult{Values: reply}, nil
}

func (l *staticProviderLease) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.handlers = nil
	l.mu.Unlock()
	return nil
}
