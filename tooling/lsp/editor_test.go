package lsp

import (
	"bufio"
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
)

// The writer never waits for diagnostics. Every hover must see all earlier
// insertions and none of the later ones, even if an analysis was superseded.
func TestProtocolEditBursts(t *testing.T) {
	const text = "package main\nvar x = 1\n"
	set, _ := workspace.NewTreeSourceSet("app", []workspace.TreeFile{{Path: "main.mgo", Text: text}})
	server, client := net.Pipe()
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- ServeProtocol(t.Context(), server, server, func(context.Context, WorkspaceOptions) (Workspace, error) {
			return Workspace{RootPath: "/workspace", ModulePath: "app", Sources: set}, nil
		})
	}()
	const file = "file:///workspace/main.mgo"
	const rounds = 36
	go func() {
		send := func(method string, id int, params any) {
			message := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
			if id != 0 {
				message["id"] = id
			}
			writeProtocolFrame(client, message)
		}
		send("initialize", 1, map[string]any{"rootUri": "file:///workspace", "capabilities": map[string]any{}})
		send("initialized", 0, map[string]any{})
		send("textDocument/didOpen", 0, map[string]any{"textDocument": map[string]any{"uri": file, "version": 1, "languageId": "mini-go", "text": text}})
		point := Position{Line: 1, Character: 4}
		for v := 2; v <= rounds; v++ {
			send("textDocument/didChange", 0, map[string]any{"textDocument": map[string]any{"uri": file, "version": v}, "contentChanges": []ContentChange{{Range: &Range{Start: point, End: point}, Text: "z"}}})
			if v%6 == 0 {
				send("textDocument/hover", v, map[string]any{"textDocument": map[string]string{"uri": file}, "position": point})
			}
		}
	}()
	reader := bufio.NewReader(client)
	versions := map[int]bool{}
	last := 0
	for len(versions) < rounds/6 {
		m := readProtocolResponse(t, reader)
		if m["error"] != nil {
			t.Fatalf("request failed %v", m)
		}
		if m["method"] == "textDocument/publishDiagnostics" {
			version := int(m["params"].(map[string]any)["version"].(float64))
			if version <= last {
				t.Fatalf("diagnostic version %d after %d", version, last)
			}
			last = version
		}
		if n, ok := m["id"].(float64); ok && n != 1 {
			v := int(n)
			hover, _ := m["result"].(map[string]any)
			contents, _ := hover["contents"].(map[string]any)
			value, _ := contents["value"].(string)
			if !strings.HasPrefix(value, "```go\n"+strings.Repeat("z", v-1)+"x ") || last < v {
				t.Fatalf("request %d after diagnostics %d: %v", v, last, m)
			}
			versions[v] = true
		}
	}
	writeProtocolFrame(client, map[string]any{"jsonrpc": "2.0", "method": "shutdown", "id": 100})
	reply := readProtocolResponse(t, reader)
	if result, exists := reply["result"]; reply["id"] != float64(100) || !exists || result != nil {
		t.Fatal(reply)
	}
	writeProtocolFrame(client, map[string]any{"jsonrpc": "2.0", "method": "exit"})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("exit blocked on an open input stream")
	}
}

func TestExternalWriteBehindOpenBuffer(t *testing.T) {
	ctx := t.Context()
	disk := fstest.MapFS{"main.mgo": {Data: []byte("package main\nvar old = 1\n")}}
	loads := 0
	server := NewProtocolServer(func(context.Context, WorkspaceOptions) (Workspace, error) {
		loads++
		set, err := workspace.DiscoverSourceTree(disk, ".", "app")
		return Workspace{RootPath: "/workspace", ModulePath: "app", Sources: set, Files: disk}, err
	})
	init := &protocol.InitializeParams{WorkspaceFoldersInitializeParams: protocol.WorkspaceFoldersInitializeParams{
		WorkspaceFolders: protocol.NewNullable([]protocol.WorkspaceFolder{{URI: uri.File("/workspace")}}),
	}}
	if _, err := server.Initialize(ctx, init); err != nil {
		t.Fatal(err)
	}
	file := uri.File("/workspace/main.mgo")
	const edited = "package main\nvar editor = 2\n"
	if err := server.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: file, Version: 1, Text: edited}}); err != nil {
		t.Fatal(err)
	}
	watch := &protocol.DidChangeWatchedFilesParams{Changes: []protocol.FileEvent{{URI: file, Type: protocol.FileChangeTypeChanged}}}
	id := protocol.TextDocumentIdentifier{URI: file}
	disk["main.mgo"].Data = []byte(edited)
	if err := server.DidSave(ctx, &protocol.DidSaveTextDocumentParams{TextDocument: id}); err != nil {
		t.Fatal(err)
	}
	if err := server.DidChangeWatchedFiles(ctx, watch); err != nil || loads != 2 {
		t.Fatalf("save and watcher: loads=%d err=%v", loads, err)
	}
	const external = "package main\nvar external = 3\n"
	disk["main.mgo"].Data = []byte(external)
	if err := server.DidChangeWatchedFiles(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if d, _ := server.engine.Snapshot().LookupDocument(DocumentURI(file)); d.Text != edited {
		t.Fatalf("external write replaced open buffer: %q", d.Text)
	}
	if err := server.DidClose(ctx, &protocol.DidCloseTextDocumentParams{TextDocument: id}); err != nil {
		t.Fatal(err)
	}
	if d, _ := server.engine.Snapshot().LookupDocument(DocumentURI(file)); d.Text != external {
		t.Fatalf("closed buffer text = %q", d.Text)
	}
}

func TestCodeActionKeepsOpenVersionAndDiagnostics(t *testing.T) {
	const text = "package main\nimport \"app/dep\"\nfunc main() {}\n"
	set, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{
		{Path: "main.mgo", Text: text},
		{Path: "dep/dep.mgo", Text: "package dep\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := NewProtocolServer(func(context.Context, WorkspaceOptions) (Workspace, error) {
		return Workspace{RootPath: "/workspace", ModulePath: "app", Sources: set}, nil
	})
	ctx := t.Context()
	var init protocol.InitializeParams
	init.WorkspaceFolders = protocol.NewNullable([]protocol.WorkspaceFolder{{URI: uri.File("/workspace")}})
	changes := true
	init.Capabilities.Workspace = &protocol.WorkspaceClientCapabilities{WorkspaceEdit: &protocol.WorkspaceEditClientCapabilities{DocumentChanges: &changes}}
	if _, err := server.Initialize(ctx, &init); err != nil {
		t.Fatal(err)
	}
	file := uri.File("/workspace/main.mgo")
	if err := server.DidOpen(ctx, &protocol.DidOpenTextDocumentParams{TextDocument: protocol.TextDocumentItem{URI: file, Text: text, Version: 0}}); err != nil {
		t.Fatal(err)
	}
	issues := wireDiagnostics(server.engine.Snapshot().Diagnostics(DocumentURI(file)))
	params := &protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: file},
		Range:        protocol.Range{End: protocol.Position{Line: 3}},
		Context:      protocol.CodeActionContext{Diagnostics: issues, Only: []protocol.CodeActionKind{protocol.CodeActionKindQuickFix}},
	}
	actions, err := server.CodeAction(ctx, params)
	if err != nil || len(actions) != 1 {
		t.Fatalf("fixes for %v = %v, %v", issues, actions, err)
	}
	action := actions[0].(*protocol.CodeAction)
	edit := action.Edit.DocumentChanges[0].(*protocol.TextDocumentEdit)
	if v := edit.TextDocument.Version; v == nil || *v != 0 {
		t.Errorf("edit version = %v, want 0", v)
	}
	resolved, err := server.CodeActionResolve(ctx, action)
	if err != nil || resolved.Edit == nil || len(resolved.Diagnostics) != 1 {
		t.Fatalf("resolve quick fix = %+v, %v", resolved, err)
	}
}

func BenchmarkEditWithFmt(b *testing.B) {
	const text = "package main\nimport \"fmt\"\nfunc main(){fmt.Println(1)}\n"
	app, _ := workspace.NewMemorySourceSet([]workspace.SourcePackage{{ModulePath: "app", Files: []source.File{{Path: "main.mgo", Text: text}}}})
	std, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		b.Fatal(err)
	}
	sources, err := workspace.MergeSourceSets(app, std)
	if err != nil {
		b.Fatal(err)
	}
	e, err := NewEngine(Config{Root: "app", Documents: app, Sources: sources})
	if err != nil {
		b.Fatal(err)
	}
	uri, d, _ := e.Snapshot().Document("app", "main.mgo")
	if err := e.Open(d.Identity, 1, text); err != nil {
		b.Fatal(err)
	}
	v := 1
	b.ReportAllocs()
	for b.Loop() {
		v++
		if err := e.Change(uri, v, []ContentChange{{Text: strings.Replace(text, "1", strconv.Itoa(v%2), 1)}}); err != nil {
			b.Fatal(err)
		}
	}
	checked, reused := e.Snapshot().ReuseStats()
	b.ReportMetric(float64(checked), "checked/op")
	b.ReportMetric(float64(reused), "reused/op")
}
