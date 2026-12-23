package language

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/analysis"
	docgen "github.com/d7z-team/mini-go/compiler/doc"
	"github.com/d7z-team/mini-go/compiler/format"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

type Config struct {
	Root                string
	Target              target.Target
	Sources             workspace.SourceSet
	Documents           workspace.SourceSet
	URI                 func(modulePath, path string) DocumentURI
	Limits              Limits
	RenderDocumentation func(docgen.Catalog) func(string, docgen.Comment) string
	FormatSource        func(string, string, string) format.Result
}

type indexedOccurrence struct {
	// The immutable package owns the occurrence array for this snapshot.
	*analysis.Occurrence
	ModulePath string
	Key        string
}

type Snapshot struct {
	workspaceDiagnostics []source.Diagnostic
	generation           uint64
	partial              bool
	documents            map[DocumentURI]Document
	packages             map[string]analysis.Package
	documentation        docgen.Catalog
	diagnostics          map[DocumentURI][]Diagnostic
	indexes              map[string]*packageIndex
	byPath               map[workspace.SourceLocation]DocumentURI
	variants             map[DocumentURI]string
	occurrences          map[DocumentURI][]indexedOccurrence
	resultIDs            map[DocumentURI]string
	checked              analysis.WorkspaceResult
	renderComment        func(string, docgen.Comment) string
	inputs               map[DocumentURI]Document
	internalOwners       map[string]string
}

type Engine struct {
	sourceDiagnostics   []source.Diagnostic
	root                string
	target              target.Target
	limits              Limits
	store               *DocumentStore
	base                map[DocumentURI]string
	baseSource          workspace.SourceSet
	uriFor              func(string, string) DocumentURI
	snapshot            *Snapshot
	renderDocumentation func(docgen.Catalog) func(string, docgen.Comment) string
	formatSource        func(string, string, string) format.Result
}

func NewEngine(config Config) (*Engine, error) {
	return NewEngineContext(context.Background(), config)
}

// NewEngineContext constructs the initial immutable semantic snapshot.
func NewEngineContext(ctx context.Context, config Config) (*Engine, error) {
	return newEngine(ctx, config, true)
}

func newEngine(ctx context.Context, config Config, analyze bool) (*Engine, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if config.Sources == nil {
		return nil, errors.New("nil LSP source set")
	}
	normalizedTarget, err := target.Normalize(config.Target)
	if err != nil {
		return nil, err
	}
	limits := config.Limits
	if limits.MaxFileBytes <= 0 {
		limits = DefaultLimits()
	}
	uriFor := config.URI
	if uriFor == nil {
		uriFor = func(modulePath, path string) DocumentURI {
			return DocumentURI("mini-go://" + modulePath + "/" + path)
		}
	}
	editableSources := config.Documents
	if editableSources == nil {
		editableSources = config.Sources
	}
	var discoveryDiagnostics []source.Diagnostic
	paths, err := editableSources.PackagePaths()
	if err != nil {
		discoveryDiagnostics = append(discoveryDiagnostics, source.Diagnostic{Code: "workspace.source.read", Severity: source.SeverityError, Message: err.Error()})
	}
	paths = slices.DeleteFunc(slices.Clone(paths), workspace.IsPrivateStandardPath)
	engine := &Engine{
		renderDocumentation: config.RenderDocumentation,
		formatSource:        config.FormatSource,
		root:                strings.TrimSpace(config.Root),
		target:              normalizedTarget,
		limits:              limits,
		store:               NewDocumentStore(limits),
		base:                map[DocumentURI]string{},
		baseSource:          config.Sources,
		uriFor:              uriFor,
	}
	if engine.formatSource == nil {
		engine.formatSource = format.Source
	}
	for _, modulePath := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pkg, ok, err := editableSources.Package(modulePath)
		if err != nil {
			discoveryDiagnostics = append(discoveryDiagnostics, source.Diagnostic{ModulePath: modulePath, Code: "workspace.source.read", Severity: source.SeverityError, Message: err.Error()})
			continue
		}
		if !ok {
			continue
		}
		files := slices.Concat(pkg.Files, pkg.TestFiles)
		for _, file := range files {
			documentURI := uriFor(modulePath, file.Path)
			identity := DocumentIdentity{URI: documentURI, ModulePath: modulePath, Path: file.Path}
			if err := engine.store.Seed(identity, file.Text); err != nil {
				return nil, err
			}
			engine.base[identity.URI] = file.Text
		}
	}
	if engine.root == "" {
		discoveryDiagnostics = append(discoveryDiagnostics, source.Diagnostic{Code: "workspace.root.missing", Severity: source.SeverityError, Message: "missing LSP workspace root module"})
	}
	engine.sourceDiagnostics = discoveryDiagnostics
	if !analyze {
		return engine, nil
	}
	if err := engine.Analyze(ctx); err != nil {
		return nil, err
	}
	return engine, nil
}

func (e *Engine) Snapshot() *Snapshot { return e.snapshot }

// Documents returns an owned map of immutable text views.
func (s *Snapshot) Documents() map[DocumentURI]Document { return maps.Clone(s.documents) }
func (s *Snapshot) ResultID(uri DocumentURI) string     { return s.resultIDs[uri] }
func (s *Snapshot) ReuseStats() (checked, reused int) {
	return s.checked.Stats.PackagesAnalyzed, s.checked.Stats.PackageCacheHits
}

func (s *Snapshot) WorkspaceDiagnostics() []source.Diagnostic {
	items := append([]source.Diagnostic(nil), s.workspaceDiagnostics...)
	for i := range items {
		items[i].Related = append([]source.RelatedDiagnostic(nil), items[i].Related...)
	}
	return items
}

func (s *Snapshot) Diagnostics(uri DocumentURI) []Diagnostic {
	items := append([]Diagnostic(nil), s.diagnostics[uri]...)
	for i := range items {
		items[i].RelatedInformation = append([]DiagnosticRelatedInformation(nil), items[i].RelatedInformation...)
	}
	return items
}

func (s *Snapshot) IsEditable(uri DocumentURI) bool {
	_, ok := s.inputs[uri]
	return ok
}

func (e *Engine) buildSnapshot(ctx context.Context) (*Snapshot, error) {
	sources, err := e.Sources()
	if err != nil {
		return nil, err
	}
	snapshot := &Snapshot{
		inputs:         e.store.documents,
		documents:      maps.Clone(e.store.documents),
		byPath:         make(map[workspace.SourceLocation]DocumentURI, len(e.store.documents)),
		variants:       map[DocumentURI]string{},
		internalOwners: map[string]string{},
		indexes:        map[string]*packageIndex{},
		occurrences:    map[DocumentURI][]indexedOccurrence{},
		diagnostics:    map[DocumentURI][]Diagnostic{},
		resultIDs:      map[DocumentURI]string{},
		generation:     1,
	}
	roots := map[string]bool{}
	testRoots := map[string]bool{}
	for uri, document := range snapshot.inputs {
		id := document.Identity
		snapshot.byPath[workspace.SourceLocation{ModulePath: id.ModulePath, Path: id.Path}] = uri
		roots[id.ModulePath] = true
		if strings.HasSuffix(id.Path, "_test.mgo") {
			testRoots[id.ModulePath] = true
		}
	}

	discoveryDiagnostics := slices.Clone(e.sourceDiagnostics)
	limits := compiler.Limits{MaxFiles: e.limits.MaxFiles, MaxSourceBytes: e.limits.MaxFileBytes, MaxDiagnostics: e.limits.MaxDiagnostics}
	request := analysis.WorkspaceRequest{Context: ctx, Root: e.root, Sources: sources, Target: e.target, Limits: limits}
	variants, testDiagnostics, err := snapshot.selectTestPackages(request, slices.Sorted(maps.Keys(testRoots)))
	if err != nil {
		return nil, err
	}
	discoveryDiagnostics = append(discoveryDiagnostics, testDiagnostics...)
	if len(variants) > 0 {
		for _, variant := range variants {
			roots[variant.ModulePath] = true
		}
		extra, err := workspace.NewMemorySourceSet(variants)
		if err != nil {
			return nil, err
		}
		request.Sources, err = workspace.MergeSourceSets(sources, extra)
		if err != nil {
			return nil, err
		}
	}
	request.Roots = slices.Sorted(maps.Keys(roots))
	if e.snapshot != nil {
		request.Previous = &e.snapshot.checked
		snapshot.generation = e.snapshot.generation + 1
	}
	var checked analysis.WorkspaceResult
	if len(roots) > 0 {
		checked, err = analysis.CheckWorkspace(request)
	}
	if checked.Packages == nil {
		checked.Packages = map[string]analysis.Package{}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		discoveryDiagnostics = append(discoveryDiagnostics, source.Diagnostic{Code: "workspace.analysis", Severity: source.SeverityError, Message: err.Error()})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	documentationPackages := slices.Sorted(maps.Keys(checked.Packages))
	reuse := map[string]docgen.Package{}
	if e.snapshot != nil {
		for _, old := range e.snapshot.documentation.Packages {
			module := old.ModulePath
			if next, ok := checked.Packages[module]; ok && next.Checked.Info == e.snapshot.packages[module].Checked.Info {
				reuse[module] = old
			}
		}
	}
	documentation, docErr := docgen.Build(docgen.BuildRequest{Workspace: checked, Packages: documentationPackages, Reuse: reuse})
	if docErr != nil && !source.HasErrors(checked.Diagnostics) {
		return nil, docErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot.packages = maps.Clone(checked.Packages)
	snapshot.documentation = documentation
	snapshot.checked = checked
	snapshot.renderComment = func(_ string, comment docgen.Comment) string { return comment.Text }
	if e.renderDocumentation != nil {
		snapshot.renderComment = e.renderDocumentation(documentation)
	}
	e.indexDependencies(snapshot)
	// Incomplete editor buffers may have no checked package. Keep their syntax
	// local to this snapshot and never reuse it as a valid compilation.
	for _, module := range request.Roots {
		if _, ok := checked.Packages[module]; ok {
			continue
		}
		snapshot.partial = true
		pkg, ok, err := request.Sources.Package(module)
		if err != nil || !ok {
			continue
		}
		selected, diags, err := workspace.SelectPackage(pkg, e.target)
		if err != nil || source.HasErrors(diags) {
			continue
		}
		parsed, _, err := workspace.ParsePackageWithLimits(selected, workspace.Limits{MaxFiles: limits.MaxFiles, MaxSourceBytes: limits.MaxSourceBytes, MaxDiagnostics: limits.MaxDiagnostics})
		if err != nil {
			continue
		}
		var deps []check.DependencyPackage
		for _, dep := range parsed.Imports {
			if info := checked.Packages[dep].Checked.Info; info != nil {
				deps = append(deps, check.DependencyPackage{ModulePath: dep, Package: info.Package, Members: compiler.DependencyExports(info)})
			}
		}
		snapshot.packages[module] = analysis.Index(analysis.CheckProgram(parsed.Program, check.AnalyzeOptions{Dependencies: deps}))
	}
	e.index(snapshot)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, diagnostic := range discoveryDiagnostics {
		snapshot.addDiagnostic(diagnostic)
	}
	for _, diagnostic := range checked.Diagnostics {
		snapshot.addDiagnostic(diagnostic)
	}
	for uri, diagnostics := range snapshot.diagnostics {
		if e.limits.MaxDiagnostics > 0 && len(diagnostics) > e.limits.MaxDiagnostics {
			diagnostics = diagnostics[:e.limits.MaxDiagnostics]
			snapshot.workspaceDiagnostics = source.NormalizeDiagnostics(append(snapshot.workspaceDiagnostics, source.Diagnostic{Code: "workspace.diagnostic_limit", Severity: source.SeverityWarning, Message: "diagnostics truncated for " + string(uri)}))
		}
		snapshot.diagnostics[uri] = diagnostics
	}
	for uri, document := range snapshot.documents {
		if prev := e.snapshot; prev != nil && prev.resultIDs[uri] != "" &&
			prev.documents[uri].Version == document.Version && prev.documents[uri].Text == document.Text &&
			len(snapshot.diagnostics[uri]) == 0 && len(prev.diagnostics[uri]) == 0 {
			snapshot.resultIDs[uri] = prev.resultIDs[uri]
			continue
		}
		var diagnosticText strings.Builder
		for _, diagnostic := range snapshot.diagnostics[uri] {
			fmt.Fprintf(&diagnosticText, "%#v\x00", diagnostic)
		}
		snapshot.resultIDs[uri] = fmt.Sprintf("%d:%s:%s", document.Version, source.HashText(document.Text), source.HashText(diagnosticText.String()))
	}
	return snapshot, nil
}

// Test variants have their own analysis roots but refer to the physical
// documents in the tested package. Only test files use a variant for queries.
func (s *Snapshot) selectTestPackages(request analysis.WorkspaceRequest, modules []string) ([]workspace.SourcePackage, []source.Diagnostic, error) {
	var variants []workspace.SourcePackage
	var diagnostics []source.Diagnostic
	for _, module := range modules {
		pkg, ok, err := request.Sources.Package(module)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		selected, diags, err := workspace.SelectPackage(pkg, request.Target)
		if err != nil {
			return nil, nil, err
		}
		if source.HasErrors(diags) || len(selected.TestFiles) == 0 {
			continue
		}
		tests, diags, err := compiler.SelectTestSources(request.Context, selected, request.Limits)
		if err != nil {
			return nil, nil, err
		}
		for _, d := range diags {
			d.ModulePath = module
			diagnostics = append(diagnostics, d)
		}
		variants = append(variants, tests.Packages...)
		for _, variant := range tests.Packages {
			if variant.ModulePath == tests.Internal {
				s.internalOwners[variant.ModulePath] = module
			}
			for _, file := range variant.Files {
				name := file.Path
				if file.OriginPath != "" {
					name = file.OriginPath
				}
				uri, _, ok := s.Document(module, name)
				if !ok {
					continue
				}
				s.byPath[workspace.SourceLocation{ModulePath: variant.ModulePath, Path: name}] = uri
				if strings.HasSuffix(name, "_test.mgo") {
					s.variants[uri] = variant.ModulePath
				}
			}
		}
	}
	return variants, diagnostics, nil
}

// Dependency text and line indexes are shared when the source has not changed.
func (e *Engine) indexDependencies(snapshot *Snapshot) {
	for module, pkg := range snapshot.packages {
		for _, parsed := range pkg.Documents {
			file := parsed.File
			if _, _, ok := snapshot.Document(module, file.Path); ok {
				continue
			}
			uri := e.uriFor(module, file.Path)
			if _, exists := snapshot.documents[uri]; exists {
				uri = DocumentURI("mini-go://" + module + "/" + file.Path)
			}
			var doc Document
			if e.snapshot != nil {
				doc = e.snapshot.documents[uri]
			}
			if doc.Identity.ModulePath != module || doc.Identity.Path != file.Path || doc.Text != file.Text {
				doc = Document{Identity: DocumentIdentity{URI: uri, ModulePath: module, Path: file.Path}, Text: file.Text, Index: NewLineIndex(file.Text)}
			}
			snapshot.byPath[workspace.SourceLocation{ModulePath: module, Path: file.Path}] = uri
			snapshot.documents[uri] = doc
		}
	}
}

// Internal tests share package symbols with production files. External tests
// have their own package identity even though they live in the same directory.
func (s *Snapshot) symbolModule(module string) string {
	if owner := s.internalOwners[module]; owner != "" {
		return owner
	}
	return module
}

func (s *Snapshot) analysisModule(d Document) string {
	if variant := s.variants[d.Identity.URI]; variant != "" {
		return variant
	}
	return d.Identity.ModulePath
}

// LookupDocument returns an immutable view for editor content providers.
func (s *Snapshot) LookupDocument(uri DocumentURI) (Document, bool) {
	d, ok := s.documents[uri]
	return d, ok
}
