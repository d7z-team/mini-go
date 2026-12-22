// Package host combines built-in and custom services for Mini-Go instances.
package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/ffi"
	"github.com/d7z-team/mini-go/rpc"
)

// Provider associates one runtime provider with the source capability it satisfies.
type Provider struct {
	Capability string
	RPC        rpc.Provider
	Close      func() error
}

// Options describes installed providers and the minimum required capabilities.
type Options struct {
	Required  []string
	Providers []Provider
	Fallback  rpc.Binder
	// AllowRemoteExec permits bindings to the process service through Fallback.
	AllowRemoteExec bool
	PublishProvider rpc.PublishProviderFunc
	Limits          rpc.Limits
	MaxSessions     int
	Budget          *rpc.Budget
	Interceptors    []rpc.UnaryInterceptor
	Observer        rpc.CallObserver
}

// Host manages RPC sessions and releases providers after the sessions close.
type Host struct {
	rpcHost      *rpc.Host
	providers    []Provider
	capabilities []string
	mu           sync.Mutex
	closed       bool
	once         sync.Once
	done         chan struct{}
	err          error
}

var _ ffi.CapabilityBridge = (*Host)(nil)

// New validates required capabilities and constructs a host transactionally.
// Ownership of every non-nil Provider.Close transfers to New, including when
// construction fails.
func New(options Options) (host *Host, err error) {
	options.Providers = slices.Clone(options.Providers)
	defer func() {
		if host == nil {
			err = errors.Join(err, CloseProviders(options.Providers))
		}
	}()
	if options.AllowRemoteExec && options.Fallback == nil {
		return nil, errors.New("remote execution requires a fallback binder")
	}
	required := make(map[string]struct{}, len(options.Required))
	for _, capability := range options.Required {
		if capability == "" {
			return nil, errors.New("host requires a non-empty capability")
		}
		if _, duplicate := required[capability]; duplicate {
			return nil, fmt.Errorf("host capability %q is required more than once", capability)
		}
		required[capability] = struct{}{}
	}
	providers := make([]rpc.Provider, 0, len(options.Providers))
	provided := make(map[string]struct{}, len(options.Providers))
	for _, provider := range options.Providers {
		if provider.Capability == "" || provider.RPC == nil {
			return nil, errors.New("host provider is incomplete")
		}
		if strings.TrimSpace(provider.Capability) != provider.Capability {
			return nil, fmt.Errorf("invalid host capability %q", provider.Capability)
		}
		if _, duplicate := provided[provider.Capability]; duplicate {
			return nil, fmt.Errorf("host capability %q has multiple providers", provider.Capability)
		}
		provided[provider.Capability] = struct{}{}
		providers = append(providers, provider.RPC)
	}
	for _, capability := range options.Required {
		if _, exists := provided[capability]; !exists {
			return nil, fmt.Errorf("host capability %q has no provider", capability)
		}
	}
	if options.Fallback != nil && !options.AllowRemoteExec {
		options.Fallback = restrictedFallback{options.Fallback}
	}
	rpcHost, err := rpc.NewHost(rpc.HostOptions{
		Providers: providers, Fallback: options.Fallback, PublishProvider: options.PublishProvider,
		Limits: options.Limits, MaxSessions: options.MaxSessions, Budget: options.Budget,
		Interceptors: options.Interceptors, Observer: options.Observer,
	})
	if err != nil {
		return nil, err
	}
	return &Host{
		rpcHost:      rpcHost,
		providers:    options.Providers,
		capabilities: slices.Sorted(maps.Keys(provided)),
		done:         make(chan struct{}),
	}, nil
}

// CloseProviders releases providers in reverse order. Use it to roll back
// assembly before transferring ownership to New or NewDefault.
func CloseProviders(providers []Provider) error {
	var err error
	for _, provider := range slices.Backward(providers) {
		if provider.Close != nil {
			err = errors.Join(err, provider.Close())
		}
	}
	return err
}

type restrictedFallback struct{ rpc.Binder }

func (b restrictedFallback) Bind(ctx context.Context, request rpc.BindRequest) (*rpc.RouteSet, error) {
	const processPrefix = "std.process.v1::"
	for _, method := range request.Contract.Methods {
		if strings.HasPrefix(method.Service, processPrefix) || strings.HasPrefix(method.ID, processPrefix) {
			return nil, rpc.StatusError{Code: rpc.CodeUnimplemented, Message: "remote process service is disabled"}
		}
	}
	return b.Binder.Bind(ctx, request)
}

// HostCapabilities lists the capabilities provided locally by h.
func (h *Host) HostCapabilities() []string {
	if h == nil {
		return nil
	}
	return slices.Clone(h.capabilities)
}

// Open creates one FFI session owned by a Mini-Go runtime instance.
func (h *Host) Open(ctx context.Context) (ffi.Session, error) {
	if h == nil || h.rpcHost == nil {
		return nil, errors.New("host is closed")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errors.New("host is closed")
	}
	return h.rpcHost.Open(ctx)
}

// Close first stops RPC leases, then releases owned backends in reverse order.
func (h *Host) Close() error {
	return h.Shutdown(context.Background())
}

// Shutdown stops sessions before releasing owned backends. The context limits
// the wait; cleanup continues and subsequent calls wait for the same outcome.
func (h *Host) Shutdown(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.once.Do(func() {
		h.mu.Lock()
		h.closed = true
		if h.done == nil {
			h.done = make(chan struct{})
		}
		h.mu.Unlock()
		go func() {
			if h.rpcHost != nil {
				h.err = h.rpcHost.Close()
			}
			h.err = errors.Join(h.err, CloseProviders(h.providers))
			h.providers = nil
			close(h.done)
		}()
	})
	select {
	case <-h.done:
		return h.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
