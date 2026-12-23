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
	"time"

	"github.com/d7z-team/mini-go/ffi"
	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/stdlib/host/clock"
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
	// FallbackContracts limits Fallback to exact method contracts. An unscoped
	// binder serves ordinary imports but cannot provide processes or time.
	FallbackContracts []rpc.Contract
	PublishProvider   rpc.PublishProviderFunc
	Limits            rpc.Limits
	MaxSessions       int
	Budget            *rpc.Budget
	Interceptors      []rpc.UnaryInterceptor
	Observer          rpc.CallObserver
}

// Host manages RPC sessions and releases providers after the sessions close.
type Host struct {
	rpcHost       *rpc.Host
	clockContract *rpc.Contract
	providers     []Provider
	capabilities  []string
	mu            sync.Mutex
	closed        bool
	once          sync.Once
	done          chan struct{}
	err           error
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
	if options.FallbackContracts != nil && options.Fallback == nil {
		return nil, errors.New("fallback contracts require a fallback binder")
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
	var methods []rpc.Method
	if options.FallbackContracts != nil {
		methods = []rpc.Method{}
		for _, contract := range options.FallbackContracts {
			normalized, err := rpc.NormalizeContract(contract, options.Limits)
			if err != nil {
				return nil, fmt.Errorf("fallback contract: %w", err)
			}
			methods = append(methods, normalized.Methods...)
		}
	}
	if options.Fallback != nil {
		options.Fallback = fallbackBinder{Binder: options.Fallback, methods: methods}
	}
	rpcHost, err := rpc.NewHost(rpc.HostOptions{
		Providers: providers, Fallback: options.Fallback, PublishProvider: options.PublishProvider,
		Limits: options.Limits, MaxSessions: options.MaxSessions, Budget: options.Budget,
		Interceptors: options.Interceptors, Observer: options.Observer,
	})
	if err != nil {
		return nil, err
	}
	host = &Host{
		rpcHost:      rpcHost,
		providers:    options.Providers,
		capabilities: slices.Sorted(maps.Keys(provided)),
		done:         make(chan struct{}),
	}
	// Bind checks the complete method so a wrong version is reported
	// instead of treating the service as absent.
	sample := clock.ClockContract()
	if _, local := provided[string(stdlib.CapabilityClock)]; local || slices.ContainsFunc(methods, func(m rpc.Method) bool {
		return m.ID == sample.Methods[0].ID
	}) {
		host.clockContract = &sample
	}
	return host, nil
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

type fallbackBinder struct {
	rpc.Binder
	methods []rpc.Method
}

func (b fallbackBinder) Bind(ctx context.Context, request rpc.BindRequest) (*rpc.RouteSet, error) {
	if b.methods != nil {
		if err := rpc.CheckMethodSupport(b.methods, request.Contract.Methods); err != nil {
			return nil, err
		}
	} else {
		for _, method := range request.Contract.Methods {
			for _, prefix := range []string{"std.process.v1::", "std.time.v1::"} {
				if strings.HasPrefix(method.Service, prefix) || strings.HasPrefix(method.ID, prefix) {
					return nil, rpc.StatusError{Code: rpc.CodeUnimplemented, Message: "service requires an explicit contract"}
				}
			}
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
	session, err := h.rpcHost.Open(ctx)
	if err != nil || h.clockContract == nil {
		return session, err
	}
	return clockSession{session.(ffi.ImportSession), *h.clockContract}, nil
}

type clockSession struct {
	ffi.ImportSession
	contract rpc.Contract
}

func (s clockSession) SampleClock(ctx context.Context, maxBytes int64) (*ffi.ClockSample, error) {
	values, received, err := rpc.QueryOptional(ctx, s, s.contract, maxBytes)
	if err != nil || received.IsZero() {
		return nil, err
	}
	if len(values) != 2 || values[0].Type != "int64" || values[1].Type != "int32" {
		return nil, errors.New("invalid clock response")
	}
	sec, secOK := values[0].Data.(int64)
	ns, nsOK := values[1].Data.(int64)
	if !secOK || !nsOK || ns < 0 || ns >= int64(time.Second) {
		return nil, errors.New("invalid clock sample")
	}
	return &ffi.ClockSample{Wall: time.Unix(sec, ns), Received: received}, nil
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
