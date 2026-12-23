package host

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/stdlib/host/clock"
	"github.com/d7z-team/mini-go/stdlib/host/console"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
	oshost "github.com/d7z-team/mini-go/stdlib/host/os"
)

// DefaultOptions selects built-in services and additional host providers.
type DefaultOptions struct {
	Capabilities []string
	Providers    []Provider
	Directory    string
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	Environ      []string
	// Exec enables local processes independently of Capabilities.
	Exec     *exechost.Options
	Fallback rpc.Binder
	// FallbackContracts restricts Fallback to the supplied method contracts.
	FallbackContracts []rpc.Contract
	Limits            rpc.Limits
	MaxSessions       int
	Budget            *rpc.Budget
	Interceptors      []rpc.UnaryInterceptor
	Observer          rpc.CallObserver
}

// NewDefault installs Providers alongside the services selected by Capabilities
// and Exec. As with New, ownership transfers even if construction fails.
func NewDefault(options DefaultOptions) (*Host, error) {
	providers := slices.Clip(options.Providers)
	fail := func(err error) (*Host, error) {
		return nil, errors.Join(err, CloseProviders(providers))
	}
	if options.Exec != nil {
		policy := *options.Exec
		if policy.Directory == "" {
			policy.Directory = options.Directory
		}
		provider, err := exechost.NewProvider(policy)
		if err != nil {
			return fail(err)
		}
		providers = append(providers, Provider{Capability: string(stdlib.CapabilityExec), RPC: provider})
	}
	for _, capability := range options.Capabilities {
		provider := Provider{Capability: capability}
		var err error
		switch stdlib.HostCapability(capability) {
		case stdlib.CapabilityExec:
			continue
		case stdlib.CapabilityClock:
			provider.RPC, err = clock.NewClockProvider(clock.System{})
		case stdlib.CapabilityConsole:
			provider.RPC, err = console.NewFmtConsoleProvider(&console.Streams{
				Stdin: options.Stdin, Stdout: options.Stdout, Stderr: options.Stderr,
			})
		case stdlib.CapabilityFilesystem:
			var backend *oshost.RootedFilesystem
			backend, err = oshost.NewRootedFilesystem(options.Directory)
			if err == nil {
				provider.Close = backend.Close
				provider.RPC, err = oshost.NewFilesystemProvider(backend)
			}
		case stdlib.CapabilityEnvironment:
			entries := options.Environ
			if entries == nil {
				entries = os.Environ()
			}
			provider.RPC, err = oshost.NewEnvironmentProvider(oshost.Snapshot(entries))
		default:
			err = fmt.Errorf("standard-library capability %q has no default provider", capability)
		}
		providers = append(providers, provider)
		if err != nil {
			return fail(err)
		}
	}
	return New(Options{
		Providers: providers, Fallback: options.Fallback, FallbackContracts: options.FallbackContracts,
		Limits: options.Limits, MaxSessions: options.MaxSessions, Budget: options.Budget,
		Interceptors: options.Interceptors, Observer: options.Observer,
	})
}
