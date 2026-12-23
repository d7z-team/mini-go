package language

import (
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func TestEditorPackageRootsAndTestVariants(t *testing.T) {
	set, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{
		{Path: "cmd/main.mgo", Text: "package main\nfunc main(){println(missing)}\n"},
		{Path: "lib/lib.mgo", Text: "package lib\nconst Value = 1\n"},
		{Path: "lib/lib_test.mgo", Text: "package lib\nfunc TestValue(){println(Value, internalMissing)}\n"},
		{Path: "lib/public_test.mgo", Text: "package lib_test\nimport \"app/lib\"\nfunc TestPublic(){println(lib.Value, externalMissing)}\n"},
		{Path: "invalid/other.mgo", Text: "package other\nfunc bad( {\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(Config{Root: "app", Sources: set})
	if err != nil {
		t.Fatal(err)
	}
	snap := engine.Snapshot()
	for _, path := range []string{"cmd/main.mgo", "lib/lib_test.mgo", "lib/public_test.mgo"} {
		uri, d, ok := snap.Document("app/"+strings.Split(path, "/")[0], path)
		diags := snap.Diagnostics(uri)
		if !ok || len(diags) != 1 || diags[0].Code != "semantic.identifier.unknown" || len(engine.DocumentSymbols(uri)) == 0 {
			t.Errorf("%s diagnostics=%+v symbols=%+v", path, diags, engine.DocumentSymbols(uri))
			continue
		}
		if strings.HasSuffix(path, "_test.mgo") {
			pos, _ := d.Index.Position(strings.LastIndex(d.Text, "Value"))
			if loc := engine.Definition(uri, pos); len(loc) != 1 || snap.documents[loc[0].URI].Identity.Path != "lib/lib.mgo" {
				t.Errorf("definition %s = %v", path, loc)
			}
		}
	}
	uri, lib, _ := snap.Document("app/lib", "lib/lib.mgo")
	pos, _ := lib.Index.Position(strings.Index(lib.Text, "Value"))
	if _, err := engine.Rename(uri, pos, "value"); err == nil {
		t.Error("external test would lose access to Value")
	}
	edit, err := engine.Rename(uri, pos, "Answer")
	if err != nil || len(edit.DocumentChanges) != 3 {
		t.Fatalf("rename across test variants = %v, %v", edit, err)
	}
}

func TestIncompleteSelectorAndImportActions(t *testing.T) {
	const pre = "package main\n"
	const body = "func main() { "
	dep := workspace.SourcePackage{ModulePath: "rules", Files: []source.File{{Path: "dep.mgo", Text: "package rules\nfunc Value() int {return 1}\nfunc hidden(){}"}}}
	for _, tc := range []struct{ imports, expr, label string }{
		{"import r \"rules\"\n", "r.", "Value"},
		{"import r \"rules\"\n", "r.V", "Value"},
		{"type Box[T any] struct{ Field T }\n", "v:=Box[int]{}; _=v.F", "Field"},
		{"", "rul", "rules"},
	} {
		text := pre + tc.imports + body + tc.expr
		set, _ := workspace.NewMemorySourceSet([]workspace.SourcePackage{dep, {ModulePath: "app", Files: []source.File{{Path: "main.mgo", Text: text + " }\n"}}}})
		e, err := NewEngine(Config{Root: "app", Sources: set})
		if err != nil {
			t.Fatal(err)
		}
		uri, d, _ := e.snapshot.Document("app", "main.mgo")
		pos, _ := d.Index.Position(len(text))
		got := e.Completion(uri, pos)
		found := false
		for _, item := range got.Items {
			if item.Label == "hidden" {
				t.Error("private member offered")
			}
			if item.Label == tc.label {
				found = true
				if tc.expr == "rul" && len(item.AdditionalTextEdits) != 1 {
					t.Errorf("missing import edit: %+v", item)
				}
			}
		}
		if !found {
			t.Errorf("missing %s at %s, diagnostics=%v", tc.label, tc.expr, e.snapshot.Diagnostics(uri))
		}
	}
}

func TestRenameRespectsLexicalScope(t *testing.T) {
	e, uri := testEngine(t, "package main\nfunc first(){old:=1; { inner:=2; println(inner,old) }}\nfunc second(){fresh:=2; println(fresh)}\n")
	pos := Position{Line: 1, Character: 14}
	if edit, err := e.Rename(uri, pos, "fresh"); err != nil || len(edit.DocumentChanges) != 1 || len(edit.DocumentChanges[0].Edits) != 2 {
		t.Fatalf("unrelated scope conflict: %v %v", edit, err)
	}
	if _, err := e.Rename(uri, pos, "inner"); err == nil {
		t.Error("rename captures reference in nested block")
	}
}

func TestInlayHintsForInferredVariableAndArgument(t *testing.T) {
	e, uri := testEngine(t, "package main\nfunc 加一(n int) int{return n+1}\nfunc id[T any](v T) T{return v}\nfunc main(){x:=加一(id[int](1));println(x)}")
	hints := e.InlayHints(uri, Range{Start: Position{Line: 3}, End: Position{Line: 4}})
	if len(hints) != 3 || hints[0].Label != ": int" || hints[1].Label != "n: " || hints[2].Label != "v: " {
		t.Fatalf("hints=%+v", hints)
	}
}

func TestImportQuickFixAndDependencyOwnership(t *testing.T) {
	sourceText := "package main\nfunc main(){rules.Value()}\n"
	app := workspace.SourcePackage{ModulePath: "app", Files: []source.File{{Path: "main.mgo", Text: sourceText}}}
	dep := workspace.SourcePackage{ModulePath: "rules", Files: []source.File{{Path: "rules.mgo", Text: "package rules\nfunc Value() {}\n"}}}
	all, _ := workspace.NewMemorySourceSet([]workspace.SourcePackage{app, dep})
	docs, _ := workspace.NewMemorySourceSet([]workspace.SourcePackage{app})
	e, err := NewEngine(Config{Root: "app", Sources: all, Documents: docs})
	if err != nil {
		t.Fatal(err)
	}
	uri, d, _ := e.snapshot.Document("app", "main.mgo")
	actions := e.CodeActions(uri, e.snapshot.Diagnostics(uri))
	if len(actions) == 0 || actions[0].Title != "Import rules" {
		t.Fatalf("actions=%+v diagnostics=%+v", actions, e.snapshot.Diagnostics(uri))
	}
	fix := actions[0].Edit.DocumentChanges[0].Edits[0]
	if err := e.Open(d.Identity, 1, sourceText); err != nil {
		t.Fatal(err)
	}
	if err := e.Change(uri, 2, []ContentChange{{Range: &fix.Range, Text: fix.NewText}}); err != nil {
		t.Fatal(err)
	}
	pos := Position{Line: 2, Character: 19}
	if loc := e.Definition(uri, pos); len(loc) != 1 || e.snapshot.IsEditable(loc[0].URI) || len(e.snapshot.Diagnostics(uri)) > 0 {
		t.Fatalf("definition=%v diagnostics=%v", loc, e.snapshot.Diagnostics(uri))
	}
	if _, err := e.PrepareRename(uri, pos); err == nil {
		t.Error("read-only declaration accepted")
	}
	if _, err := e.Rename(uri, pos, "Changed"); err == nil {
		t.Error("read-only edit accepted")
	}
}

func TestInternalTestMemberReferences(t *testing.T) {
	set, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{
		{Path: "lib.mgo", Text: "package lib\ntype T[A any] struct { V A }\nfunc (t T[A]) Get() A{return t.V}\n"},
		{Path: "lib_test.mgo", Text: "package lib\nfunc TestGet(){ var t T[int]; println(t.V, t.Get()) }\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(Config{Root: "app", Sources: set})
	if err != nil {
		t.Fatal(err)
	}
	u, d, _ := engine.snapshot.Document("app", "lib_test.mgo")
	for _, name := range []string{"V", "Get"} {
		pos, _ := d.Index.Position(strings.LastIndex(d.Text, name))
		loc := engine.Definition(u, pos)
		if len(loc) != 1 || !strings.HasSuffix(string(loc[0].URI), "/lib.mgo") {
			t.Errorf("%s definition %v", name, loc)
		}
	}
}

func TestSemanticKindsOverrideIdentifierFallback(t *testing.T) {
	e, u := testEngine(t, "package main\ntype T struct{ Field int }\nfunc show(arg T){local:=arg.Field;println(local)}\n")
	data := e.SemanticTokens(u, nil).Data
	d := e.snapshot.documents[u]
	line, col := 0, 0
	seen := map[string]bool{}
	want := map[string]string{"T": "type", "Field": "property", "arg": "parameter", "local": "variable", "show": "function"}
	for i := 0; i < len(data); i += 5 {
		line += int(data[i])
		if data[i] != 0 {
			col = 0
		}
		col += int(data[i+1])
		off, _ := d.Index.Offset(Position{Line: line, Character: col})
		word := d.Text[off : off+int(data[i+2])]
		if kind, ok := want[word]; ok {
			seen[word] = true
			if got := SemanticTokenTypes[data[i+3]]; got != kind {
				t.Errorf("%s is %s, want %s", word, got, kind)
			}
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("missing tokens: %v", seen)
	}
}

func TestOnDemandNavigationAndMethodSets(t *testing.T) {
	const main = `package main
import "app/lib"
type I interface{ Run(lib.Arg) int }
type Alias = lib.T
func main(){
 a:=&Alias{}
 b:=lib.Box[int]{}
 var i I = a
 println(a.Run(lib.Arg{}),b.Value,i.Run(lib.Arg{}))
}
`
	set, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{
		{Path: "main.mgo", Text: main},
		{Path: "lib/lib.mgo", Text: `package lib
type Arg struct{}
type T struct{}
func (*T) Run(Arg) int { return 1 }
type Box[A any] struct{ Value A }
`},
		{Path: "other/other.mgo", Text: `package other
import l "app/lib"
type W struct{ *l.T }
type Twice struct{ W; structHolder }
type structHolder struct{ *l.T }
type Arg struct{}
type Wrong struct{}
func (Wrong) Run(Arg) int { return 2 }
`},
		{Path: "other/other_test.mgo", Text: "package other\nfunc TestWrap(){_ = W{}}\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(Config{Sources: set, Root: "app", OnDemand: true})
	if err != nil {
		t.Fatal(err)
	}
	id := DocumentIdentity{ModulePath: "app", Path: "main.mgo", URI: e.uriFor("app", "main.mgo")}
	if err := e.Open(id, 1, main); err != nil {
		t.Fatal(err)
	}
	if len(e.snapshot.packages) != 2 || len(e.snapshot.Diagnostics(id.URI)) != 0 {
		t.Fatalf("working set %d %v", len(e.snapshot.packages), e.snapshot.Diagnostics(id.URI))
	}
	pos := func(word string) Position {
		p, err := NewLineIndex(main).Position(strings.Index(main, word))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	lib := e.uriFor("app/lib", "lib/lib.mgo")
	for _, tc := range []struct {
		word string
		typ  bool
		uri  DocumentURI
		line int
	}{
		{"app/lib", false, lib, 0}, {"lib.Arg", false, lib, 0}, {"Alias{}", false, id.URI, 3}, {"a.Run", true, lib, 2}, {"b.Value", true, lib, 4},
	} {
		lookup := e.Definition
		if tc.typ {
			lookup = e.TypeDefinition
		}
		got := lookup(id.URI, pos(tc.word))
		if len(got) != 1 || got[0].URI != tc.uri || got[0].Range.Start.Line != tc.line {
			t.Errorf("%s => %v", tc.word, got)
		}
	}
	view, err := e.SymbolQuery(t.Context(), id.URI, pos("I interface"), QueryImplementation)
	if err != nil {
		t.Fatal(err)
	}
	got := view.Implementation(id.URI, pos("I interface"))
	if len(got) != 3 || got[0].URI != lib || got[1].URI != e.uriFor("app/other", "other/other.mgo") || got[1].Range.Start.Line != 2 || got[2].Range.Start.Line != 4 {
		t.Errorf("implementation %v; diagnostics %v", got, view.snapshot.checked.Diagnostics)
	}
	if got := view.Implementation(id.URI, pos("Run(lib.Arg)")); len(got) != 1 || got[0].URI != lib || got[0].Range.Start.Line != 3 {
		t.Errorf("method %v", got)
	}
	syms, err := e.SearchSymbols(t.Context(), "Test", true)
	if err != nil || len(syms) != 1 || syms[0].Name != "TestWrap" || len(e.snapshot.packages) != 2 {
		t.Fatalf("test discovery %v %v", syms, err)
	}
}

func TestRenameAcrossClosedPackagesNeedsCompleteReferences(t *testing.T) {
	const decl = "package lib\nconst Value=1\n"
	for _, broken := range []bool{false, true} {
		consumer := "package user\nimport \"app/lib\"\nconst Answer=lib.Value\n"
		if broken {
			consumer += "var x = missing\n"
		}
		set, err := workspace.NewTreeSourceSet("app", []workspace.TreeFile{
			{Path: "lib/decl.mgo", Text: decl},
			{Path: "user/use.mgo", Text: consumer},
			{Path: "user/use_test.mgo", Text: "package user\nimport \"app/lib\"\nfunc TestValue(){println(lib.Value)}\n"},
			{Path: "unrelated/main.mgo", Text: "package main\nfunc broken( {\n"},
		})
		if err != nil {
			t.Fatal(err)
		}
		e, err := NewEngine(Config{Sources: set, OnDemand: true, Root: "app"})
		if err != nil {
			t.Fatal(err)
		}
		id := DocumentIdentity{ModulePath: "app/lib", Path: "lib/decl.mgo", URI: e.uriFor("app/lib", "lib/decl.mgo")}
		if err := e.Open(id, 1, decl); err != nil {
			t.Fatal(err)
		}
		unrelated := DocumentIdentity{ModulePath: "app/unrelated", Path: "unrelated/main.mgo", URI: e.uriFor("app/unrelated", "unrelated/main.mgo")}
		if err := e.Open(unrelated, 1, "package main\nfunc broken( {\n"); err != nil {
			t.Fatal(err)
		}
		before := e.Snapshot()
		pos := Position{Line: 1, Character: 7}
		view, err := e.SymbolQuery(t.Context(), id.URI, pos, QueryRename)
		if broken {
			if err == nil {
				t.Fatal("missing references permitted a partial rename")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		edit, err := view.Rename(id.URI, pos, "Updated")
		if err != nil || len(edit.DocumentChanges) != 3 || e.Snapshot() != before || len(e.snapshot.Diagnostics(unrelated.URI)) == 0 {
			t.Fatalf("edits %v, %v", edit, err)
		}
	}
}
