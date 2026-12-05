package compiler

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/lower"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type workspaceCompiler struct {
	request           Request
	buildCache        *workspaceBuildCache
	graph             *resolvedSourceGraph
	packages          map[string]cache.CompiledPackage
	packageCodeHashes map[string]string
	exportHash        map[string]string
	inlineInputs      map[cache.InlineReference]string
	dependencies      dependencyTraversal
	diagnostics       []source.Diagnostic
	stats             Stats
	previousAnalysis  *AnalysisResult
}

func compileWorkspace(request Request, buildCache *workspaceBuildCache) (Result, error) {
	if err := request.Context.Err(); err != nil {
		return Result{}, err
	}
	headerGraph, err := loadHeaderGraph(request, []string{request.Root})
	if err != nil {
		return Result{}, err
	}
	if err := request.Context.Err(); err != nil {
		return Result{}, err
	}
	stats := Stats{PackagesScanned: len(headerGraph.Packages)}
	if len(headerGraph.Diagnostics) != 0 {
		return Result{
			Target: headerGraph.Target, Packages: map[string]cache.CompiledPackage{}, GraphHash: headerGraph.Hash,
			Diagnostics: headerGraph.Diagnostics, Stats: stats,
		}, nil
	}
	packages := len(headerGraph.Packages)
	build := &workspaceCompiler{
		request: request, buildCache: buildCache, graph: newResolvedSourceGraph(headerGraph), stats: stats,
		packages:          make(map[string]cache.CompiledPackage, packages),
		packageCodeHashes: make(map[string]string, packages),
		exportHash:        make(map[string]string, packages),
		inlineInputs:      make(map[cache.InlineReference]string),
		dependencies:      newDependencyTraversal(packages),
	}
	if previous := request.PreviousAnalysis; previous != nil && previous.GraphHash == headerGraph.Hash &&
		previous.Target.Equal(headerGraph.Target) && previous.Limits == request.Limits && !source.HasErrors(previous.Diagnostics) {
		build.previousAnalysis = previous
	}
	if err := build.compilePackage(request.Root); err != nil {
		return Result{}, err
	}
	result := Result{
		Target: headerGraph.Target, Packages: build.packages,
		Order: build.dependencies.order, GraphHash: build.graph.hash(request.Root, build.dependencies.order),
		Diagnostics: build.diagnostics, Stats: build.stats,
	}
	if source.HasErrors(build.diagnostics) {
		return result, nil
	}
	result.ArtifactHashes = build.packageCodeHashes
	result.ExportHashes = build.exportHash
	return result, nil
}

func (c *workspaceCompiler) compilePackage(modulePath string) error {
	if err := c.request.Context.Err(); err != nil {
		return err
	}
	visit, cycle := c.dependencies.enter(modulePath)
	if !visit {
		if len(cycle) != 0 {
			c.diagnostics = append(c.diagnostics, diagnostic("compiler.workspace.module.cycle", "module dependency cycle: "+strings.Join(cycle, " -> ")))
		}
		return nil
	}
	added, diagnostics, err := c.graph.loadPackageClosure(c.request, modulePath)
	if err != nil {
		return err
	}
	c.stats.PackagesScanned += added
	c.diagnostics = append(c.diagnostics, diagnostics...)
	pkg, exists := c.graph.packages[modulePath]
	if !exists {
		if len(diagnostics) == 0 {
			c.diagnostics = append(c.diagnostics, diagnostic("compiler.workspace.module.missing", fmt.Sprintf("missing source module %q", modulePath)))
		}
		return nil
	}
	for _, dependency := range pkg.Imports {
		if err := c.compilePackage(dependency); err != nil {
			return err
		}
		if source.HasErrors(c.diagnostics) {
			return nil
		}
	}
	if err := c.request.Context.Err(); err != nil {
		return err
	}

	compiled, _, err := c.loadOrCompilePackage(pkg)
	if err != nil || source.HasErrors(c.diagnostics) {
		return err
	}
	for _, requirement := range compiled.Code().Requirements() {
		dependency := strings.TrimSpace(requirement.ModulePath)
		if requirement.Kind != ir.RequirementSource || dependency == "" || c.packageCodeHashes[dependency] != "" {
			continue
		}
		if err := c.compilePackage(dependency); err != nil {
			return err
		}
		if source.HasErrors(c.diagnostics) {
			return nil
		}
	}
	hash := compiled.Hash()
	c.packages[modulePath] = compiled
	c.packageCodeHashes[modulePath] = hash
	c.exportHash[modulePath] = compiled.ExportHash()
	for _, body := range compiled.CopyOptimizationHashes() {
		c.inlineInputs[cache.InlineReference{ModulePath: modulePath, Function: body.Function}] = body.Hash
	}
	c.dependencies.complete(modulePath)
	return nil
}

func (c *workspaceCompiler) loadOrCompilePackage(pkg workspace.PackageHeader) (cache.CompiledPackage, packageCacheLookup, error) {
	if err := c.request.Context.Err(); err != nil {
		return cache.CompiledPackage{}, packageCacheLookup{}, err
	}
	cached := packageCacheLookup{}
	var err error
	if c.buildCache != nil {
		cached, err = c.buildCache.Lookup(pkg, c.exportHash, c.inlineInputs)
		if err != nil {
			return cache.CompiledPackage{}, cached, err
		}
		if cached.Hit {
			c.stats.PackageCacheHits++
		} else {
			c.stats.PackageCacheMisses++
		}
	}
	if cached.Hit && cached.ReuseArtifact {
		if err := c.request.Context.Err(); err != nil {
			return cache.CompiledPackage{}, cached, err
		}
		return cached.Package, cached, nil
	}

	release := cached.Unlock
	if release != nil {
		defer func() {
			if release != nil {
				release()
			}
		}()
	}
	var parsed workspace.OwnedPackage
	var previous *check.CheckedProgram
	if c.previousAnalysis != nil {
		if analyzed, ok := c.previousAnalysis.Packages[pkg.Source.ModulePath]; ok && analyzed.Checked.Info != nil {
			previous = &analyzed.Checked
			parsed.Imports = pkg.Imports
		}
	}
	if previous == nil {
		var diagnostics []source.Diagnostic
		parsed, diagnostics, err = pkg.ParseSnapshotWithLimits(c.request.Limits.workspaceLimits())
		c.stats.PackagesParsed++
		if err != nil {
			return cache.CompiledPackage{}, cached, err
		}
		if len(diagnostics) != 0 {
			c.diagnostics = append(c.diagnostics, diagnostics...)
			return cache.CompiledPackage{}, cached, nil
		}
	}
	if err := c.request.Context.Err(); err != nil {
		return cache.CompiledPackage{}, cached, err
	}
	if previous == nil {
		c.stats.PackagesAnalyzed++
	}
	compiled, err := compileParsedPackageWithLimits(c.request.Context, parsed, previous, lower.Options{}, c.packages, c.request.Limits, c.request.Optimization, c.request.TraceInline, c.request.Profile)
	if err != nil {
		return cache.CompiledPackage{}, cached, err
	}
	if compiled.Artifact.Module.Path != "" {
		c.stats.PackagesLowered++
	}
	c.stats.PackagesCompiled++
	if !compiled.OK() {
		c.diagnostics = append(c.diagnostics, compiled.Diagnostics...)
		return cache.CompiledPackage{}, cached, nil
	}
	if c.buildCache != nil {
		if err := c.request.Context.Err(); err != nil {
			return cache.CompiledPackage{}, cached, err
		}
		if cached.Hit {
			if err := c.buildCache.Verify(cached, compiled.Cached); err != nil {
				return cache.CompiledPackage{}, cached, err
			}
		} else if err := c.buildCache.Store(cached, compiled.Cached); err != nil {
			return cache.CompiledPackage{}, cached, err
		}
	}
	if release != nil {
		release()
		release = nil
	}
	return compiled.Cached, cached, nil
}
