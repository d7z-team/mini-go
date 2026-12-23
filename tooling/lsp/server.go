package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"

	"go.lsp.dev/jsonrpc2"
	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/d7z-team/mini-go/compiler/language"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// Workspace describes one loaded source workspace. Loading remains a host
// concern so the language server can also be embedded with a virtual source set.
type Workspace struct {
	Files      fs.FS
	scheme     string
	Locations  *workspace.SourceLocations
	RootPath   string
	ModulePath string
	Sources    workspace.SourceSet
	Documents  workspace.SourceSet
}

type WorkspaceOptions struct {
	Standalone    bool   `json:"standalone"`
	ContentScheme string `json:"contentScheme"`
	Root          string
	Module        string                      `json:"module"`
	Sources       []workspace.DirectorySource `json:"sources"`
	Tags          []string                    `json:"tags"`
}
type WorkspaceLoader func(context.Context, WorkspaceOptions) (Workspace, error)

type ProtocolServer struct {
	protocol.UnimplementedServer

	mu                 sync.RWMutex
	updates            sync.Mutex
	loader             WorkspaceLoader
	loadOptions        WorkspaceOptions
	engine             *Engine
	input              *Engine
	contracts          contractWorkspace
	workspace          Workspace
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
		published:      make(map[DocumentURI]string),
		exit:           make(chan struct{}),
		initializeDone: make(chan struct{}),
	}
}

// ServeProtocol serves one LSP connection using the standard Content-Length
// JSON-RPC transport and the generated LSP protocol model.
func ServeProtocol(ctx context.Context, input io.Reader, output io.Writer, loader WorkspaceLoader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	server := NewProtocolServer(loader)
	stream := jsonrpc2.NewHeaderStream(splitReadWriteCloser{Reader: input, Writer: output, exit: server.exit})
	conn := jsonrpc2.NewConn(stream, jsonrpc2.WithCodec(protocolCodec{}))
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
	loaded, err := s.loader(ctx, options)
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
	loaded.scheme = options.ContentScheme
	engine, err := NewEngineContext(ctx, loaded.config(buildTarget))
	if err != nil {
		if ctx.Err() != nil {
			return nil, protocol.ErrRequestCancelled
		}
		return nil, jsonrpc2.NewError(jsonrpc2.InternalError, err.Error())
	}
	s.mu.Lock()
	s.workspace, s.target, s.engine = loaded, buildTarget, engine
	s.loadOptions = options
	s.contracts = contractWorkspace{root: root, fs: loaded.Files, store: NewDocumentStore(DefaultLimits()), reports: make(map[DocumentURI]contractReport)}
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

func (loaded Workspace) documentURI(module, path string) DocumentURI {
	if file, ok := loaded.Locations.File(module, path); ok {
		return DocumentURI(uri.File(file).String())
	}
	if loaded.Locations != nil {
		scheme := loaded.scheme
		if scheme == "" {
			scheme = "mini-go"
		}
		return DocumentURI(scheme + "://" + module + "/" + path)
	}
	return DocumentURI(uri.File(filepath.Join(loaded.RootPath, filepath.FromSlash(path))).String())
}

func (loaded Workspace) config(buildTarget target.Target) Config {
	return Config{Root: loaded.ModulePath, Target: buildTarget, Sources: loaded.Sources, Documents: loaded.Documents, URI: loaded.documentURI}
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
	if s.loadOptions.Standalone {
		return true
	}
	pkg, ok, err := s.workspace.Sources.Package(doc.Identity.ModulePath)
	if err != nil || !ok {
		return false
	}
	files := pkg.Files
	if strings.HasSuffix(doc.Identity.Path, "_test.mgo") {
		files = pkg.TestFiles
	}
	for _, file := range files {
		if file.Path == doc.Identity.Path {
			data, err := workspace.ReadSourceFile(s.workspace.Files, file.Path, len(file.Text))
			return err == nil && string(data) == file.Text
		}
	}
	return false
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
	if update.Operation == "reload" || strings.HasSuffix(string(update.Identity.URI), ".mrpc") {
		return s.changeContract(ctx, update)
	}
	s.mu.RLock()
	engine, err := s.engineLocked()
	if err == nil && update.Operation == "open" {
		update.Identity, err = s.identity(update.Identity.URI)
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
	if !ok {
		analysis = ctx
	}
	if err := candidate.Analyze(analysis); err != nil {
		if analysis.Err() != nil && ctx.Err() == nil {
			return updateErr
		}
		return err
	}
	return errors.Join(updateErr, s.publishEngine(ctx, candidate, nil))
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
	loaded, err := s.loader(ctx, options)
	if err != nil {
		return err
	}
	loaded.scheme = options.ContentScheme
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
	s.engine, s.input = candidate, nil
	s.mu.Unlock()
	return s.publishChanged(ctx)
}

func (s *ProtocolServer) identity(documentURI DocumentURI) (DocumentIdentity, error) {
	parsed, err := uri.ParseStrict(string(documentURI))
	if err != nil || !parsed.IsFile() {
		return DocumentIdentity{}, errors.New("document URI must be an absolute file URI")
	}
	name := parsed.FsPath()
	if s.workspace.Locations != nil {
		if location, ok := s.workspace.Locations.Identity(name); ok {
			if _, editable, err := s.workspace.Documents.Package(location.ModulePath); err != nil {
				return DocumentIdentity{}, err
			} else if !editable {
				return DocumentIdentity{}, errors.New("source is read-only")
			}
			return DocumentIdentity{URI: documentURI, ModulePath: location.ModulePath, Path: location.Path}, nil
		}
	}
	relative, err := filepath.Rel(s.workspace.RootPath, name)
	if err != nil || !filepath.IsLocal(relative) {
		return DocumentIdentity{}, errors.New("document is outside workspace")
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
		if _, exists := documents[documentURI]; exists && snapshot.IsEditable(documentURI) {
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
