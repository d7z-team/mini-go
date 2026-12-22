package main

import (
	"context"
	"errors"
	"io"

	"github.com/d7z-team/mini-go/compiler"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/tooling/dap"
)

func runDAPContext(ctx context.Context, environment commandEnvironment, input io.Reader, output io.Writer) error {
	session := dap.NewSession(input, output, func(ctx context.Context, config dap.LaunchConfig) (dap.LaunchTarget, error) {
		return launchDAPTarget(ctx, environment, config)
	})
	return session.Serve(ctx)
}

func launchDAPTarget(ctx context.Context, environment commandEnvironment, config dap.LaunchConfig) (dap.LaunchTarget, error) {
	mode := config.CodeMode
	if mode == "" {
		mode = "fixed"
	}
	codeMode, err := compiler.ParseCodeMode(mode)
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	directory := environment.path(config.Directory)
	if config.Directory == "" {
		directory = environment.workingDir
	}
	launchEnvironment := environment
	launchEnvironment.workingDir = directory
	launchEnvironment.ctx = ctx
	launchEnvironment.stdin = nil // The DAP transport owns stdin.
	var operands []string
	if config.Root != "" {
		operands = []string{config.Root}
	}
	sources := sourceOptions{module: config.Module}
	for _, mapping := range config.Sources {
		sources.mappings = append(sources.mappings, mapping.Module+"="+mapping.Directory)
	}
	build, err := loadBuildContext(launchEnvironment, buildOptions{
		sources: sources, tags: stringList(config.Tags),
		optimization: compiler.OptimizationNone, codeMode: codeMode, symbols: true,
	}, operands)
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	if len(build.roots) != 1 {
		return dap.LaunchTarget{}, errors.New("DAP launch requires exactly one package")
	}
	compilerSession, err := build.openCompiler()
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	defer compilerSession.Close()
	root := build.roots[0]
	prepared, err := compilerSession.PrepareContext(ctx, root, nil)
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	if !prepared.Checked.OK() || prepared.Image == nil {
		if len(prepared.Checked.Diagnostics) == 0 {
			return dap.LaunchTarget{}, errors.New("compilation failed")
		}
		return dap.LaunchTarget{}, errors.New(formatDiagnostic(prepared.Checked.Diagnostics[0]))
	}
	if prepared.Symbols == nil {
		return dap.LaunchTarget{}, errors.New("compiler did not produce debug symbols")
	}
	program, err := loadCommandProgram(prepared, minigoruntime.LoadOptions{})
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	output := dap.NewOutputBuffer()
	options, cleanup, err := build.runtimeOptions(launchEnvironment, output.StdoutWriter(), output.StderrWriter(), program, nil)
	if err != nil {
		return dap.LaunchTarget{}, err
	}
	modulePath := root
	if build.module != nil && !build.explicit {
		modulePath = build.module.ModulePath
	}
	return dap.LaunchTarget{
		Locations: build.locations, Program: program, Options: options, Output: output,
		RootPath: build.sourceRoot, ModulePath: modulePath,
		Cleanup: func() error { return cleanup(context.Background()) },
	}, nil
}
