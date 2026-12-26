package analysis

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func TestCheckProgramIndexesExactDefinitionsAndUses(t *testing.T) {
	file := source.NewFile("file:example/main.mgo", "main.mgo", "package main\nfunc f() { x := 1; _ = x }\n")
	parsed := parser.ParseFile("example", file)
	if len(parsed.Diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parsed.Diagnostics)
	}
	result := Index(CheckProgram(parsed.Program, check.AnalyzeOptions{}))
	var definitions, references int
	for _, occurrence := range result.Occurrences {
		if occurrence.Name.Text != "x" {
			continue
		}
		if !occurrence.Name.Span.Valid() || occurrence.Object == "" {
			t.Fatalf("incomplete occurrence: %+v", occurrence)
		}
		switch occurrence.Role {
		case ast.NameDefinition:
			definitions++
		case ast.NameReference:
			references++
		}
	}
	if definitions != 1 || references != 1 {
		t.Fatalf("x occurrences = %d definitions, %d references", definitions, references)
	}
}

func TestCheckWorkspaceRebindsRenamedImport(t *testing.T) {
	checkImport := func(name string, previous *WorkspaceResult) WorkspaceResult {
		sources, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{
			{ModulePath: "example/v2", Files: []source.File{{Path: "values.mgo", Text: "package " + name + "\nconst Value = 1\n"}}},
			{ModulePath: "example", Files: []source.File{{Path: "use.mgo", Text: `package example
import "example/v2"
var Answer = values.Value
`}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := CheckWorkspace(WorkspaceRequest{Root: "example", Sources: sources, Previous: previous})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	initial := checkImport("values", nil)
	if source.HasErrors(initial.Diagnostics) {
		t.Fatal(initial.Diagnostics)
	}
	renamed := checkImport("renamed", &initial)
	for _, d := range renamed.Diagnostics {
		if d.Code == "semantic.identifier.unknown" && d.ModulePath == "example" {
			return
		}
	}
	t.Fatalf("expected unresolved values after package rename, got %v", renamed.Diagnostics)
}

func TestProjectPublicAPIUsesSemanticTypes(t *testing.T) {
	parsed := parser.ParseSource("example/api", "api.mgo", `package api
const Answer int = 42
var hidden = 1
type Item struct { Name string; hidden int }
type hidden struct{}
type Container struct { hidden }
func Add(left, right int) int { return left + right }
`)
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	api := ProjectPublicAPI(checked)
	if len(api.Declarations) != 4 {
		t.Fatalf("declarations = %+v", api.Declarations)
	}
	if api.Declarations[0].Name != "Add" || api.Declarations[1].Exact != "42" || api.Declarations[2].Name != "Container" || len(api.Declarations[2].Fields) != 0 || len(api.Declarations[3].Fields) != 1 {
		t.Fatalf("public API = %+v", api.Declarations)
	}
}

func TestProjectPublicAPIIncludesGroupedStringConstantExactValues(t *testing.T) {
	parsed := parser.ParseSource("example/api", "api.mgo", "package api\nconst (\n\tLayout = \"2006-01-02\"\n\tRaw = `line`\n)\n")
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	api := ProjectPublicAPI(checked)
	if len(api.Declarations) != 2 || api.Declarations[0].Exact != `"2006-01-02"` || api.Declarations[1].Exact != `"line"` {
		t.Fatalf("grouped string constants = %+v", api.Declarations)
	}
}

func TestProjectPublicAPIIncludesConcatenatedStringLiteral(t *testing.T) {
	parsed := parser.ParseSource("example", "value.mgo", "package example\nconst Header = `<prefix>` + \"\\n\"")
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	api := ProjectPublicAPI(checked)
	if len(api.Declarations) != 1 || api.Declarations[0].Exact != `"<prefix>\n"` {
		t.Fatalf("constant projection: %#v", api.Declarations)
	}
}

func TestProjectPublicAPIResolvesStringConstantReferences(t *testing.T) {
	parsed := parser.ParseSource("example", "api.mgo", "package example\nconst B = A + \"y\"\nconst A = \"x\"\ntype Label string\nconst C Label = B\nconst Letter = string(65)\nconst Size = len(B)\n")
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	if len(checked.Diagnostics) != 0 {
		t.Fatal(checked.Diagnostics)
	}
	api := ProjectPublicAPI(checked)
	want := map[string]string{"A": `"x"`, "B": `"xy"`, "C": `"xy"`, "Letter": `"A"`, "Size": "2"}
	for _, decl := range api.Declarations {
		if exact, ok := want[decl.Name]; ok {
			if decl.Exact != exact {
				t.Fatalf("%s exact=%q want=%q", decl.Name, decl.Exact, exact)
			}
			delete(want, decl.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing constants: %v", want)
	}
}

func TestProjectPublicAPIIncludesInterfaceMethodsAndTypeParameters(t *testing.T) {
	parsed := parser.ParseSource("example/api", "api.mgo", `package api
type Reader interface { Read([]byte) (int, error) }
type ReadCloser interface { Reader; Close() error }
func Convert[T ~int, U any](value T) U { var zero U; return zero }
`)
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	if len(checked.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", checked.Diagnostics)
	}
	api := ProjectPublicAPI(checked)
	if len(api.Declarations) != 3 {
		t.Fatalf("declarations = %+v", api.Declarations)
	}
	convert, readCloser := api.Declarations[0], api.Declarations[1]
	if convert.Name != "Convert" || convert.Type != "function(T) U" || len(convert.TypeParams) != 2 || convert.TypeParams[0].Name != "T" || convert.TypeParams[0].Type != "interface{~Int}" || convert.TypeParams[1].Name != "U" || convert.TypeParams[1].Type != "Any" {
		t.Fatalf("generic function = %+v", convert)
	}
	if readCloser.Name != "ReadCloser" || len(readCloser.Methods) != 2 || readCloser.Methods[0].Name != "Close" || readCloser.Methods[1].Name != "Read" {
		t.Fatalf("embedded interface = %+v", readCloser)
	}
}

func TestProjectPublicAPIIncludesPromotedStructMethods(t *testing.T) {
	parsed := parser.ParseSource("example/api", "api.mgo", `package api
type Reader struct{}
func (*Reader) Read([]byte) (int, error) { return 0, nil }
type ReadWriter struct { *Reader }
`)
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	api := ProjectPublicAPI(checked)
	if len(api.Declarations) != 2 || api.Declarations[0].Name != "ReadWriter" || len(api.Declarations[0].Methods) != 1 || api.Declarations[0].Methods[0].Name != "Read" {
		t.Fatalf("promoted method set = %+v", api.Declarations)
	}
}

func TestProjectedMethodsRespectEmbeddingDepth(t *testing.T) {
	parsed := parser.ParseSource("app", "api.mgo", `package app
type Leaf struct{}
func (Leaf) M() int { return 1 }
type Child struct { Leaf }
type Other struct { Leaf }
type Near struct {}
func (*Near) M() string { return "near" }
type Hides struct { Leaf; M int }
type Ambiguous struct { Child; Other }
type Picks struct { Child; Near }
type Ptr *Leaf
type Alias = *Leaf
type Box[T any] struct{ A T }
func (b Box[T]) M() T { return b.A }
type Layer[T any] struct{ Box[T] }
type Wrapper struct{ Layer[int] }
type Contract interface{ M() int }
`)
	checked := CheckProgram(parsed.Program, check.AnalyzeOptions{})
	if len(parsed.Diagnostics)+len(checked.Diagnostics) != 0 {
		t.Fatal(parsed.Diagnostics, checked.Diagnostics)
	}
	want := map[string]string{
		"Hides": "", "Ambiguous": "", "Picks": "function() String",
		"Ptr": "", "Alias": "", "Wrapper": "function() Int",
	}
	info := checked.Checked.Info
	contract, _ := info.Lookup(info.PackageScope, "Contract")
	for _, decl := range ProjectPublicAPI(checked).Declarations {
		sig, ok := want[decl.Name]
		if !ok {
			continue
		}
		if sig == "" && len(decl.Methods) != 0 || sig != "" && (len(decl.Methods) != 1 || decl.Methods[0].Name != "M" || decl.Methods[0].Type != sig) {
			t.Errorf("%s: %+v", decl.Name, decl.Methods)
		}
		obj, _ := info.Lookup(info.PackageScope, decl.Name)
		implements := info.Relations.Implements(obj.Type, contract.Type).OK
		if implements != (decl.Name == "Wrapper" || decl.Name == "Alias") {
			t.Errorf("%s implements Contract = %v", decl.Name, implements)
		}
		delete(want, decl.Name)
	}
	if len(want) != 0 {
		t.Fatalf("unprojected: %v", want)
	}
}

func TestCheckWorkspaceTracksEmbeddedResources(t *testing.T) {
	sources := func(value, other string) workspace.MemorySourceSet {
		set, err := workspace.NewMemorySourceSet([]workspace.SourcePackage{{
			ModulePath: "example",
			Files:      []source.File{{Path: "main.mgo", Text: "package main\nimport _ \"embed\"\n//go:embed value.txt\nvar msg string\nfunc main() {println(msg)}\n"}},
			Resources:  []workspace.ResourceFile{{Path: "value.txt", Data: []byte(value)}, {Path: "other.txt", Data: []byte(other)}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	first, err := CheckWorkspace(WorkspaceRequest{Root: "example", Sources: sources("first", "old")})
	if err != nil {
		t.Fatal(err)
	}
	unchanged, err := CheckWorkspace(WorkspaceRequest{Root: "example", Sources: sources("first", "new"), Previous: &first})
	if err != nil || len(unchanged.Diagnostics) != 0 || unchanged.Stats.PackageCacheHits != 1 {
		t.Fatalf("unrelated change: %+v %v %v", unchanged.Stats, unchanged.Diagnostics, err)
	}
	second, err := CheckWorkspace(WorkspaceRequest{Root: "example", Sources: sources("second", "new"), Previous: &unchanged})
	if err != nil {
		t.Fatal(err)
	}
	if second.Stats.PackageCacheHits != 0 || second.Stats.PackageCacheMisses != 1 {
		t.Fatalf("resource change reuse: hits=%d misses=%d", second.Stats.PackageCacheHits, second.Stats.PackageCacheMisses)
	}
}
