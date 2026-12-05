package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/d7z-team/mini-go/rpc"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

func runProgram(environment commandEnvironment, args []string, stdout, stderr io.Writer) (err error) {
	ctx := environment.context()
	options, operands, err := parseBuildOptions("run", args, stderr)
	if err != nil {
		return err
	}
	if options.profileOut != "" {
		options.profileOut = environment.path(options.profileOut)
	}
	shutdown, finish, err := environment.shutdownPolicy(options.shutdownTimeout)
	if err != nil {
		return err
	}
	defer finish()
	build, err := loadBuildContext(environment, options, operands)
	if err != nil {
		return err
	}
	if !build.explicit && len(operands) > 1 {
		return errors.New("run accepts one package")
	}
	if len(build.roots) != 1 {
		return errors.New("run package pattern must resolve to exactly one package")
	}
	root := build.roots[0]
	session, err := build.openCompiler()
	if err != nil {
		return err
	}
	defer session.Close()
	endpoint, err := build.openEndpoint(ctx)
	if err != nil {
		return err
	}
	var remote rpc.Binder
	if endpoint != nil {
		remote = endpoint
		defer func() { err = errors.Join(err, endpoint.Shutdown(shutdown.begin())) }()
	}
	prepared, err := session.PrepareContext(ctx, root, nil)
	if err != nil {
		return err
	}
	if !prepared.Checked.OK() || prepared.Image == nil {
		writeDiagnostics(stderr, prepared.Checked.Diagnostics)
		return errors.New("compilation failed")
	}
	program, err := minigoruntime.LoadExecutionImage(*prepared.Image)
	if err != nil {
		return err
	}
	if prepared.Symbols != nil {
		program, err = program.WithSymbols(*prepared.Symbols)
		if err != nil {
			return err
		}
	}
	runtimeOptions, cleanup, err := commandRuntimeOptions(environment.workingDir, environment.stdin, stdout, stderr, program, remote)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanup(shutdown.begin())) }()
	runtimeOptions.Limits.MaxSteps = options.maxSteps
	if options.profileOut != "" {
		runtimeOptions.GuestProfile = minigoruntime.GuestProfileOptions{SampleEvery: 64, MaxEntries: 65536}
	}
	instance, err := program.Instantiate(ctx, runtimeOptions)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, instance.Shutdown(shutdown.begin())) }()
	execution, err := instance.StartMain()
	if err != nil {
		return err
	}
	_, err = execution.Wait(ctx)
	if options.profileOut != "" {
		data, encodeErr := json.Marshal(execution.GuestProfile())
		if encodeErr == nil {
			encodeErr = os.WriteFile(options.profileOut, data, 0o600)
		}
		err = errors.Join(err, encodeErr)
	}
	return err
}
