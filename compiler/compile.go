package compiler

import (
	"bytes"
	"context"
	"encoding/gob"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/emit"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/lower"
	"github.com/d7z-team/mini-go/compiler/optimize"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/specialize"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/compiler/workspace"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type Result struct {
	Target         target.Target
	Artifacts      map[string]ir.Artifact
	PackageSymbols map[string]ir.PackageSymbols
	// ArtifactHashes identify artifacts with their dependency hashes bound.
	ArtifactHashes map[string]string
	// PackageActionHashes identify unbound package artifacts stored by compile actions.
	PackageActionHashes map[string]string
	ExportData          map[string]cache.PackageData
	ExportHashes        map[string]string
	Order               []string
	GraphHash           string
	Diagnostics         []source.Diagnostic
	Stats               Stats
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
	Symbols          bool
	PreviousAnalysis *AnalysisResult
	workspace        *workspace.Loader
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
	if r.Artifacts == nil {
		return ir.Artifact{}, false
	}
	artifact, ok := r.Artifacts[strings.TrimSpace(modulePath)]
	return artifact, ok
}

type compiledPackage struct {
	CacheArtifact cache.CompiledArtifact
	Artifact      ir.Artifact
	Symbols       ir.PackageSymbols
	Checked       check.CheckedProgram
	ExportData    cache.PackageData
	Diagnostics   []source.Diagnostic
}

func (r compiledPackage) OK() bool {
	return !source.HasErrors(r.Diagnostics)
}

func compileParsedPackageWithLimits(ctx context.Context, parsed workspace.OwnedPackage, previous *check.CheckedProgram, options lower.Options, dependencies map[string]cache.PackageData, limits Limits, optimization OptimizationLevel, report func(InlineDecision)) (compiledPackage, error) {
	if previous == nil {
		parsed.Syntax.DiscardDocuments()
	}
	packageDependencies := make(map[string]cache.PackageData)
	pending := append([]string(nil), parsed.Imports...)
	for next := 0; next < len(pending); next++ {
		path := pending[next]
		if _, seen := packageDependencies[path]; seen {
			continue
		}
		data, ok := dependencies[path]
		if !ok {
			continue
		}
		packageDependencies[path] = data
		for _, requirement := range data.Requirements {
			if requirement.Kind == ir.RequirementSource {
				pending = append(pending, requirement.ModulePath)
			}
		}
	}
	// Runtime exports contain concrete declarations. Source analysis also needs
	// the signatures of generic templates, including file-scoped dot imports.
	options.Dependencies = append([]check.DependencyPackage(nil), options.Dependencies...)
	// Checked templates can refer to values in their own dependency closure.
	// Keep that metadata available; file imports still control source visibility.
	dependencyArtifacts := make(map[string]ir.Artifact, len(packageDependencies))
	for path, data := range packageDependencies {
		dependencyArtifacts[path] = ir.Artifact{TypeTable: data.TypeTable, Constants: data.Constants, Exports: data.Exports}
	}
	dependencyPaths := make([]string, 0, len(packageDependencies))
	for path := range packageDependencies {
		dependencyPaths = append(dependencyPaths, path)
	}
	sort.Strings(dependencyPaths)
	for _, path := range dependencyPaths {
		index := -1
		for i := range options.Dependencies {
			if options.Dependencies[i].ModulePath == path {
				index = i
				break
			}
		}
		if index < 0 {
			index = len(options.Dependencies)
			options.Dependencies = append(options.Dependencies, check.DependencyPackage{ModulePath: path})
		}
		dependency := &options.Dependencies[index]
		dependency.Members = append([]check.DependencyExport(nil), dependency.Members...)
		for _, export := range packageDependencies[path].Exports {
			found := false
			for _, member := range dependency.Members {
				found = found || member.Name == export.Name
			}
			if !found {
				dependency.Members = append(dependency.Members, dependencyExportInfo(path, dependencyArtifacts[path], export, dependencyArtifacts))
			}
		}
	}
	for i := range options.Dependencies {
		dependency := &options.Dependencies[i]
		dependency.Members = append([]check.DependencyExport(nil), dependency.Members...)
		path := dependency.ModulePath
		data := dependencies[path]
		ops := make(map[string][]string, len(data.AssemblyExports))
		for _, e := range data.AssemblyExports {
			ops[e.ID] = e.RequiredOps
		}
		for j := range dependency.Members {
			m := &dependency.Members[j]
			if required, ok := ops[m.ID]; ok {
				m.RequiredOps = append([]string{}, required...)
			}
		}
		for _, template := range data.GenericTemplates {
			switch template.Kind {
			case "method":
				if len(template.TypeParams) == 0 {
					continue
				}
				owner := genericReceiverName(template.Decl.Func.Receiver.Type)
				method := check.DependencyTypeMethod{Name: template.Decl.Func.Name, Receiver: template.Receiver, Signature: template.Type, ModulePath: path}
				for _, param := range template.TypeParams {
					method.TypeParams = append(method.TypeParams, check.DependencyTypeParameter{Name: param.Name, Binding: param.Binding, Constraint: param.Constraint})
				}
				for j := range dependency.Members {
					if dependency.Members[j].Kind == check.ObjectType && dependency.Members[j].Name == owner {
						dependency.Members[j].Methods = append(dependency.Members[j].Methods, method)
						break
					}
				}
			case "function":
				params := make([]string, len(template.Decl.Func.TypeParams))
				for i, param := range template.Decl.Func.TypeParams {
					params[i] = param.Name
				}
				var ops []string
				if template.Decl.Func.Assembly {
					ops = append([]string{}, template.RequiredOps...)
				}
				dependency.Members = append(dependency.Members, check.DependencyExport{
					RequiredOps: ops, ModulePath: path, Name: template.Name, Kind: check.ObjectFunc, Type: template.Type, TypeParams: params,
				})
			case "type":
				export := check.DependencyExport{ModulePath: path, Name: template.Name, Kind: check.ObjectType, Type: template.Type}
				for _, param := range template.Decl.Type.TypeParams {
					export.TypeParams = append(export.TypeParams, param.Name)
				}
				if node, ok := data.TypeTable.Named(types.TypeKey{ModulePath: path, DeclID: types.DeclID(template.Name)}); ok {
					export.Underlying = types.FormatWithTable(&data.TypeTable, node.Underlying)
				}
				dependency.Members = append(dependency.Members, export)
			}
		}
	}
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
			MaxSpecializations: limits.MaxSpecializations, MaxDiagnostics: limits.MaxDiagnostics,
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
		checked, err = analyzeProgram(ctx, specialized, options.Dependencies, limits)
		if err != nil {
			return compiledPackage{}, err
		}
	}
	hirProgram, diagnostics := lower.Lower(checked, options)
	if len(diagnostics) != 0 {
		return compiledPackage{Diagnostics: boundedDiagnostics(diagnostics, limits.MaxDiagnostics)}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	inlineExports := optimize.ExportInlineBodies(hirProgram)
	imports := map[string]optimize.InlineModule{}
	if optimization != OptimizationNone {
		for path, data := range packageDependencies {
			if len(data.AssemblyBodies) == 0 {
				continue
			}
			var bodies []hir.Function
			if err := gob.NewDecoder(bytes.NewReader(data.AssemblyBodies)).Decode(&bodies); err != nil {
				return compiledPackage{}, err
			}
			imports[path] = optimize.InlineModule{Functions: bodies, Types: &data.TypeTable}
		}
	}
	hirProgram, err = optimize.ApplyWithImports(hirProgram, optimize.Level(optimization), imports, report)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.optimize", "optimize module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	artifact, symbols, err := emit.LowerUnvalidatedWithSymbols(hirProgram)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.emit", "lower module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	sealed, err := cache.SealArtifact(artifact)
	if err != nil {
		return compiledPackage{Diagnostics: []source.Diagnostic{diagnostic("compiler.emit", "validate module "+sourceProgram.ModulePath+": "+err.Error())}}, nil
	}
	if err := ctx.Err(); err != nil {
		return compiledPackage{}, err
	}
	if diagnostics := assemblyDiagnostics(artifact, symbols, options.Dependencies, parsed.Source.Files); len(diagnostics) > 0 {
		return compiledPackage{Diagnostics: diagnostics}, nil
	}
	packageData, err := buildPackageData(sourceProgram, artifact, sealed.Hash(), symbols, sourceChecked.Info, inlineExports)
	if err != nil {
		return compiledPackage{}, err
	}
	return compiledPackage{Artifact: artifact, CacheArtifact: sealed, Symbols: symbols, Checked: sourceChecked, ExportData: packageData}, nil
}

type packageCacheLookup struct {
	Artifact      ir.Artifact
	Symbols       ir.PackageSymbols
	ExportData    cache.PackageData
	ArtifactHash  string
	ExportHash    string
	Hit           bool
	ReuseArtifact bool
	Action        cache.Action
	ActionKey     string
	Unlock        func()
}

func Compile(request Request) (Result, error) {
	return compile(request, true)
}

// Prepare keeps action artifacts unbound until reachable code has been pruned.
// Public Compile still returns fully bound, content-addressed artifacts.
func compile(request Request, bindDependencies bool) (Result, error) {
	request.Context = requestContext(request.Context)
	if err := request.Context.Err(); err != nil {
		return Result{}, err
	}
	request.Limits = normalizeCompilerLimits(request.Limits)
	if err := validateOptimizationLevel(request.Optimization); err != nil {
		return Result{}, err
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
		return compileWorkspace(request, nil, bindDependencies)
	}
	return compileWorkspace(request, &workspaceBuildCache{request: request}, bindDependencies)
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
