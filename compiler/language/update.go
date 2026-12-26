package language

import (
	"context"
	"errors"
	"maps"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// DocumentUpdate is one ordered input operation in an atomic batch.
type DocumentUpdate struct {
	Operation string
	Identity  DocumentIdentity
	Version   int
	Text      string
	Changes   []ContentChange
}

func (e *Engine) OpenDocuments() []DocumentUpdate {
	var result []DocumentUpdate
	for _, document := range e.store.documents {
		if document.Open {
			result = append(result, DocumentUpdate{Operation: "open", Identity: document.Identity, Version: document.Version, Text: document.Text})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Identity.URI < result[j].Identity.URI })
	return result
}

// Fork shares immutable analysis and input until the next document update.
func (e *Engine) Fork() *Engine {
	candidate := *e
	return &candidate
}

// ApplyDocuments accepts an ordered batch without publishing a new analysis.
// A rejected operation leaves all input unchanged.
func (e *Engine) ApplyDocuments(updates []DocumentUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	candidate := e.Fork()
	candidate.store = e.store.clone()
	candidate.pinned = maps.Clone(e.pinned)
	for _, update := range updates {
		id := update.Identity
		switch update.Operation {
		case "attach":
			candidate.pinned[id.URI] = id.ModulePath
			continue
		case "detach":
			delete(candidate.pinned, id.URI)
			continue
		}
		if err := candidate.applyDocument(update); err != nil {
			return err
		}
	}
	e.store, e.pinned = candidate.store, candidate.pinned
	return nil
}

func (e *Engine) applyDocument(update DocumentUpdate) error {
	uri := update.Identity.URI
	switch update.Operation {
	case "suspend":
		return e.store.Suspend(uri, update.Version)
	case "open":
		if err := e.checkEditable(update.Identity); err != nil {
			return err
		}
		return e.store.Open(update.Identity, update.Version, update.Text)
	case "change":
		return e.store.Change(uri, update.Version, update.Changes)
	case "close":
		if text, ok := e.base[uri]; ok {
			return e.store.Close(uri, text)
		}
		return e.store.Delete(uri)
	default:
		return errors.New("invalid document operation")
	}
}

func (e *Engine) Open(identity DocumentIdentity, version int, text string) error {
	return e.OpenContext(context.Background(), identity, version, text)
}

// OpenContext opens a document and atomically publishes its rebuilt snapshot.
func (e *Engine) OpenContext(ctx context.Context, identity DocumentIdentity, version int, text string) error {
	return e.updateAndAnalyze(ctx, DocumentUpdate{Operation: "open", Identity: identity, Version: version, Text: text})
}

func (e *Engine) Change(uri DocumentURI, version int, changes []ContentChange) error {
	return e.ChangeContext(context.Background(), uri, version, changes)
}

// ChangeContext applies document changes and atomically publishes its rebuilt snapshot.
func (e *Engine) ChangeContext(ctx context.Context, uri DocumentURI, version int, changes []ContentChange) error {
	return e.updateAndAnalyze(ctx, DocumentUpdate{Operation: "change", Identity: DocumentIdentity{URI: uri}, Version: version, Changes: changes})
}

func (e *Engine) Close(uri DocumentURI) error {
	return e.CloseContext(context.Background(), uri)
}

// CloseContext closes a document and atomically publishes its rebuilt snapshot.
func (e *Engine) CloseContext(ctx context.Context, uri DocumentURI) error {
	return e.updateAndAnalyze(ctx, DocumentUpdate{Operation: "close", Identity: DocumentIdentity{URI: uri}})
}

func (e *Engine) updateAndAnalyze(ctx context.Context, update DocumentUpdate) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	candidate := e.Fork()
	candidate.store = e.store.clone()
	if err := candidate.applyDocument(update); err != nil {
		return err
	}
	// Unlike a batch already accepted by ApplyDocuments, this edit can
	// still be rolled back if its source view cannot be built.
	snapshot, err := candidate.buildSnapshot(ctx, candidate.activeRoots())
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.store, e.snapshot = candidate.store, snapshot
	return nil
}

func (e *Engine) checkEditable(identity DocumentIdentity) error {
	if !strings.HasSuffix(identity.Path, ".mgo") {
		return errors.New("source file must use .mgo")
	}
	if e.editable[identity.ModulePath] || identity.Script {
		return nil
	}
	for _, document := range e.store.documents {
		if document.Identity.ModulePath == identity.ModulePath {
			return nil
		}
	}
	_, found, err := e.baseSource.Package(identity.ModulePath)
	if err != nil {
		return err
	}
	if !found && (identity.ModulePath == e.root || strings.HasPrefix(identity.ModulePath, e.root+"/")) {
		return nil
	}
	return errors.New("document belongs to a read-only dependency")
}

// Query builds a private view for the specified roots, including tests where
// requested. Open buffers still override disk contents throughout the graph.
func (e *Engine) Query(ctx context.Context, roots map[string]bool) (*Engine, error) {
	if len(roots) == 0 {
		return e, nil
	}
	candidate := e.Fork()
	if err := candidate.analyze(ctx, roots); err != nil {
		return nil, err
	}
	return candidate, nil
}

func (e *Engine) Analyze(ctx context.Context) error {
	return e.analyze(ctx, e.activeRoots())
}

func (e *Engine) analyze(ctx context.Context, roots map[string]bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot, err := e.buildSnapshot(ctx, roots)
	if err != nil && ctx.Err() == nil {
		// Never publish previous positions against new text. Preserve the accepted
		// input so the next incremental update can recover from a failed analysis.
		snapshot = e.inputSnapshot()
		snapshot.partial = true
		snapshot.addDiagnostic(source.Diagnostic{Code: "workspace.analysis", Severity: source.SeverityError, Message: err.Error()})
		for uri, doc := range snapshot.documents {
			snapshot.resultIDs[uri] = "unavailable:" + source.HashText(doc.Text)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.snapshot = snapshot
	return nil
}

// Sources owns a complete overlay view, including test files and resources.
func (e *Engine) Sources() (workspace.SourceSet, error) {
	tests := map[string]bool{}
	for _, d := range e.store.documents {
		if strings.HasSuffix(d.Identity.Path, "_test.mgo") {
			tests[d.Identity.ModulePath] = true
		}
	}
	return e.sources(tests)
}

func (e *Engine) sources(tests map[string]bool) (workspace.SourceSet, error) {
	var scripts []workspace.SourcePackage
	var changes []workspace.SourceChange
	for uri, document := range e.store.documents {
		if document.Suspended {
			if !document.Identity.Script {
				changes = append(changes, workspace.SourceChange{ModulePath: document.Identity.ModulePath, Path: document.Identity.Path, Deleted: true})
			}
			continue
		}
		if text, ok := e.base[uri]; ok && text == document.Text {
			continue
		}
		if id := document.Identity; id.Script {
			pkg, err := workspace.ExplicitPackage(e.files, id.ModulePath, []source.File{{Path: id.Path, Text: document.Text}}, e.target, e.compileLimits.WorkspaceLimits())
			if err != nil {
				return nil, err
			}
			scripts = append(scripts, pkg)
			continue
		}
		changes = append(changes, workspace.SourceChange{ModulePath: document.Identity.ModulePath, Path: document.Identity.Path, Text: document.Text})
	}
	sources := e.baseSource
	if len(changes) != 0 {
		changed, err := workspace.OverlayWithTests(sources, changes, tests)
		if err != nil {
			return nil, err
		}
		sources = changed
	}
	if len(scripts) == 0 {
		return sources, nil
	}
	set, err := workspace.NewMemorySourceSet(scripts)
	if err != nil {
		return nil, err
	}
	return workspace.MergeSourceSets(sources, set)
}

// Prepare builds the supplied source revision under this engine's limits.
// The compiler reuses immutable analysis only when the complete graph, target
// and limits match; changed or partially analyzed inputs take the normal path.
func (e *Engine) Prepare(request compiler.Request) (compiler.PrepareResult, error) {
	if request.Limits.MaxFiles <= 0 || request.Limits.MaxFiles > e.limits.MaxFiles {
		request.Limits.MaxFiles = e.limits.MaxFiles
	}
	if request.Limits.MaxSourceBytes <= 0 || request.Limits.MaxSourceBytes > e.limits.MaxFileBytes {
		request.Limits.MaxSourceBytes = e.limits.MaxFileBytes
	}
	if request.Limits.MaxDiagnostics <= 0 || request.Limits.MaxDiagnostics > e.limits.MaxDiagnostics {
		request.Limits.MaxDiagnostics = e.limits.MaxDiagnostics
	}
	if e.snapshot != nil && !e.snapshot.partial {
		request.PreviousAnalysis = &e.snapshot.checked.AnalysisResult
	}
	return compiler.Prepare(request)
}

// ReplaceWorkspace prepares a new base while retaining open buffers. The
// previous facts are the incremental baseline; analysis is a separate operation.
func (e *Engine) ReplaceWorkspace(ctx context.Context, config Config) (*Engine, error) {
	if config.RenderDocumentation == nil {
		config.RenderDocumentation = e.renderDocumentation
	}
	if config.FormatSource == nil {
		config.FormatSource = e.formatSource
	}
	candidate, err := newEngine(ctx, config, false)
	if err != nil {
		return nil, err
	}
	for _, document := range e.store.documents {
		if document.Open {
			if err := candidate.store.Open(document.Identity, document.Version, document.Text); err != nil {
				return nil, err
			}
			if document.Suspended {
				if err := candidate.store.Suspend(document.Identity.URI, document.Version); err != nil {
					return nil, err
				}
			}
		}
	}
	candidate.pinned = maps.Clone(e.pinned)
	candidate.snapshot = e.snapshot
	return candidate, nil
}
