package lsp

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/d7z-team/mini-go/compiler/workspace"
)

func newContractServer(ctx context.Context, t *testing.T, disk fstest.MapFS) (*ProtocolServer, func(string, string) DocumentURI) {
	t.Helper()
	set, err := workspace.NewMemorySourceSet(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := NewProtocolServer(func(context.Context, WorkspaceOptions) (Workspace, error) {
		return Workspace{RootPath: "/workspace", ModulePath: "app", Sources: set, Files: disk}, nil
	})
	var init protocol.InitializeParams
	init.WorkspaceFolders = protocol.NewNullable([]protocol.WorkspaceFolder{{URI: uri.File("/workspace")}})
	if _, err := server.Initialize(ctx, &init); err != nil {
		t.Fatal(err)
	}
	open := func(file, text string) DocumentURI {
		t.Helper()
		id := uri.File("/workspace/" + file)
		if err := server.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: id, Text: text, Version: 1, LanguageID: "mrpc"}}); err != nil {
			t.Fatal(err)
		}
		return DocumentURI(id)
	}
	return server, open
}

func TestContractOverlayUpdatesImporters(t *testing.T) {
	const dep = "syntax = \"mrpc/v1\";\nnamespace demo.types;\nmessage Item { id int64 = 1; }\n"
	const text = "syntax = \"mrpc/v1\";\nnamespace demo.main;\nimport\ttypes \"types.mrpc\";\nmessage Box { obj types.Item = 1; }\n"
	client := &recordingDiagnosticsClient{}
	ctx := protocol.WithClient(t.Context(), client)
	server, open := newContractServer(ctx, t, fstest.MapFS{"types.mrpc": {Data: []byte(dep)}})
	open("other.mrpc", strings.Replace(dep, "demo.types", "demo.other", 1))
	id := open("box.mrpc", text)
	if len(client.published) != 2 {
		t.Errorf("opening unrelated contracts published %v", client.published)
	}
	if d := server.contracts.reports[id].items; len(d) > 0 {
		t.Fatal(d)
	}
	doc, _ := server.contracts.store.Document(id)
	p, _ := doc.Index.Position(strings.Index(text, "Item"))
	loc, _ := server.contracts.lookup(doc, p, false)
	if len(loc) != 1 || !strings.HasSuffix(string(loc[0].URI), "/types.mrpc") || loc[0].Range.Start.Line != 2 {
		t.Fatalf("definition=%+v", loc)
	}
	p, _ = doc.Index.Position(strings.Index(text, "types.mrpc") + 1)
	_, imports := server.contracts.lookup(doc, p, true)
	if len(imports.Items) != 1 || imports.Items[0].Label != "types.mrpc" {
		t.Fatalf("imports=%+v", imports)
	}
	open("api/types.mrpc", dep)
	const partial = "import types \"api/t"
	draft := Document{Text: partial, Index: NewLineIndex(partial)}
	_, imports = server.contracts.lookup(draft, Position{Character: len(partial)}, true)
	if len(imports.Items) != 1 || imports.Items[0].Label != "api/types.mrpc" || imports.Items[0].InsertText != "types.mrpc" {
		t.Fatalf("unsaved import completion=%+v", imports)
	}
	edits, err := server.Formatting(ctx, &protocol.DocumentFormattingParams{TextDocument: protocol.TextDocumentIdentifier{URI: uri.URI(id)}})
	if err != nil || len(edits) != 1 || !strings.Contains(edits[0].NewText, "\n\tobj ") {
		t.Fatalf("edits=%v err=%v", edits, err)
	}
	open("types.mrpc", strings.Replace(dep, "Item", "Missing", 1))
	if len(server.contracts.reports[id].items) == 0 {
		t.Fatal("missing importer diagnostic")
	}
	if err := server.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: uri.File("/workspace/types.mrpc")}}); err != nil {
		t.Fatal(err)
	}
	if d := server.contracts.reports[id].items; len(d) > 0 {
		t.Fatal(d)
	}
}

func TestContractNamespaceAcrossFiles(t *testing.T) {
	const header = "syntax = \"mrpc/v1\";\nnamespace shop.v1;\n"
	const item = header + "message Item { id int64 = 1; }"
	const box = header + "message Box { value Item = 1; }"
	disk := fstest.MapFS{
		"api/item.mrpc":  {Data: []byte(item)},
		"api/other.mrpc": {Data: []byte(strings.Replace(item, "shop", "other", 1))},
		"copy/item.mrpc": {Data: []byte(item)},
	}
	ctx := t.Context()
	server, open := newContractServer(ctx, t, disk)
	id := open("api/box.mrpc", box)
	types := uri.File("/workspace/api/item.mrpc")
	c := &server.contracts
	if issues := c.reports[id].items; len(issues) != 0 {
		t.Fatal(issues)
	}
	doc, _ := c.store.Document(id)
	point, _ := doc.Index.Position(strings.Index(box, "Item") + 1)
	loc, _ := c.lookup(doc, point, false)
	if len(loc) != 1 || loc[0].URI != DocumentURI(types) || loc[0].Range.Start.Line != 2 {
		t.Fatalf("definition = %+v", loc)
	}
	_, list := c.lookup(doc, point, true)
	if len(list.Items) != 2 || list.Items[1].Label != "Item" {
		t.Fatalf("completions = %+v", list)
	}
	more := open("api/more.mrpc", header+"message More { value Missing = 1; }")
	if issues := c.reports[more].items; len(issues) != 1 || issues[0].Range.Start.Line != 2 || len(c.reports[id].items) != 0 {
		t.Fatalf("diagnostics for more=%+v, box=%+v", issues, c.reports[id].items)
	}
	open("api/item.mrpc", strings.Replace(item, "shop", "moved", 1))
	if len(c.reports[id].items) != 1 {
		t.Fatalf("after namespace change = %+v", c.reports[id].items)
	}
	if err := server.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: protocol.TextDocumentIdentifier{URI: types}}); err != nil {
		t.Fatal(err)
	}
	if issues := c.reports[id].items; len(issues) != 0 {
		t.Fatalf("after restoring disk = %+v", issues)
	}
}
