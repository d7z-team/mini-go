package main

import (
	"encoding/json"
	"go/importer"
	gotypes "go/types"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestCheckedInAPIReferences(t *testing.T) {
	baseline, err := readSnapshot(filepath.Join("testdata", filepath.Base(baselinePath)))
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range baseline.Packages {
		if pkg.Complete == partialPackages[pkg.Path] {
			t.Errorf("API reference policy differs for %s", pkg.Path)
		}
	}
}

func TestGenericAPIConstraints(t *testing.T) {
	fn := apiDeclaration{Kind: "func", Name: "Make", Type: "function() Int", TypeParams: []apiField{{Name: "T", Type: "Any"}}}
	ordinary := fn
	ordinary.TypeParams = nil
	if declarationMatches(fn, ordinary, false) {
		t.Error("accepted non-generic implementation of generic function")
	}
	want := apiDeclaration{Kind: "type", Name: "Rand", Type: "rand.Rand", Methods: []apiField{{Name: "N", Type: "function(T) T", TypeParams: []apiField{{Name: "T", Type: "interface{~Int}"}}}}}
	got := want
	got.Methods = []apiField{{Name: "N", Type: "function(T) T", TypeParams: []apiField{{Name: "T", Type: "Any"}}}}
	if declarationMatches(want, got, false) {
		t.Fatal("method constraint mismatch accepted")
	}
}

func TestGoTypeMembersIncludesPromotedTestingMethods(t *testing.T) {
	pkg, err := importer.Default().Import("testing")
	if err != nil {
		t.Fatal(err)
	}
	typeObject, ok := pkg.Scope().Lookup("T").(*gotypes.TypeName)
	if !ok {
		t.Fatal("testing.T type is missing")
	}
	_, methods := goTypeMembers(typeObject.Type())
	for _, method := range methods {
		if method.Name == "Error" {
			return
		}
	}
	t.Fatalf("testing.T promoted Error method missing: %+v", methods)
}

func TestGoTypePreservesGenericConstraints(t *testing.T) {
	cmpPackage, err := importer.Default().Import("cmp")
	if err != nil {
		t.Fatal(err)
	}
	or := cmpPackage.Scope().Lookup("Or").(*gotypes.Func).Signature()
	if got := goType(or.TypeParams().At(0).Constraint()); got != "Comparable" {
		t.Fatalf("cmp.Or constraint = %q", got)
	}

	slicesPackage, err := importer.Default().Import("slices")
	if err != nil {
		t.Fatal(err)
	}
	clone := slicesPackage.Scope().Lookup("Clone").(*gotypes.Func).Signature()
	if got := goType(clone.TypeParams().At(0).Constraint()); got != "interface{~Slice<E>}" {
		t.Fatalf("slices.Clone constraint = %q", got)
	}
}

func TestCompareSnapshotsReportsPolicyDifferences(t *testing.T) {
	keep := apiDeclaration{Kind: "func", Name: "Keep", Type: "function()"}
	missing := apiDeclaration{Kind: "var", Name: "Missing", Type: "Int"}
	extra := apiDeclaration{Kind: "func", Name: "Extra", Type: "function()"}
	changed := keep
	changed.Type = "function(String)"
	want := snapshot{Packages: []apiPackage{
		{Path: "complete", Complete: true, Declarations: []apiDeclaration{keep, missing}},
		{Path: "subset", Declarations: []apiDeclaration{keep, missing}},
		{Path: "absent"},
		{Path: "unsafe", Declarations: []apiDeclaration{{Kind: "func", Name: "Sizeof"}}},
	}}
	got := snapshot{Packages: []apiPackage{
		{Path: "added"},
		{Path: "complete", Declarations: []apiDeclaration{changed, extra}},
		{Path: "subset", Declarations: []apiDeclaration{keep, extra}},
		{Path: "unsafe"},
	}}
	var codes []string
	for _, d := range compareSnapshots(want, got) {
		codes = append(codes, d.Package+":"+d.Name+":"+d.Code)
	}
	expected := []string{"absent::missing_package", "added::extra_package", "complete:Extra:extra", "complete:Keep:mismatch", "complete:Missing:missing", "subset:Extra:extra", "unsafe:Sizeof:missing"}
	if !slices.Equal(codes, expected) {
		t.Fatalf("differences = %v, want %v", codes, expected)
	}
}

func TestDeclarationMatchesSubsetMembers(t *testing.T) {
	expected := apiDeclaration{Kind: "type", Name: "T", Type: "example.T", Methods: []apiField{{Name: "First", Type: "function()"}, {Name: "Second", Type: "function(Int)"}}}
	actual := apiDeclaration{Kind: "type", Name: "T", Type: "example.T", Methods: []apiField{{Name: "Second", Type: "function(Int)"}}}
	if !declarationMatches(expected, actual, false) {
		t.Fatal("subset should accept an implemented method subset")
	}
	if declarationMatches(expected, actual, true) {
		t.Fatal("complete package should require the full method set")
	}
	actual.Methods[0].Type = "function(String)"
	if declarationMatches(expected, actual, false) {
		t.Fatal("subset accepted a mismatched method signature")
	}
}

func TestReadSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.gz")
	want := snapshot{Schema: schema, Version: version, GoVersion: goVersion, Packages: []apiPackage{{Path: "errors"}}}
	if err := writeSnapshot(path, want); err != nil {
		t.Fatal(err)
	}
	if got, err := readSnapshot(path); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read snapshot = %+v, %v", got, err)
	}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeGeneratedGzip(path, append(data, "{}"...)); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnapshot(path); err == nil {
		t.Error("accepted a second JSON document")
	}
	want.GoVersion = "go0"
	if err := writeSnapshot(path, want); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnapshot(path); err == nil {
		t.Error("wrong Go version was accepted")
	}
}
