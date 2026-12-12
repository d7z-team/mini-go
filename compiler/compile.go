package compiler

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/emit"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/lower"
	"github.com/d7z-team/mini-go/compiler/optimize"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/specialize"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type Result struct {
	Target   target.Target
	Packages map[string]cache.CompiledPackage
	// ArtifactHashes identify package code independently of image bindings.
	ArtifactHashes map[string]string
	ExportHashes   map[string]string
	Order          []string
	GraphHash      string
	Diagnostics    []source.Diagnostic
	Stats          Stats
}

type Stats struct {
	PackagesScanned    int
	PackagesParsed     int
	PackagesAnalyzed   int
	PackagesLowered    int
	PackagesCompiled   int
	PackageCacheHits   int
	PackageCacheMisses int
	PrepareCacheHits   int
	PrepareCacheMisses int
	ImagesLinked       int
	TestsDiscovered    int
}

type InlineDecision = optimize.InlineDecision

type Request struct {
	Context          context.Context
	Root             string
	Target           target.Target
	Sources          workspace.SourceSet
	EntryPoints      []EntryPoint
	Cache            cache.Cache
	CacheVerify      bool
	CacheHash        bool
	TraceCache       func(cache.Event)
	TraceInline      func(InlineDecision)
	Limits           Limits
	HostCapabilities map[string][]string
	Optimization     OptimizationLevel
	CodeMode         CodeMode
	Profile          *Profile
	Symbols          bool
	PreviousAnalysis *AnalysisResult
	workspace        *workspace.Loader
	profileHash      string
}

func loadHeaderGraph(request Request, roots []string) (workspace.HeaderGraph, error) {
	limits := request.Limits.workspaceLimits()
	if request.workspace != nil {
		return request.workspace.LoadHeadersForRoots(roots)
	}
	return workspace.LoadHeadersForRootsWithLimits(roots, request.Sources, request.Target, limits)
}

func (r Result) OK() bool {
	return !source.HasErrors(r.Diagnostics)
}

func (r Result) Artifact(modulePath string) (ir.Artifact, bool) {
	if r.Packages == nil {
		return ir.Artifact{}, false
	}
	artifact, ok := r.Packages[strings.TrimSpace(modulePath)]
	return artifact.Code().Copy(), ok
}

// CopyArtifacts returns independently owned build data for editing a graph.
func (r Result) CopyArtifacts() map[string]ir.Artifact {
	out := make(map[string]ir.Artifact, len(r.Packages))
	for path, pkg := range r.Packages {
		out[path] = pkg.Code().Copy()
	}
	return out
}

type compiledPackage struct {
	Cached      cache.CompiledPackage
	Artifact    ir.Artifact
	Symbols     ir.PackageSymbols
	Checked     check.CheckedProgram
	ExportData  cache.PackageData
	Diagnostics []source.Diagnostic
}

func (r compiledPackage) OK() bool {
	return !source.HasErrors(r.Diagnostics)
}

func compileParsedPackageWithLimits(ctx context.Context, parsed workspace.OwnedPackage, previous *check.CheckedProgram, dependencies map[string]cache.CompiledPackage, limits Limits, optimization OptimizationLevel, report func(InlineDecision), profile *Profile) (compiledPackage, error) {
	if previous == nil {
		parsed.Syntax.DiscardDocuments()
	}
	packageDependencies, semanticImports := loadDependencyExports(parsed.Imports, dependencies)
	options := lower.Options{Dependencies: semanticImports}
	var sourceChecked check.CheckedProgram
	var err error
	if previous != nil {
		sourceChecked = *previous
	} else {
		sourceChecked, _, err = analyzeParsedProgram(ctx, parsed.Syntax, options.Dependencies, limits)
	}
	if err != nil {
		return compiledPackage{}, err
	}
	sourceProgram := sourceChecked.Program
	semanticDiagnostics := sourceChecked.Info.Diagnostics
	if len(semanticDiagnostics) != 0 {
		return compiledPackage{Checked: sourceChecked, Diagnostics: boundedDiagnostics(semanticDiagnostics, limits.MaxDiagnostics)}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	checked := sourceChecked
	if specialize.Required(sourceChecked, packageDependencies) {
		specialized, genericDiagnostics, err := specialize.ApplyWithLimits(sourceChecked, packageDependencies, specialize.Limits{
			Context: ctx, MaxSpecializations: limits.MaxSpecializations, MaxDiagnostics: limits.MaxDiagnostics,
		})
		if err != nil {
			return compiledPackage{}, err
		}
		if len(genericDiagnostics) != 0 {
			return compiledPackage{Diagnostics: genericDiagnostics}, nil
		}
		if err := ctx.Err(); err != nil {
			return compiledPackage{}, err
		}
		checked = specialized
		if checked.Info == nil {
			checked = check.CheckMaterialized(sourceChecked, checked.Program, check.AnalyzeOptions{
				Dependencies: options.Dependencies,
				Limits: ast.Limits{
					MaxDepth: limits.MaxSyntaxDepth, MaxNodes: limits.MaxASTNodes, MaxDiagnostics: limits.MaxDiagnostics,
				},
			})
			if err := ctx.Err(); err != nil {
				return compiledPackage{}, err
			}
		}
	}
	hirProgram, diagnostics := lower.Lower(checked, options)
	if len(diagnostics) != 0 {
		return compiledPackage{Diagnostics: boundedDiagnostics(diagnostics, limits.MaxDiagnostics)}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	imports := map[string]optimize.InlineModule{}
	inlineUses := make(map[cache.InlineReference]string)
	var inlineErr error
	if optimization != OptimizationNone {
		for path, data := range packageDependencies {
			hashes := make(map[string]string, len(data.InlineHashes))
			for _, body := range data.InlineHashes {
				hashes[body.Function] = body.Hash
			}
			effects := data.EffectSummaries()
			imports[path] = optimize.InlineModule{Types: &data.TypeTable, Effects: effects, Load: func(id string) (hir.Function, bool) {
				fn, ok, err := data.InlineFunction(id)
				if err != nil {
					inlineErr = err
				}
				return fn, ok
			}, RecordEffect: func(id string) {
				reference := cache.InlineReference{ModulePath: path, Function: "@effects/" + id}
				if _, recorded := inlineUses[reference]; recorded {
					return
				}
				hash := ""
				if summary, ok := effects[id]; ok {
					hash = (cache.FunctionEffect{Function: id, Effects: summary}).Fingerprint().Hash
				}
				inlineUses[reference] = hash
			}, RecordUse: func(id string) {
				inlineUses[cache.InlineReference{ModulePath: path, Function: id}] = hashes[id]
			}}
		}
	}
	effects := optimize.AnalyzeEffects(hirProgram, imports)
	inlineExports := optimize.ExportInlineBodiesWithEffects(hirProgram, effects)
	hirProgram, err = optimize.ApplyWithProfile(hirProgram, optimize.Level(optimization), imports, report, profile)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.optimize", "optimize module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	if inlineErr != nil {
		return compiledPackage{}, inlineErr
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	artifact, symbols, err := emit.LowerUnvalidatedWithSymbols(hirProgram)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.emit", "lower module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	sealed, err := ir.FreezePackage(artifact)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.emit", "validate module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	if diagnostics := assemblyDiagnostics(artifact, symbols, options.Dependencies, parsed.Source.Files); len(diagnostics) > 0 {
		return compiledPackage{Diagnostics: diagnostics}, nil
	}
	packageData, err := buildPackageData(sourceProgram, artifact, sealed.Hash(), symbols, sourceChecked.Info, inlineExports, effects)
	if err != nil {
		return compiledPackage{}, err
	}
	for ref, hash := range inlineUses {
		packageData.InlineDependencies = append(packageData.InlineDependencies, cache.InlineDependency{ModulePath: ref.ModulePath, Function: ref.Function, Hash: hash})
	}
	sort.Slice(packageData.InlineDependencies, func(i, j int) bool {
		left, right := packageData.InlineDependencies[i], packageData.InlineDependencies[j]
		if left.ModulePath != right.ModulePath {
			return left.ModulePath < right.ModulePath
		}
		return left.Function < right.Function
	})
	symbols.CodeHash = sealed.Hash()
	cached, err := cache.NewCompiledPackage(sealed, symbols, packageData)
	if err != nil {
		return compiledPackage{}, err
	}
	return compiledPackage{Cached: cached, Artifact: artifact, Symbols: symbols, Checked: sourceChecked, ExportData: packageData}, nil
}

type packageCacheLookup struct {
	Package       cache.CompiledPackage
	ArtifactHash  string
	ExportHash    string
	Hit           bool
	ReuseArtifact bool
	Action        cache.CompileAction
	ActionKey     string
	Unlock        func()
}

func Compile(request Request) (Result, error) {
	return compile(request)
}

func compile(request Request) (Result, error) {
	request.Context = requestContext(request.Context)
	if err := request.Context.Err(); err != nil {
		return Result{}, err
	}
	var profileErr error
	if request.profileHash == "" {
		request.Profile, request.profileHash, profileErr = request.Profile.Normalize()
	}
	if profileErr != nil {
		return Result{}, profileErr
	}
	request.Limits = normalizeCompilerLimits(request.Limits)
	if err := validateOptimizationLevel(request.Optimization); err != nil {
		return Result{}, err
	}
	if request.CodeMode > CodeReloadable {
		return Result{}, fmt.Errorf("unsupported code mode %d", request.CodeMode)
	}
	normalizedTarget, err := target.Normalize(request.Target)
	if err != nil {
		return Result{}, err
	}
	request.Target = normalizedTarget
	// Built-in caches validate artifacts before exposing a hit. Adapt custom
	// caches at the public boundary before reusing their structured results.
	switch request.Cache.(type) {
	case nil, cache.Store, *cache.Store, *cache.TransientCache, *sessionCache:
	default:
		session := newSessionCache(request.Cache, cache.TransientConfig{})
		defer session.Close()
		request.Cache = session
	}
	if request.Cache == nil && !request.CacheHash {
		return compileWorkspace(request, nil)
	}
	return compileWorkspace(request, &workspaceBuildCache{request: request})
}

func requestContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func diagnostic(code, message string) source.Diagnostic {
	return source.Diagnostic{
		Code:     source.DiagnosticCode(code),
		Severity: "error",
		Message:  message,
	}
}
