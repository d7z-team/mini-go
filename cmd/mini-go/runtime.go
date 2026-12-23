package main

import (
	"context"
	"io"
	"os"
	"slices"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/rpc"
	runtimepkg "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib"
	stdlibhost "github.com/d7z-team/mini-go/stdlib/host"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
)

func loadCommandProgram(prepared compiler.PrepareResult, options runtimepkg.LoadOptions) (*runtimepkg.Program, error) {
	// This image was just prepared here. Keep explicit host budgets and
	// structural validation, without limiting the input a second time.
	if options.MaxArtifactBytes == 0 {
		for _, pkg := range prepared.Image.Packages {
			options.MaxArtifactBytes += len(pkg.Artifact)
		}
	}
	if options.MaxDependencies == 0 {
		options.MaxDependencies = len(prepared.Image.Packages) - 1
	}
	program, err := runtimepkg.LoadExecutionImageWithOptions(*prepared.Image, options)
	if err != nil || prepared.Symbols == nil {
		return program, err
	}
	return program.WithSymbols(*prepared.Symbols)
}

func (build *buildContext) runtimeOptions(environment commandEnvironment, stdout, stderr io.Writer, program *runtimepkg.Program, endpoint *rpc.Endpoint) (runtimepkg.InstanceOptions, func(context.Context) error, error) {
	capabilities := program.RequiredHostCapabilities()
	hints := stdlib.PackageCapabilities()
	for _, path := range program.PackagePaths() {
		capabilities = append(capabilities, hints[path]...)
	}
	slices.Sort(capabilities)
	capabilities = slices.Compact(capabilities)
	if len(capabilities) == 0 && endpoint == nil {
		return runtimepkg.InstanceOptions{}, func(context.Context) error { return nil }, nil
	}
	options := stdlibhost.DefaultOptions{
		Capabilities:    capabilities,
		AllowRemoteExec: build.options.remoteExec,
		Stdin:           environment.stdin,
		Directory:       environment.workingDir,
		Stdout:          stdout,
		Stderr:          stderr,
	}
	if endpoint != nil {
		options.Fallback = endpoint
	}
	localExec := !build.options.remoteExec && exechost.NativeSupported && slices.Contains(capabilities, string(stdlib.CapabilityExec))
	if localExec || slices.Contains(capabilities, string(stdlib.CapabilityEnvironment)) {
		// The CLI changes directory logically, without calling os.Chdir.
		options.Environ = append(os.Environ(), "PWD="+environment.workingDir)
	}
	if localExec {
		options.Exec = &exechost.Options{Environ: options.Environ}
	}
	host, err := stdlibhost.NewDefault(options)
	if err != nil {
		return runtimepkg.InstanceOptions{}, nil, err
	}
	return runtimepkg.InstanceOptions{FFI: host}, host.Shutdown, nil
}
