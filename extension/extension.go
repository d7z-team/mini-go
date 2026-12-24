// Package extension assembles Mini-Go source libraries, instructions and host services.
package extension

import (
	"errors"
	"fmt"
	"slices"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
)

// Extension supplies independently selected source, instructions and host services.
type Extension struct {
	Instructions func() ([]runtime.InstructionBinding, error)
	Library      func() (minigo.Library, error)
	// NewProvider creates a provider for one host. On error the factory
	// remains responsible for any resources it acquired.
	NewProvider func() (host.Provider, error)
}

// Set is an ordered collection of extensions.
type Set []Extension

// Libraries collects source libraries without opening host services.
func (s Set) Libraries() (*minigo.LibrarySet, error) {
	libraries := make([]minigo.Library, 0, len(s))
	for i, ext := range s {
		if ext.Library == nil {
			continue
		}
		library, err := ext.Library()
		if err != nil {
			return nil, fmt.Errorf("extension %d library: %w", i, err)
		}
		libraries = append(libraries, library)
	}
	return minigo.NewLibrarySet(libraries...)
}

// Instructions collects trusted native handlers without opening host services.
func (s Set) Instructions() (*runtime.InstructionSet, error) {
	var all []runtime.InstructionBinding
	for i, ext := range s {
		if ext.Instructions == nil {
			continue
		}
		bindings, err := ext.Instructions()
		if err != nil {
			return nil, fmt.Errorf("extension %d instructions: %w", i, err)
		}
		all = append(all, bindings...)
	}
	return runtime.NewInstructionSet(all...)
}

// NewHost creates a host without loading source. It takes ownership of
// options.Providers and each successfully constructed provider, even on error.
func (s Set) NewHost(options host.DefaultOptions) (*host.Host, error) {
	options.Providers = slices.Clip(options.Providers)
	for i, ext := range s {
		if ext.NewProvider == nil {
			continue
		}
		provider, err := ext.NewProvider()
		if err != nil {
			err = fmt.Errorf("extension %d provider: %w", i, err)
			return nil, errors.Join(err, host.CloseProviders(options.Providers))
		}
		options.Providers = append(options.Providers, provider)
	}
	return host.NewDefault(options)
}
