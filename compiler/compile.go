package compiler

import (
	"cmp"
	"context"
	"fmt"
	"slices"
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
	limits := request.Limits.WorkspaceLimits()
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

func (c *workspaceCompiler) compileParsedPackage(parsed workspace.OwnedPackage, previous *check.CheckedProgram) (compiledPackage, error) {
	ctx, limits := c.request.Context, c.request.Limits
	if previous == nil {
		parsed.Syntax.DiscardDocuments()
	}
	packageDependencies, semanticImports := loadDependencyExports(parsed.Imports, c.packages)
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
	data := cache.PackageData{Format: cache.ExportFormat, Version: cache.ExportVersion}
	hirProgram, diagnostics, err = c.optimizePackage(hirProgram, packageDependencies, &data)
	if err != nil || len(diagnostics) != 0 {
		return compiledPackage{Diagnostics: diagnostics}, err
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
	data.ModulePath, data.Package, data.TypeTable = artifact.Module.Path, artifact.Module.Package, artifact.TypeTable
	data.SetValidatedArtifact(&artifact, sealed.Hash())
	if err := addGenericTemplates(&data, sourceProgram, symbols, sourceChecked.Info); err != nil {
		return compiledPackage{}, err
	}
	data.ExportHash, err = data.Hash()
	if err != nil {
		return compiledPackage{}, err
	}
	symbols.CodeHash = sealed.Hash()
	cached, err := cache.NewCompiledPackage(sealed, symbols, data)
	if err != nil {
		return compiledPackage{}, err
	}
	return compiledPackage{Cached: cached, Artifact: artifact, Symbols: symbols, Checked: sourceChecked, ExportData: data}, nil
}

// optimizePackage records the exact bodies and effects used for O2 cache lookup.
// The original HIR supplies exports independently of this package's call sites.
func (c *workspaceCompiler) optimizePackage(program hir.Program, dependencies map[string]cache.PackageData, data *cache.PackageData) (hir.Program, []source.Diagnostic, error) {
	level := c.request.Optimization
	var imports map[string]optimize.InlineModule
	var inlineUses map[cache.InlineReference]bool
	var inlineErr error
	if level == OptimizationFull {
		imports = make(map[string]optimize.InlineModule, len(dependencies))
		inlineUses = make(map[cache.InlineReference]bool)
		for path, dep := range dependencies {
			imports[path] = optimize.InlineModule{
				Types:   &dep.TypeTable,
				Effects: dep.EffectSummaries(),
				Load: func(id string) (hir.Function, bool) {
					fn, ok, err := dep.InlineFunction(id)
					if err != nil {
						inlineErr = err
					}
					return fn, ok
				},
				RecordEffect: func(id string) {
					inlineUses[cache.InlineReference{ModulePath: path, Function: cache.EffectKey(id)}] = true
				},
				RecordUse: func(id string) {
					inlineUses[cache.InlineReference{ModulePath: path, Function: id}] = true
				},
			}
		}
	}
	optimized, err := optimize.ApplyWithProfile(program, optimize.Level(level), imports, c.request.TraceInline, c.request.Profile)
	if err != nil {
		return hir.Program{}, []source.Diagnostic{diagnostic("compiler.optimize", "optimize module "+program.ModulePath+": "+err.Error())}, nil
	}
	if inlineErr != nil {
		return hir.Program{}, nil, inlineErr
	}
	if level != OptimizationFull {
		return optimized, nil, nil
	}
	effects := optimize.AnalyzeEffects(program, imports)
	if err := data.SetInlineBodies(optimize.ExportInlineBodiesWithEffects(program, effects)); err != nil {
		return hir.Program{}, nil, err
	}
	data.FunctionEffects = make([]cache.FunctionEffect, 0, len(effects))
	for id, summary := range effects {
		data.FunctionEffects = append(data.FunctionEffects, cache.FunctionEffect{Function: id, Effects: summary})
	}
	slices.SortFunc(data.FunctionEffects, func(a, b cache.FunctionEffect) int {
		return cmp.Compare(a.Function, b.Function)
	})
	data.InlineDependencies = make([]cache.InlineDependency, 0, len(inlineUses))
	for ref := range inlineUses {
		data.InlineDependencies = append(data.InlineDependencies, cache.InlineDependency{
			ModulePath: ref.ModulePath, Function: ref.Function, Hash: c.inlineInputs[ref],
		})
	}
	slices.SortFunc(data.InlineDependencies, func(a, b cache.InlineDependency) int {
		return cmp.Or(cmp.Compare(a.ModulePath, b.ModulePath), cmp.Compare(a.Function, b.Function))
	})
	return optimized, nil, nil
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

func (r *Request) normalizeForCompile() error {
	r.Context = requestContext(r.Context)
	if err := r.Context.Err(); err != nil {
		return err
	}
	var err error
	if r.profileHash == "" {
		r.Profile, r.profileHash, err = r.Profile.Normalize()
		if err != nil {
			return err
		}
	}
	r.Limits = normalizeCompilerLimits(r.Limits)
	if err := validateOptimizationLevel(r.Optimization); err != nil {
		return err
	}
	if r.CodeMode > CodeReloadable {
		return fmt.Errorf("unsupported code mode %d", r.CodeMode)
	}
	r.Target, err = target.Normalize(r.Target)
	return err
}

// Compile builds the packages reachable from the root of the source graph.
func Compile(request Request) (Result, error) {
	if err := request.normalizeForCompile(); err != nil {
		return Result{}, err
	}
	return compile(request)
}

func compile(request Request) (Result, error) {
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
