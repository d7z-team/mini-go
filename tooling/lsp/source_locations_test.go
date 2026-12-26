package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/workspace"
	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func TestVirtualSourcesUseModuleIdentity(t *testing.T) {
	w := Workspace{RootPath: t.TempDir(), ModulePath: "app"}
	a, b := w.documentURI("depA", "common.mgo"), w.documentURI("depB", "common.mgo")
	if a == b || uri.URI(a).IsFile() || uri.URI(b).IsFile() {
		t.Fatalf("virtual source URIs %q, %q", a, b)
	}
}

func TestRegisteredLibraryLocationsRemainReadOnly(t *testing.T) {
	app, library := t.TempDir(), t.TempDir()
	for _, item := range []struct{ root, source string }{{app, "package app\nimport \"rules\"\nfunc Value() int { return rules.Value() }\n"}, {library, "package rules\nfunc Value() int { return 42 }\n"}} {
		if err := os.WriteFile(filepath.Join(item.root, "value.mgo"), []byte(item.source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := workspace.LoadSources(t.Context(), app, "app", []workspace.DirectorySource{{Module: "rules", Directory: library}})
	if err != nil {
		t.Fatal(err)
	}
	config := Workspace{RootPath: loaded.Root, ModulePath: loaded.ModulePath, Sources: loaded.Sources, Documents: loaded.Documents, Locations: loaded.Locations}
	filename := filepath.Join(library, "value.mgo")
	canonicalFile, err := filepath.EvalSymlinks(filename)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.documentURI("rules", "value.mgo"); got != DocumentURI(uri.File(canonicalFile)) {
		t.Fatalf("URI: %q", got)
	}
	server := NewProtocolServer(nil)
	server.workspace = config
	if _, err := server.identity(DocumentURI(uri.File(filename))); err == nil {
		t.Fatal("library edit accepted")
	}
	identity, err := server.identity(DocumentURI(uri.File(filepath.Join(app, "value.mgo"))))
	if err != nil || identity.ModulePath != "app" {
		t.Fatalf("app identity: %+v %v", identity, err)
	}
	alias := filepath.Join(app, "linked")
	if err := os.Symlink(library, alias); err == nil {
		if _, err := server.identity(DocumentURI(uri.File(filepath.Join(alias, "value.mgo")))); err == nil {
			t.Fatal("linked library file should retain its read-only identity")
		}
	}
}

func TestVirtualSourceSurvivesEntryCloseAndRestart(t *testing.T) {
	ctx := t.Context()
	app, dep := t.TempDir(), t.TempDir()
	const main = "package main\nimport \"dep\"\nfunc main(){println(dep.Value())}\n"
	const api = "package dep\nfunc Value() int{return helper()}\n"
	for name, text := range map[string]string{
		filepath.Join(app, "main.mgo"): main, filepath.Join(dep, "a + b.mgo"): api,
		filepath.Join(dep, "helper.mgo"): "package dep\nfunc helper()int{return 42}\n",
	} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start := func() *ProtocolServer {
		server := NewProtocolServer(func(ctx context.Context, _ WorkspaceOptions) (Workspace, error) {
			d, err := workspace.IndexSources(ctx, app, "app", []workspace.DirectorySource{{Module: "dep", Directory: dep}}, workspace.IndexOptions{})
			return Workspace{Local: true, RootPath: d.Root, ModulePath: d.ModulePath, Sources: d.Sources, Documents: d.Documents, Locations: d.Locations}, err
		})
		var init protocol.InitializeParams
		init.WorkspaceFolders = protocol.NewNullable([]protocol.WorkspaceFolder{{URI: uri.File(app)}})
		init.InitializationOptions = []byte(`{"contentScheme":"mini-go-editor"}`)
		if _, err := server.Initialize(ctx, &init); err != nil {
			t.Fatal(err)
		}
		return server
	}
	open := func(server *ProtocolServer, u uri.URI, text string) {
		t.Helper()
		if err := server.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: u, Text: text, Version: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	server := start()
	entry := uri.File(filepath.Join(app, "main.mgo"))
	open(server, entry, main)
	loc := server.engine.Definition(DocumentURI(entry), Position{Line: 2, Character: 26})
	if len(loc) != 1 || !strings.HasPrefix(string(loc[0].URI), "mini-go-editor://source/") {
		t.Fatal(loc)
	}
	id := loc[0].URI
	open(server, uri.URI(id), api)
	if err := server.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: entry}}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 {
			server = start()
		}
		content, err := server.TextDocumentContent(ctx, &protocol.TextDocumentContentParams{URI: uri.URI(id)})
		if err != nil || content.Text != api {
			t.Fatal(content, err)
		}
		if i == 1 {
			open(server, uri.URI(id), api)
		}
		next := server.engine.Definition(id, Position{Line: 1, Character: 26})
		if len(next) != 1 || !strings.HasSuffix(string(next[0].URI), "/helper.mgo") {
			t.Fatal(next)
		}
		if server.engine.Snapshot().IsEditable(id) || len(server.engine.OpenDocuments()) != 0 {
			t.Fatal("virtual source became an overlay")
		}
		if edits, err := server.engine.Format(id); err == nil || len(edits) != 0 {
			t.Fatal(edits, err)
		}
		if _, err := server.engine.PrepareRename(id, Position{Line: 1, Character: 6}); err == nil {
			t.Fatal("rename allowed in dependency")
		}
	}
	if _, err := server.TextDocumentContent(ctx, &protocol.TextDocumentContentParams{URI: uri.URI(string(id) + "/../helper.mgo")}); err == nil {
		t.Fatal("unregistered path")
	}
}
