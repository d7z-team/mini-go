package lsp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"go.lsp.dev/jsonrpc2"
	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/language"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// Workspace describes one loaded source workspace. Loading remains a host
// concern so the language server can also be embedded with a virtual source set.
type Workspace struct {
	Local      bool
	Limits     Limits
	scripts    []string
	loose      bool
	Files      fs.FS
	scheme     string
	Locations  *workspace.SourceLocations
	RootPath   string
	ModulePath string
	Sources    workspace.SourceSet
	Documents  workspace.SourceSet
}

type WorkspaceOptions struct {
	Resync             bool     `json:"resync"`
	Standalone         bool     `json:"standalone"`
	ExcludeDirectories []string `json:"excludeDirectories"`
	ProjectDirectories []string `json:"projectDirectories"`
	ScriptDirectories  []string `json:"scriptDirectories"`
	ContentScheme      string   `json:"contentScheme"`
	Root               string
	Module             string                      `json:"module"`
	Sources            []workspace.DirectorySource `json:"sources"`
	Tags               []string                    `json:"tags"`
}
type WorkspaceLoader func(context.Context, WorkspaceOptions) (Workspace, error)

type pendingText struct {
	version   int
	requested bool
}

type ProtocolServer struct {
	protocol.UnimplementedServer

	mu                 sync.RWMutex
	updates            sync.Mutex
	desynced           map[DocumentURI]pendingText
	notify             func(context.Context, string, any) error
	loader             WorkspaceLoader
	loadOptions        WorkspaceOptions
	engine             *Engine
	input              *Engine
	contracts          contractWorkspace
	workspace          Workspace
	watched            map[string]workspace.EmbedPatterns
	refreshContent     bool
	target             target.Target
	documentChanges    bool
	initialized        bool
	initializing       bool
	initializeTried    bool
	shutdown           bool
	exitErr            error
	published          map[DocumentURI]string
	workspacePublished string
	exit               chan struct{}
	exitOnce           sync.Once
	initializeDone     chan struct{}
}

func NewProtocolServer(loader WorkspaceLoader) *ProtocolServer {
	return &ProtocolServer{
		loader:         loader,
		desynced:       make(map[DocumentURI]pendingText),
		published:      make(map[DocumentURI]string),
		exit:           make(chan struct{}),
		initializeDone: make(chan struct{}),
	}
}

// ServeProtocol serves one LSP connection using the standard Content-Length
// JSON-RPC transport and the generated LSP protocol model.
// It closes input if it implements io.Closer. For prompt cancellation,
// closing input must interrupt any pending read.
func ServeProtocol(ctx context.Context, input io.Reader, output io.Writer, loader WorkspaceLoader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	server := NewProtocolServer(loader)
	stream := jsonrpc2.NewHeaderStream(splitReadWriteCloser{Reader: input, Writer: output, exit: server.exit})
	conn := jsonrpc2.NewConn(stream, jsonrpc2.WithCodec(protocolCodec{}))
	server.notify = conn.Notify
	ctx = protocol.WithClient(ctx, protocol.ClientDispatcher(conn))
	conn.Go(ctx, orderedHandler(server))
	select {
	case <-server.exit:
		closeErr := conn.Close()
		server.mu.RLock()
		exitErr := server.exitErr
		server.mu.RUnlock()
		return errors.Join(exitErr, closeErr)
	case <-conn.Done():
		server.mu.RLock()
		defer server.mu.RUnlock()
		return errors.Join(server.exitErr, conn.Err())
	case <-ctx.Done():
		_ = conn.Close()
		return ctx.Err()
	}
}

type protocolCodec struct{}

func (protocolCodec) Marshal(v any) ([]byte, error)      { return protocol.Marshal(v) }
func (protocolCodec) Unmarshal(data []byte, v any) error { return protocol.Unmarshal(data, v) }

type analysisContextKey struct{}

// Register work before releasing the JSON-RPC reader. Cancellation bypasses
// the queue. Adjacent edits can supersede analysis, never the text changes.
func orderedHandler(server *ProtocolServer) jsonrpc2.Handler {
	dispatch := protocol.ServerHandler(server, jsonrpc2.MethodNotFoundHandler)
	tail := make(chan struct{})
	close(tail)
	var supersede context.CancelFunc
	return protocol.CancelHandler(func(ctx context.Context, req *jsonrpc2.Request) (any, error) {
		prev, done := tail, make(chan struct{})
		tail = done
		defer close(done)
		var header struct{ TextDocument struct{ URI string } }
		if req.Method() == protocol.MethodTextDocumentDidChange && json.Unmarshal(req.Params(), &header) == nil && strings.HasSuffix(header.TextDocument.URI, ".mgo") {
			if supersede != nil {
				supersede()
			}
			analysis, cancel := context.WithCancel(ctx)
			defer cancel()
			supersede = cancel
			ctx = context.WithValue(ctx, analysisContextKey{}, analysis)
		} else {
			supersede = nil
		}
		if req.Method() != protocol.MethodExit {
			jsonrpc2.Async(ctx)
		}
		<-prev
		result, err := dispatch(ctx, req)
		if !req.IsCall() && err != nil {
			if client, ok := protocol.ClientFromContext(ctx); ok && ctx.Err() == nil {
				_ = client.LogMessage(ctx, &protocol.LogMessageParams{Type: protocol.MessageTypeWarning, Message: err.Error()})
			}
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, protocol.ErrRequestCancelled
		}
		return result, err
	})
}

type splitReadWriteCloser struct {
	exit <-chan struct{}
	io.Reader
	io.Writer
}

// The exit notification runs inline. Never enter another blocking read on
// inherited stdin, which may remain open until the client sees process exit.
func (stream splitReadWriteCloser) Read(buf []byte) (int, error) {
	select {
	case <-stream.exit:
		return 0, io.EOF
	default:
		return stream.Reader.Read(buf)
	}
}

func (stream splitReadWriteCloser) Close() error {
	if closer, ok := stream.Reader.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (s *ProtocolServer) Initialize(ctx context.Context, params *protocol.InitializeParams) (*protocol.InitializeResult, error) {
	if params == nil {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing initialize params")
	}
	s.mu.Lock()
	if s.initializeTried || s.shutdown {
		s.mu.Unlock()
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidRequest, "server is already initialized")
	}
	s.initializeTried, s.initializing = true, true
	defer close(s.initializeDone)
	defer func() {
		s.mu.Lock()
		s.initializing = false
		s.mu.Unlock()
	}()
	s.mu.Unlock()
	if s.loader == nil {
		return nil, jsonrpc2.NewError(jsonrpc2.InternalError, "nil workspace loader")
	}
	folders, _ := params.WorkspaceFolders.Get()
	rootURI := params.RootURI //nolint:staticcheck // Single-folder clients may send only rootUri.
	if len(folders) == 0 && rootURI != nil {
		folders = []protocol.WorkspaceFolder{{URI: *rootURI}}
	}
	if len(folders) != 1 {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "initialize requires exactly one workspace folder")
	}
	root := folders[0].URI.FsPath()
	if !folders[0].URI.IsFile() || !filepath.IsAbs(root) {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "workspace folder must be an absolute file URI")
	}
	var options WorkspaceOptions
	if len(params.InitializationOptions) != 0 {
		if err := json.Unmarshal(params.InitializationOptions, &options); err != nil {
			return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, err.Error())
		}
	}
	options.Root = root
	if options.ContentScheme == "" {
		options.ContentScheme = "mini-go"
	}
	if !strings.HasPrefix(options.ContentScheme, "mini-go") || strings.Trim(options.ContentScheme, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "invalid content scheme")
	}
	loaded, err := s.loadWorkspace(ctx, options)
	if err != nil {
		if ctx.Err() != nil {
			return nil, protocol.ErrRequestCancelled
		}
		return nil, jsonrpc2.NewError(jsonrpc2.InternalError, err.Error())
	}
	buildTarget, err := target.Normalize(target.Target{Tags: options.Tags})
	if err != nil {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, err.Error())
	}
	config := loaded.config(buildTarget)
	engine, err := NewEngineContext(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil, protocol.ErrRequestCancelled
		}
		return nil, jsonrpc2.NewError(jsonrpc2.InternalError, err.Error())
	}
	s.mu.Lock()
	s.workspace, s.target, s.engine = loaded, buildTarget, engine
	s.loadOptions = options
	s.refreshContent = params.Capabilities.Workspace != nil && params.Capabilities.Workspace.TextDocumentContent != nil
	s.contracts = contractWorkspace{root: root, fs: loaded.Files, store: NewDocumentStore(config.Limits), reports: make(map[DocumentURI]contractReport)}
	if w := params.Capabilities.Workspace; w != nil && w.WorkspaceEdit != nil && w.WorkspaceEdit.DocumentChanges != nil {
		s.documentChanges = *w.WorkspaceEdit.DocumentChanges
	}
	s.initialized = true
	s.mu.Unlock()
	return &protocol.InitializeResult{
		Capabilities: serverCapabilities(params.Capabilities, options.ContentScheme),
		ServerInfo:   protocol.ServerInfo{Name: "mini-go-lsp"},
	}, nil
}

func (s *ProtocolServer) loadWorkspace(ctx context.Context, options WorkspaceOptions) (Workspace, error) {
	loaded, err := s.loader(ctx, options)
	if err != nil {
		return Workspace{}, err
	}
	loaded.scheme, loaded.scripts, loaded.loose = options.ContentScheme, options.ScriptDirectories, options.Standalone
	if loaded.Locations == nil && loaded.Documents != nil {
		loaded.Locations = &workspace.SourceLocations{}
		if err := loaded.Locations.Add(loaded.RootPath, loaded.Documents); err != nil {
			return Workspace{}, err
		}
	}
	return loaded, nil
}

func (loaded Workspace) documentURI(module, path string) DocumentURI {
	if file, ok := loaded.Locations.File(module, path); ok && (!loaded.Local || loaded.owns(file)) {
		return DocumentURI(uri.File(file).String())
	}
	scheme := loaded.scheme
	if scheme == "" {
		scheme = "mini-go"
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(module))
	u, _ := uri.From(uri.Components{Scheme: scheme, Authority: "source", Path: "/" + encoded + "/" + path})
	return DocumentURI(u)
}

func (loaded Workspace) owns(file string) bool {
	rel, err := filepath.Rel(loaded.RootPath, file)
	return !loaded.loose && err == nil && filepath.IsLocal(rel)
}

func (loaded Workspace) script(name string) bool {
	if strings.HasSuffix(name, "_test.mgo") {
		return false
	}
	if loaded.loose {
		return true
	}
	for _, prefix := range loaded.scripts {
		if prefix == "." || strings.HasPrefix(name, strings.TrimSuffix(prefix, "/")+"/") {
			return true
		}
	}
	return false
}

func (loaded Workspace) config(buildTarget target.Target) Config {
	cfg := Config{Root: loaded.ModulePath, Target: buildTarget, Sources: loaded.Sources, Documents: loaded.Documents, URI: loaded.documentURI, Files: loaded.Files, Limits: loaded.Limits, OnDemand: loaded.Local}
	if loaded.Local {
		cfg.CompileLimits = compiler.LocalLimits()
		cfg.Limits = Limits{MaxFiles: cfg.CompileLimits.MaxFiles, MaxFileBytes: cfg.CompileLimits.MaxSourceBytes, MaxDiagnostics: cfg.CompileLimits.MaxDiagnostics}
		cfg.Script = loaded.script
	}
	return cfg
}

func serverCapabilities(client protocol.ClientCapabilities, scheme string) protocol.ServerCapabilities {
	openClose, includeSaveText, incremental := true, false, protocol.TextDocumentSyncKindIncremental
	capabilities := protocol.ServerCapabilities{
		PositionEncoding:  protocol.PositionEncodingKindUTF16,
		Workspace:         &protocol.WorkspaceOptions{TextDocumentContent: &protocol.TextDocumentContentOptions{Schemes: []string{scheme}}},
		InlayHintProvider: protocol.Boolean(true),
		TextDocumentSync: &protocol.TextDocumentSyncOptions{
			OpenClose: &openClose,
			Change:    &incremental,
			Save:      &protocol.SaveOptions{IncludeText: &includeSaveText},
		},
		HoverProvider:                   protocol.Boolean(true),
		DefinitionProvider:              protocol.Boolean(true),
		ReferencesProvider:              protocol.Boolean(true),
		TypeDefinitionProvider:          protocol.Boolean(true),
		ImplementationProvider:          protocol.Boolean(true),
		DocumentHighlightProvider:       protocol.Boolean(true),
		CompletionProvider:              &protocol.CompletionOptions{ResolveProvider: &openClose, TriggerCharacters: []string{".", "\"", "/"}},
		SignatureHelpProvider:           &protocol.SignatureHelpOptions{TriggerCharacters: []string{"(", ","}},
		DocumentSymbolProvider:          protocol.Boolean(true),
		WorkspaceSymbolProvider:         protocol.Boolean(true),
		DocumentFormattingProvider:      protocol.Boolean(true),
		DocumentRangeFormattingProvider: protocol.Boolean(true),
		DocumentOnTypeFormattingProvider: protocol.DocumentOnTypeFormattingOptions{
			FirstTriggerCharacter: "}",
			MoreTriggerCharacter:  []string{"\n"},
		},
		RenameProvider:         &protocol.RenameOptions{PrepareProvider: &openClose},
		FoldingRangeProvider:   protocol.Boolean(true),
		SelectionRangeProvider: protocol.Boolean(true),
		SemanticTokensProvider: &protocol.SemanticTokensOptions{
			Legend: protocol.SemanticTokensLegend{TokenTypes: SemanticTokenTypes, TokenModifiers: SemanticTokenModifiers},
			Full:   protocol.Boolean(true),
			Range:  protocol.Boolean(true),
		},
		DiagnosticProvider: &protocol.DiagnosticOptions{InterFileDependencies: true, WorkspaceDiagnostics: false},
	}
	if client.TextDocument != nil && client.TextDocument.CodeAction != nil && len(client.TextDocument.CodeAction.CodeActionLiteralSupport.CodeActionKind.ValueSet) != 0 {
		capabilities.CodeActionProvider = &protocol.CodeActionOptions{
			ResolveProvider: &openClose,
			CodeActionKinds: []protocol.CodeActionKind{
				protocol.CodeActionKindQuickFix,
				protocol.CodeActionKindSource,
			},
		}
	} else {
		capabilities.CodeActionProvider = protocol.Boolean(true)
	}
	return capabilities
}

func (s *ProtocolServer) Initialized(context.Context, *protocol.InitializedParams) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.initialized {
		return jsonrpc2.NewError(jsonrpc2.Code(protocol.ErrorCodesServerNotInitialized), "server is not initialized")
	}
	if s.shutdown {
		return jsonrpc2.NewError(jsonrpc2.InvalidRequest, "server is shut down")
	}
	return nil
}

func (s *ProtocolServer) Shutdown(ctx context.Context) error {
	s.mu.RLock()
	initializing := s.initializing
	initialized := s.initialized
	s.mu.RUnlock()
	if !initializing && !initialized {
		return jsonrpc2.NewError(jsonrpc2.Code(protocol.ErrorCodesServerNotInitialized), "server is not initialized")
	}
	select {
	case <-s.initializeDone:
	case <-ctx.Done():
		return protocol.ErrRequestCancelled
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized {
		return jsonrpc2.NewError(jsonrpc2.Code(protocol.ErrorCodesServerNotInitialized), "server is not initialized")
	}
	if s.shutdown {
		return jsonrpc2.NewError(jsonrpc2.InvalidRequest, "server is already shut down")
	}
	s.shutdown = true
	return nil
}

func (s *ProtocolServer) Exit(context.Context) error {
	s.mu.Lock()
	if !s.shutdown {
		s.exitErr = errors.New("LSP exit received before shutdown")
	}
	s.mu.Unlock()
	s.exitOnce.Do(func() { close(s.exit) })
	return nil
}

// Published engines are immutable. A request can keep reading its revision
// while an update builds and publishes the next one.
func (s *ProtocolServer) publishedEngine() (*Engine, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.engineLocked()
}

func (s *ProtocolServer) engineLocked() (*Engine, error) {
	if !s.initialized || s.engine == nil {
		return nil, jsonrpc2.NewError(jsonrpc2.Code(protocol.ErrorCodesServerNotInitialized), "server is not initialized")
	}
	if s.shutdown {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidRequest, "server is shut down")
	}
	return s.engine, nil
}

func (s *ProtocolServer) DidOpen(ctx context.Context, params *protocol.DidOpenTextDocumentParams) error {
	if params == nil {
		return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing didOpen params")
	}
	doc := params.TextDocument
	return s.applyDocument(ctx, language.DocumentUpdate{
		Operation: "open", Identity: DocumentIdentity{URI: DocumentURI(doc.URI)}, Version: int(doc.Version), Text: doc.Text,
	})
}

func (s *ProtocolServer) DidChange(ctx context.Context, params *protocol.DidChangeTextDocumentParams) error {
	if params == nil {
		return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing didChange params")
	}
	changes := make([]ContentChange, 0, len(params.ContentChanges))
	for _, change := range params.ContentChanges {
		switch value := change.(type) {
		case *protocol.TextDocumentContentChangePartial:
			selected := engineRange(value.Range)
			changes = append(changes, ContentChange{Range: &selected, Text: value.Text})
		case *protocol.TextDocumentContentChangeWholeDocument:
			changes = append(changes, ContentChange{Text: value.Text})
		default:
			return jsonrpc2.NewError(jsonrpc2.InvalidParams, "unsupported document change")
		}
	}
	doc := params.TextDocument
	return s.applyDocument(ctx, language.DocumentUpdate{
		Operation: "change", Identity: DocumentIdentity{URI: DocumentURI(doc.URI)}, Version: int(doc.Version), Changes: changes,
	})
}

func (s *ProtocolServer) DidSave(ctx context.Context, params *protocol.DidSaveTextDocumentParams) error {
	if params == nil {
		return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing didSave params")
	}
	if strings.HasSuffix(params.TextDocument.URI.String(), ".mrpc") {
		return s.applyDocument(ctx, language.DocumentUpdate{Operation: "reload", Identity: DocumentIdentity{URI: DocumentURI(params.TextDocument.URI)}})
	}
	s.mu.RLock()
	unchanged := s.sourceIsCurrent(params.TextDocument.URI)
	s.mu.RUnlock()
	if unchanged {
		return nil
	}
	return s.reload(ctx)
}

// Save and watcher notifications can arrive in either order. Compare the
// workspace baseline to disk, since an open buffer can differ from both.
func (s *ProtocolServer) sourceIsCurrent(u uri.URI) bool {
	if !s.initialized || s.shutdown || s.workspace.Files == nil {
		return false
	}
	doc, ok := s.engine.Snapshot().LookupDocument(DocumentURI(u))
	if !ok || !doc.Open {
		return false
	}
	if doc.Identity.Script {
		return true
	}
	name := doc.Identity.Path
	files, err := workspace.SourceFiles(s.workspace.Sources, doc.Identity.ModulePath, func(path string) bool { return path == name })
	if err != nil || len(files) != 1 {
		return false
	}
	data, err := workspace.ReadSourceFile(s.workspace.Files, name, len(files[0].Text))
	return err == nil && string(data) == files[0].Text
}

func (s *ProtocolServer) DidClose(ctx context.Context, params *protocol.DidCloseTextDocumentParams) error {
	if params == nil {
		return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing didClose params")
	}
	return s.applyDocument(ctx, language.DocumentUpdate{Operation: "close", Identity: DocumentIdentity{URI: DocumentURI(params.TextDocument.URI)}})
}

func (s *ProtocolServer) DidChangeWatchedFiles(ctx context.Context, params *protocol.DidChangeWatchedFilesParams) error {
	if params == nil {
		return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing didChangeWatchedFiles params")
	}
	var code, contracts bool
	s.mu.RLock()
	if _, err := s.engineLocked(); err != nil {
		s.mu.RUnlock()
		return err
	}
	for _, change := range params.Changes {
		if change.Type == protocol.FileChangeTypeChanged {
			if s.sourceIsCurrent(change.URI) {
				continue
			}
			if _, ok := s.contracts.store.Document(DocumentURI(change.URI)); ok {
				continue
			}
		}
		switch filepath.Ext(change.URI.FsPath()) {
		case ".mgo":
			code = true
		case ".mrpc":
			contracts = true
		default:
			if !code {
				filename := change.URI.FsPath()
				for dir, patterns := range s.watched {
					if name, err := filepath.Rel(dir, filename); err == nil && filepath.IsLocal(name) && patterns.Matches(filepath.ToSlash(name)) {
						code = true
						break
					}
				}
			}
		}
	}
	s.mu.RUnlock()
	if contracts {
		if err := s.applyDocument(ctx, language.DocumentUpdate{Operation: "reload"}); err != nil {
			return err
		}
	}
	if code {
		return s.reload(ctx)
	}
	return nil
}

func (s *ProtocolServer) applyDocument(ctx context.Context, update language.DocumentUpdate) error {
	s.updates.Lock()
	defer s.updates.Unlock()
	id := update.Identity.URI
	if update.Operation == "reload" {
		return s.changeContract(ctx, update)
	}
	pending, waiting := s.desynced[id]
	if waiting && update.Operation == "open" && update.Version < pending.version {
		return language.ErrVersionRollback
	}
	if waiting && update.Operation == "change" {
		full := len(update.Changes) == 1 && update.Changes[0].Range == nil
		if !full || update.Version < pending.version {
			pending.version = max(update.Version, pending.version)
			// At most one full-text request per buffer. Retry only after an older
			// response arrives or after an oversized replacement has been edited.
			request := full || !pending.requested
			pending.requested = true
			s.desynced[id] = pending
			if request {
				return s.requestText(ctx, id, false)
			}
			return nil
		}
		update.Operation = "open"
		update.Text = update.Changes[0].Text
	}
	err := s.updateDocument(ctx, update)
	if waiting && update.Operation == "close" && errors.Is(err, language.ErrDocumentNotFound) {
		err = nil
	}
	if err == nil {
		delete(s.desynced, id)
		return nil
	}
	if !errors.Is(err, language.ErrFileTooLarge) && !errors.Is(err, language.ErrFileLimit) && !errors.Is(err, language.ErrInvalidPosition) {
		return err
	}
	s.desynced[id] = pendingText{version: update.Version, requested: !waiting}
	// A rejected edit has no useful base for subsequent incremental changes.
	// Drop its stale symbols, even when the previous analysis was superseded.
	suspended := s.updateDocument(ctx, language.DocumentUpdate{Identity: update.Identity, Operation: "suspend", Version: update.Version})
	if !waiting {
		return errors.Join(err, suspended, s.requestText(ctx, id, true))
	}
	return errors.Join(err, suspended)
}

func (s *ProtocolServer) requestText(ctx context.Context, id DocumentURI, first bool) error {
	if s.loadOptions.Resync && s.notify != nil {
		return s.notify(ctx, "mini-go/resync", protocol.TextDocumentIdentifier{URI: uri.URI(id)})
	}
	if client, ok := protocol.ClientFromContext(ctx); ok && first {
		return client.ShowMessage(ctx, &protocol.ShowMessageParams{Type: protocol.MessageTypeWarning, Message: "Mini-Go could not apply the edit. Reopen " + string(id) + " to resynchronize."})
	}
	return nil
}

func (s *ProtocolServer) updateDocument(ctx context.Context, update language.DocumentUpdate) error {
	if strings.HasSuffix(string(update.Identity.URI), ".mrpc") {
		return s.changeContract(ctx, update)
	}
	s.mu.RLock()
	engine, err := s.engineLocked()
	if err == nil {
		if uri.URI(update.Identity.URI).Scheme() == s.workspace.scheme {
			switch update.Operation {
			case "open":
				var source Document
				source, err = s.workspace.dependency(update.Identity.URI)
				update.Identity = source.Identity
				update.Operation = "attach"
			case "close":
				update.Operation = "detach"
			default:
				err = errors.New("dependency source is read-only")
			}
		} else if update.Operation == "open" {
			update.Identity, err = s.identity(update.Identity.URI)
		}
	}
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	candidate := s.input
	if candidate == nil {
		candidate = engine.Fork()
	}
	updateErr := candidate.ApplyDocuments([]language.DocumentUpdate{update})
	if updateErr != nil && s.input == nil {
		return updateErr
	}
	// A rejected edit must still let earlier superseded edits reach readers.
	s.input = candidate
	analysis, ok := ctx.Value(analysisContextKey{}).(context.Context)
	if !ok || update.Operation == "suspend" {
		analysis = ctx
	}
	if err := candidate.Analyze(analysis); err != nil {
		if analysis.Err() != nil && ctx.Err() == nil {
			return updateErr
		}
		return err
	}
	if err := s.publishEngine(ctx, candidate, nil); err != nil {
		return errors.Join(updateErr, err)
	}
	if update.Operation == "attach" && s.refreshContent {
		d, ok := candidate.Snapshot().LookupDocument(update.Identity.URI)
		if client, connected := protocol.ClientFromContext(ctx); connected && ok && d.Text != update.Text {
			return client.TextDocumentContentRefresh(ctx, &protocol.TextDocumentContentRefreshParams{URI: uri.URI(update.Identity.URI)})
		}
	}
	return updateErr
}

func (s *ProtocolServer) reload(ctx context.Context) error {
	s.updates.Lock()
	defer s.updates.Unlock()
	s.mu.RLock()
	engine, err := s.engineLocked()
	options, buildTarget := s.loadOptions, s.target
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	loaded, err := s.loadWorkspace(ctx, options)
	if err != nil {
		return err
	}
	if s.input != nil {
		engine = s.input
	}
	candidate, err := engine.ReplaceWorkspace(ctx, loaded.config(buildTarget))
	if err != nil {
		return err
	}
	if err := candidate.Analyze(ctx); err != nil {
		return err
	}
	return s.publishEngine(ctx, candidate, &loaded)
}

func (s *ProtocolServer) publishEngine(ctx context.Context, candidate *Engine, loaded *Workspace) error {
	s.mu.Lock()
	if s.shutdown {
		s.mu.Unlock()
		return errors.New("server shut down")
	}
	if loaded != nil {
		s.workspace = *loaded
		s.contracts.fs = loaded.Files
	}
	previous := s.engine.Snapshot()
	s.engine, s.input = candidate, nil
	snapshot := candidate.Snapshot()
	s.watched = make(map[string]workspace.EmbedPatterns)
	var changed []DocumentURI
	for u, doc := range snapshot.Documents() {
		if loaded != nil && s.refreshContent && doc.Open && !snapshot.IsEditable(u) {
			if old, ok := previous.LookupDocument(u); !ok || old.Text != doc.Text {
				changed = append(changed, u)
			}
		}
		id := doc.Identity
		if !strings.Contains(doc.Text, "//go:embed") {
			continue
		}
		file, registered := s.workspace.Locations.File(id.ModulePath, id.Path)
		if !registered {
			if !snapshot.IsEditable(id.URI) {
				continue
			}
			file = filepath.Join(s.workspace.RootPath, filepath.FromSlash(id.Path))
		}
		if !id.Script {
			if ok, _ := target.MatchSource(doc.Text, s.target); !ok {
				continue
			}
		}
		dir := filepath.Dir(file)
		s.watched[dir] = append(s.watched[dir], workspace.FileEmbedPatterns(source.File{Path: id.Path, Text: doc.Text})...)
	}
	s.mu.Unlock()
	if err := s.publishChanged(ctx); err != nil {
		return err
	}
	if client, ok := protocol.ClientFromContext(ctx); ok {
		for _, u := range changed {
			if err := client.TextDocumentContentRefresh(ctx, &protocol.TextDocumentContentRefreshParams{URI: uri.URI(u)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Only registered package contents can back a virtual URI. The URI is
// independent of host paths and can be resolved again after a restart.
func (loaded Workspace) dependency(id DocumentURI) (Document, error) {
	unknown := errors.New("unknown dependency document")
	u := uri.URI(id)
	encoded, name, ok := strings.Cut(strings.TrimPrefix(u.Path(), "/"), "/")
	if !ok || u.Scheme() != loaded.scheme || u.Authority() != "source" || !fs.ValidPath(name) || strings.HasSuffix(name, "_test.mgo") {
		return Document{}, unknown
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Document{}, unknown
	}
	module := string(data)
	if loaded.documentURI(module, name) != id {
		return Document{}, unknown
	}
	files, err := workspace.SourceFiles(loaded.Sources, module, func(path string) bool { return path == name })
	if err != nil {
		return Document{}, err
	}
	if len(files) != 1 {
		return Document{}, unknown
	}
	return Document{Identity: DocumentIdentity{URI: id, ModulePath: module, Path: name}, Text: files[0].Text}, nil
}

func (s *ProtocolServer) identity(documentURI DocumentURI) (DocumentIdentity, error) {
	parsed, err := uri.ParseStrict(string(documentURI))
	if err != nil || !parsed.IsFile() {
		return DocumentIdentity{}, errors.New("document URI must be an absolute file URI")
	}
	name := parsed.FsPath()
	relative, err := filepath.Rel(s.workspace.RootPath, name)
	if err != nil || !filepath.IsLocal(relative) {
		return DocumentIdentity{}, errors.New("document is outside workspace")
	}
	location, registered := s.workspace.Locations.Identity(name)
	if registered {
		file, _ := s.workspace.Locations.File(location.ModulePath, location.Path)
		if !s.workspace.owns(file) {
			return DocumentIdentity{}, errors.New("source is read-only")
		}
	}
	if path := filepath.ToSlash(relative); s.workspace.script(path) {
		return DocumentIdentity{URI: documentURI, Script: true, ModulePath: workspace.CommandLinePackage + "/" + url.PathEscape(path), Path: path}, nil
	}
	if registered {
		return DocumentIdentity{URI: documentURI, ModulePath: location.ModulePath, Path: location.Path}, nil
	}
	if document, ok := s.engine.Snapshot().LookupDocument(documentURI); ok {
		return document.Identity, nil
	}
	dir := filepath.ToSlash(filepath.Dir(relative))
	modulePath := s.workspace.ModulePath
	if dir != "." {
		modulePath += "/" + dir
	}
	return DocumentIdentity{URI: documentURI, ModulePath: modulePath, Path: filepath.ToSlash(relative)}, nil
}

// Called under updates so revisions are sent in publication order.
func (s *ProtocolServer) publishChanged(ctx context.Context) error {
	client, ok := protocol.ClientFromContext(ctx)
	if !ok {
		return nil
	}
	s.mu.RLock()
	snapshot, root := s.engine.Snapshot(), s.workspace.RootPath
	s.mu.RUnlock()
	documents := snapshot.Documents()
	workspaceDiagnostics := snapshot.WorkspaceDiagnostics()
	for documentURI := range s.published {
		if snapshot.IsEditable(documentURI) {
			continue
		}
		if err := client.PublishDiagnostics(ctx, &protocol.PublishDiagnosticsParams{URI: uri.URI(documentURI), Diagnostics: []protocol.Diagnostic{}}); err != nil {
			return err
		}
		delete(s.published, documentURI)
	}
	for documentURI, document := range documents {
		if !snapshot.IsEditable(documentURI) {
			continue
		}
		resultID := snapshot.ResultID(documentURI)
		if s.published[documentURI] == resultID {
			continue
		}
		diagnostics := wireDiagnostics(snapshot.Diagnostics(documentURI))
		version := int32(document.Version)
		if err := client.PublishDiagnostics(ctx, &protocol.PublishDiagnosticsParams{URI: uri.URI(documentURI), Version: protocol.NewOptional(version), Diagnostics: diagnostics}); err != nil {
			return err
		}
		s.published[documentURI] = resultID
	}
	encoded, err := json.Marshal(workspaceDiagnostics)
	if err != nil {
		return err
	}
	identity := string(encoded)
	if identity != s.workspacePublished && (len(workspaceDiagnostics) != 0 || s.workspacePublished != "") {
		diagnostics := make([]Diagnostic, 0, len(workspaceDiagnostics))
		for _, diagnostic := range workspaceDiagnostics {
			message := diagnostic.Message
			if diagnostic.ModulePath != "" {
				message = diagnostic.ModulePath + ": " + message
			}
			diagnostics = append(diagnostics, Diagnostic{Severity: 1, Code: string(diagnostic.Code), Source: "mini-go", Message: message})
		}
		if workspaceURI := uri.File(root); workspaceURI != "" {
			if err := client.PublishDiagnostics(ctx, &protocol.PublishDiagnosticsParams{URI: workspaceURI, Diagnostics: wireDiagnostics(diagnostics)}); err != nil {
				return err
			}
		}
		if len(diagnostics) != 0 {
			if err := client.ShowMessage(ctx, &protocol.ShowMessageParams{Type: protocol.MessageTypeError, Message: "Mini-Go workspace: " + diagnostics[0].Message}); err != nil {
				return err
			}
		}
		s.workspacePublished = identity
	}
	return nil
}
