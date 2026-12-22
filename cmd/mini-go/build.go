package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/rpc"
	rpcgateway "github.com/d7z-team/mini-go/rpc/gateway"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib"
)

type buildOptions struct {
	tests           testCommandOptions
	limits          minigoruntime.Limits
	loadOptions     minigoruntime.LoadOptions
	runTimeout      time.Duration
	shutdownTimeout time.Duration
	sources         sourceOptions
	traceOutput     io.Writer
	rpcAddress      string
	remoteExec      bool
	rpcTimeout      time.Duration
	tags            stringList
	traceInline     bool
	optimization    compiler.OptimizationLevel
	codeMode        compiler.CodeMode
	profilePath     string
	profileOut      string
	symbols         bool
	imagePath       string
	symbolsPath     string
	sourcesPath     string
	entries         stringList
}

func parseBuildOptions(command string, args []string, stderr io.Writer) (buildOptions, []string, error) {
	flags := flag.NewFlagSet("mini-go "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	options := buildOptions{traceOutput: stderr, rpcTimeout: 10 * time.Second}
	options.sources.flags(flags)
	flags.Var(&options.tags, "tag", "enable a Mini-Go build tag; repeatable")

	optimization := int(compiler.OptimizationDefault)
	codeMode := "fixed"
	flags.StringVar(&codeMode, "code-mode", codeMode, "guest code lifetime: fixed or reloadable")
	flags.StringVar(&options.profilePath, "pgo", "", "offline guest profile JSON input")
	if command == "build" || command == "run" {
		flags.BoolVar(&options.traceInline, "trace-inline", false, "report call-site inlining decisions on compiled packages")
	}
	if command == "build" || command == "run" || command == "test" {
		flags.IntVar(&optimization, "O", optimization, "compiler optimization level: 0, 1, or 2")
	}
	if command == "run" || command == "test" {
		flags.BoolVar(&options.symbols, "symbols", false, "generate detached program symbols")
		flags.StringVar(&options.rpcAddress, "rpc", "", "remote Gateway address for MRPC contracts and providers")
		flags.BoolVar(&options.remoteExec, "exec-remote", false, "run external commands on the -rpc execution host")
		flags.DurationVar(&options.rpcTimeout, "rpc-timeout", options.rpcTimeout, "timeout for remote Gateway discovery")
	}
	switch command {
	case "build":
		flags.StringVar(&options.imagePath, "o", "", "execution image output file")
		flags.StringVar(&options.symbolsPath, "symbols-out", "", "optional detached debug symbols output file")
		flags.StringVar(&options.sourcesPath, "sources-out", "", "optional debugger source map output file")
		flags.Var(&options.entries, "entry", "export name=function in the root package; repeatable")
	case "run":
		flags.StringVar(&options.profileOut, "profile-out", "", "write source guest profile JSON")
		flags.Int64Var(&options.limits.MaxSteps, "max-steps", 0, "guest instruction budget: 0 default, -1 unlimited")
		flags.Int64Var(&options.limits.MaxGuestBytes, "max-guest-bytes", 0, "maximum guest storage in bytes")
		flags.Int64Var(&options.limits.MaxResidentBytes, "max-resident-bytes", 0, "maximum VM resident storage in bytes")
		flags.Int64Var(&options.limits.MaxBoundaryBytes, "max-boundary-bytes", 0, "maximum boundary payload bytes")
		flags.IntVar(&options.loadOptions.MaxArtifactBytes, "max-artifact-bytes", 0, "maximum linked package bytes")
		flags.DurationVar(&options.limits.MaxScopeDuration, "max-scope-duration", 0, "deadline for initialization and named scopes")
		flags.DurationVar(&options.runTimeout, "timeout", 0, "maximum main execution time, zero uses the process lifetime")
		flags.DurationVar(&options.shutdownTimeout, "shutdown-timeout", defaultShutdownTimeout, "total shutdown deadline")
	case "test":
		flags.StringVar(&options.tests.run, "run", ".", "run tests matching the regular expression")
		flags.StringVar(&options.tests.skip, "skip", "", "skip tests matching the regular expression")
		flags.IntVar(&options.tests.count, "count", 1, "execute each selected package test image this many times")
		flags.Var(&options.tests.changedFiles, "changed-file", "select tests affected by a working-directory-relative source file; repeatable")
	}
	if err := flags.Parse(args); err != nil {
		return buildOptions{}, nil, err
	}
	if options.limits.MaxSteps < -1 {
		return buildOptions{}, nil, errors.New("-max-steps must be -1 or nonnegative")
	}
	if options.runTimeout < 0 {
		return buildOptions{}, nil, errors.New("-timeout cannot be negative")
	}
	options.rpcAddress = strings.TrimSpace(options.rpcAddress)
	if options.remoteExec && options.rpcAddress == "" {
		return buildOptions{}, nil, errors.New("-exec-remote requires -rpc")
	}
	if options.rpcAddress != "" && options.rpcTimeout <= 0 {
		return buildOptions{}, nil, errors.New("-rpc-timeout must be positive")
	}
	level, err := compiler.ParseOptimizationLevel(optimization)
	if err != nil {
		return buildOptions{}, nil, err
	}
	options.optimization = level
	options.codeMode, err = compiler.ParseCodeMode(codeMode)
	if err != nil {
		return buildOptions{}, nil, err
	}
	if options.profileOut != "" {
		options.symbols = true
	}
	return options, flags.Args(), nil
}

type buildContext struct {
	locations   *workspace.SourceLocations
	options     buildOptions
	module      *workspace.Directory
	sources     workspace.SourceSet
	roots       []string
	sourceRoot  string
	explicit    bool
	cache       *cache.DiskBackend
	cacheConfig compilerCacheSettings
}

func loadBuildContext(environment commandEnvironment, options buildOptions, operands []string) (*buildContext, error) {
	if options.profilePath != "" {
		options.profilePath = environment.path(options.profilePath)
	}
	var sourceFiles int
	for _, operand := range operands {
		switch {
		case strings.HasSuffix(operand, ".go"):
			return nil, fmt.Errorf("source file %q must use .mgo", operand)
		case strings.HasSuffix(operand, ".mgo"):
			sourceFiles++
		}
	}
	explicit := sourceFiles != 0
	if explicit && sourceFiles != len(operands) {
		return nil, errors.New("source files and package patterns cannot be mixed")
	}

	library := stdlib.Open()
	standardSources, err := workspace.StandardLibrary(library)
	if err != nil {
		return nil, err
	}
	var leadingSources []workspace.SourceSet
	locations := &workspace.SourceLocations{}
	var module *workspace.Directory
	var roots []string
	var sourceRoot string
	if explicit {
		files, directory, loadErr := loadExplicitSourceFiles(environment.workingDir, operands, target.Target{Tags: options.tags})
		if loadErr != nil {
			return nil, loadErr
		}
		leadingSources = append(leadingSources, files)
		roots = []string{workspace.CommandLinePackage}
		sourceRoot = directory
		additional, loadErr := options.sources.load(environment, true)
		if loadErr != nil {
			return nil, loadErr
		}
		if additional.Sources != nil {
			locations = additional.Locations
			leadingSources = append(leadingSources, additional.Sources)
		}
		if err := locations.Add(directory, files); err != nil {
			return nil, err
		}
	} else {
		foundModule, loadErr := options.sources.load(environment, false)
		if loadErr != nil {
			return nil, loadErr
		}
		module = &foundModule
		locations = module.Locations
		roots, loadErr = workspace.SelectPackages(module.Root, module.Root, module.ModulePath, module.Documents, operands)
		if loadErr != nil {
			return nil, loadErr
		}
		sourceRoot = module.Root
	}
	if module != nil {
		leadingSources = append(leadingSources, module.Sources)
	}
	leadingSources = append(leadingSources, standardSources)
	sources, err := workspace.MergeSourceSets(leadingSources...)
	if err != nil {
		return nil, err
	}
	cacheConfig, err := environment.compilerCacheSettings()
	if err != nil {
		return nil, err
	}
	backend, err := cache.NewDiskBackendWithLimit(cacheConfig.root, cacheConfig.maxBytes)
	if err != nil {
		return nil, err
	}
	if err := backend.Trim(); err != nil {
		return nil, err
	}
	return &buildContext{
		locations: locations, options: options, module: module, sources: sources,
		roots: roots, sourceRoot: sourceRoot, explicit: explicit, cache: backend, cacheConfig: cacheConfig,
	}, nil
}

func (build *buildContext) openCompiler() (*compiler.Compiler, error) {
	var profile *compiler.Profile
	if build.options.profilePath != "" {
		file, err := os.Open(build.options.profilePath)
		if err != nil {
			return nil, err
		}
		const maxProfileBytes = 16 << 20
		data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
		err = errors.Join(err, file.Close())
		if err != nil {
			return nil, err
		}
		if len(data) > maxProfileBytes {
			return nil, fmt.Errorf("PGO profile exceeds %d bytes", maxProfileBytes)
		}
		if err := json.Unmarshal(data, &profile); err != nil {
			return nil, fmt.Errorf("decode PGO profile: %w", err)
		}
		if profile == nil {
			return nil, errors.New("PGO profile must be an object")
		}
	}
	var report func(compiler.InlineDecision)
	if build.options.traceInline {
		report = func(d compiler.InlineDecision) {
			fmt.Fprintf(build.options.traceOutput, "%s:%d:%d %s.%s -> %s.%s: %s (HIR cost %d)\n", d.Site.File, d.Site.Line, d.Site.Column, d.CallerModule, d.Caller, d.CalleeModule, d.Callee, d.Reason, d.Cost)
		}
	}
	return compiler.New(compiler.Options{
		Sources: build.sources, Target: target.Target{Tags: append([]string(nil), build.options.tags...)}, Cache: cache.New(build.cache),
		CacheVerify: build.cacheConfig.verify, CacheHash: build.cacheConfig.hash,
		TraceCache:   newCacheTrace(build.cacheConfig, build.options.traceOutput),
		TraceInline:  report,
		Optimization: build.options.optimization,
		CodeMode:     build.options.codeMode,
		Profile:      profile,
		Symbols:      build.options.symbols,
	})
}

func (build *buildContext) openEndpoint(ctx context.Context) (*rpc.Endpoint, error) {
	if build.options.rpcAddress == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	remoteCtx, cancel := context.WithTimeout(ctx, build.options.rpcTimeout)
	defer cancel()
	return rpcgateway.Dial(remoteCtx, build.options.rpcAddress, rpcgateway.DialOptions{})
}

func newCacheTrace(settings compilerCacheSettings, writer io.Writer) func(cache.Event) {
	if !settings.trace && !settings.hash {
		return nil
	}
	if writer == nil {
		writer = io.Discard
	}
	return func(event cache.Event) {
		if len(event.MaterialJSON) != 0 {
			if settings.hash {
				fmt.Fprintf(writer, "cache %s %s %s\n%s\n", event.Kind, event.ModulePath, event.ActionKey, event.MaterialJSON)
			}
			return
		}
		if settings.trace {
			fmt.Fprintf(writer, "cache %s %s action=%s artifact=%s %s\n", event.Kind, event.ModulePath, event.ActionKey, event.ArtifactHash, event.Reason)
		}
	}
}

func writeDiagnostics(writer io.Writer, diagnostics []source.Diagnostic) {
	if writer == nil {
		return
	}
	for _, diagnostic := range diagnostics {
		fmt.Fprintln(writer, formatDiagnostic(diagnostic))
	}
}

func formatDiagnostic(diagnostic source.Diagnostic) string {
	location := diagnostic.Primary.Start
	if location.File != "" && location.Line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s: %s", location.File, location.Line, location.Column, diagnostic.Code, diagnostic.Message)
	}
	return fmt.Sprintf("%s: %s", diagnostic.Code, diagnostic.Message)
}

type stringList []string

func (values *stringList) Set(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("empty value")
	}
	*values = append(*values, value)
	return nil
}

func (values *stringList) String() string { return strings.Join(*values, ",") }
