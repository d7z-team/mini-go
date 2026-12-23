package language

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler"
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
	for _, update := range updates {
		doc, ok := candidate.store.Document(update.Identity.URI)
		switch update.Operation {
		case "open":
			if ok && doc.Open {
				return errors.New("document is already open")
			}
		case "change", "close":
			if !ok || !doc.Open {
				return ErrDocumentNotFound
			}
		}
		if err := candidate.applyDocument(update); err != nil {
			return err
		}
	}
	e.store = candidate.store
	return nil
}

func (e *Engine) applyDocument(update DocumentUpdate) error {
	uri := update.Identity.URI
	switch update.Operation {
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
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	candidate := e.Fork()
	candidate.store = e.store.clone()
	if err := candidate.applyDocument(update); err != nil {
		return err
	}
	if err := candidate.Analyze(ctx); err != nil {
		return err
	}
	e.store, e.snapshot = candidate.store, candidate.snapshot
	return nil
}

func (e *Engine) checkEditable(identity DocumentIdentity) error {
	if !strings.HasSuffix(identity.Path, ".mgo") {
		return errors.New("source file must use .mgo")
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

func (e *Engine) Analyze(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot, err := e.buildSnapshot(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.snapshot = snapshot
	return nil
}

// Sources owns a complete overlay view, including test files and resources.
func (e *Engine) Sources() (workspace.SourceSet, error) {
	var changes []workspace.SourceChange
	for uri, document := range e.store.documents {
		if text, ok := e.base[uri]; ok && text == document.Text {
			continue
		}
		changes = append(changes, workspace.SourceChange{ModulePath: document.Identity.ModulePath, Path: document.Identity.Path, Text: document.Text})
	}
	if len(changes) == 0 {
		return e.baseSource, nil
	}
	return workspace.Overlay(e.baseSource, changes)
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
		}
	}
	candidate.snapshot = e.snapshot
	return candidate, nil
}
