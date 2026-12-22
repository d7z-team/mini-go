package host

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/stdlib/host/console"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
	oshost "github.com/d7z-team/mini-go/stdlib/host/os"
)

// DefaultOptions configures the official native host providers.
type DefaultOptions struct {
	Capabilities []string
	Directory    string
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	Environ      []string
	// Exec enables local processes independently of Capabilities.
	Exec *exechost.Options
	// AllowRemoteExec uses Fallback for processes and excludes Exec.
	AllowRemoteExec bool
	Fallback        rpc.Binder
	Limits          rpc.Limits
	MaxSessions     int
	Budget          *rpc.Budget
	Interceptors    []rpc.UnaryInterceptor
	Observer        rpc.CallObserver
}

// NewDefault installs the providers selected by Capabilities and Exec.
func NewDefault(options DefaultOptions) (*Host, error) {
	providers := make([]Provider, 0, len(options.Capabilities))
	if options.Exec != nil {
		if options.AllowRemoteExec {
			return nil, errors.New("choose either local or remote execution")
		}
		policy := *options.Exec
		if policy.Directory == "" {
			policy.Directory = options.Directory
		}
		provider, err := exechost.NewProvider(policy)
		if err != nil {
			return nil, err
		}
		providers = append(providers, Provider{Capability: string(stdlib.CapabilityExec), RPC: provider})
	}
	for _, capability := range options.Capabilities {
		provider := Provider{Capability: capability}
		var err error
		switch stdlib.HostCapability(capability) {
		case stdlib.CapabilityExec:
			continue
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
			_ = closeProviders(providers)
			return nil, err
		}
	}
	return New(Options{
		Providers: providers, Fallback: options.Fallback, AllowRemoteExec: options.AllowRemoteExec,
		Limits: options.Limits, MaxSessions: options.MaxSessions, Budget: options.Budget,
		Interceptors: options.Interceptors, Observer: options.Observer,
	})
}
